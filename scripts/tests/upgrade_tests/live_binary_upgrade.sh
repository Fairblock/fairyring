#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../../.." && pwd)
repos=${FAIRBLOCK_REPOS:-$(dirname "$repo_root")}
old_ref=${OLD_REF:-main}
new_ref=${NEW_REF:-ibe-security-fix}
old_daemon_path=${OLD_DAEMON_PATH:-}
old_daemon_sha256=${OLD_DAEMON_SHA256:-}
old_daemon_commit=${OLD_DAEMON_COMMIT:-}
inspector_ref=${INSPECTOR_REF:-}
before_seconds=${BEFORE_SECONDS:-120}
after_seconds=${AFTER_SECONDS:-180}
startup_timeout=${STARTUP_TIMEOUT:-90}
block_timeout=${BLOCK_TIMEOUT:-120}
build_timeout=${BUILD_TIMEOUT:-1200}
stop_timeout=${STOP_TIMEOUT:-30}
epoch_blocks=${EPOCH_BLOCKS:-}
epoch_timeout=${EPOCH_TIMEOUT:-}
ve_height=10
validator_count=5
node_count=6
denom=ufair

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
if [[ -n "$old_daemon_path" || -n "$old_daemon_sha256" || -n "$old_daemon_commit" ]]; then
  [[ -f "$old_daemon_path" && -r "$old_daemon_path" ]] ||
    fail "OLD_DAEMON_PATH must name a readable regular file"
  [[ "$old_daemon_sha256" =~ ^[a-f0-9]{64}$ && "$old_daemon_commit" =~ ^[a-f0-9]{40}$ ]] ||
    fail "Verified artifact mode requires OLD_DAEMON_SHA256 and OLD_DAEMON_COMMIT"
  [[ -n "$inspector_ref" ]] || fail "Verified artifact mode requires INSPECTOR_REF"
  [[ -z "${OLD_FAIRYRINGD_REF:-}" ]] ||
    fail "OLD_FAIRYRINGD_REF is only used when building the old daemon from source"
fi
for value in "$before_seconds" "$after_seconds" "$startup_timeout" "$block_timeout" "$build_timeout" "$stop_timeout" "${epoch_blocks:-1}" "${epoch_timeout:-1}"; do
  [[ "$value" =~ ^[1-9][0-9]*$ ]] || fail "Durations, timeouts and epoch length must be positive integers"
done
epoch_blocks=${epoch_blocks:-$((before_seconds + 65))}
epoch_timeout=${epoch_timeout:-$((3 * epoch_blocks + block_timeout))}
for tool in git go jq curl python3 timeout sha256sum; do
  command -v "$tool" >/dev/null || fail "Missing command: $tool"
done

run=$(mktemp -d "${RUN_PARENT:-${TMPDIR:-/tmp}}/fairyring-live-upgrade.XXXXXXXX")
printf 'Run directory: %s\n' "$run"
exec > >(tee "$run/run.log") 2>&1
mkdir -p "$run"/{logs,evidence,bin/{old,new},homes,clients}
printf 'ref_old=%s ref_new=%s before_seconds=%s after_seconds=%s epoch_blocks=%s epoch_timeout=%s\n' \
  "$old_ref" "$new_ref" "$before_seconds" "$after_seconds" "$epoch_blocks" "$epoch_timeout" | tee "$run/evidence/settings.txt"

phase=old
stage=build
node_pids=()
client_pids=()
node_logs=()
client_logs=()
trap 'printf "Failed during %s (line %s)\n" "$stage" "$LINENO" >&2' ERR
trap 'exit 130' INT
trap 'exit 143' TERM

stop_group() {
  local -n pids=$1
  local pid rc deadline=$((SECONDS + stop_timeout)) failed=0
  for pid in "${pids[@]}"; do
    kill -TERM "$pid" 2>/dev/null || failed=1
  done
  for pid in "${pids[@]}"; do
    while kill -0 "$pid" 2>/dev/null && ((SECONDS < deadline)); do sleep 0.2; done
    if kill -0 "$pid" 2>/dev/null; then
      printf 'Process %s did not stop within %ss\n' "$pid" "$stop_timeout" >&2
      kill -KILL "$pid" 2>/dev/null || true
      failed=1
    fi
    rc=0
    wait "$pid" 2>/dev/null || rc=$?
    printf '%s %s pid=%s exit=%s\n' "$phase" "$1" "$pid" "$rc" >> "$run/evidence/process-exits.txt"
    if ((rc != 0 && rc != 143)); then failed=1; fi
  done
  pids=()
  return "$failed"
}

cleanup() {
  local rc=$?
  trap - EXIT ERR
  stop_group client_pids || rc=1
  stop_group node_pids || rc=1
  if ((rc != 0)); then
    printf 'FAIL during %s. Evidence: %s/evidence. Private test data and logs retained in %s\n' "$stage" "$run" "$run"
  fi
  exit "$rc"
}
trap cleanup EXIT

# shellcheck source=build.sh
source "$script_dir/build.sh"
build_binaries
build_stopped_state

# Reserve a candidate set together to catch collisions before writing configs.
# Each daemon also checks its bind at startup.
stage=local-network
base_port=$(python3 - "${BASE_PORT:-}" <<'PY'
import random
import socket
import sys
from contextlib import ExitStack

for base in ([int(sys.argv[1])] if sys.argv[1] else random.sample(range(20000, 31000, 30), 100)):
    if not 1024 <= base <= 65512:
        sys.exit("BASE_PORT must be between 1024 and 65512")
    try:
        with ExitStack() as stack:
            for port in range(base, base + 24):
                listener = stack.enter_context(socket.socket())
                listener.bind(("127.0.0.1", port))
        print(base)
        break
    except OSError as exc:
        last_error = exc
else:
    sys.exit(f"Cannot bind the local test ports: {last_error}")
PY
)
chain_id="live-upgrade-${run##*.}"
rpc_port=$base_port
grpc_port=$((base_port + 2))
rpc_tcp="tcp://127.0.0.1:$rpc_port"
tool_home="$run/clients"
export HOME="$tool_home" XDG_CONFIG_HOME="$tool_home/.config" XDG_DATA_HOME="$tool_home/.local/share"
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
mkdir -p "$HOME/.fairyring/config"
# AutoCLI opens its default keyring before it reads --home.
cat > "$HOME/.fairyring/config/client.toml" <<TOML
chain-id = "$chain_id"
node = "$rpc_tcp"
keyring-backend = "test"
TOML
printf 'chain_id=%s base_port=%s\n' "$chain_id" "$base_port" | tee -a "$run/evidence/settings.txt"

daemon() { timeout 15 "$run/bin/$phase/fairyringd" "$@"; }
query() { daemon q "$@" --home "${homes[0]}" --node "$rpc_tcp" -o json; }
rpc() { curl --noproxy '*' -fsS --max-time 3 "http://127.0.0.1:$((base_port + 4 * $1))/$2"; }

init_network() {
  # Same gentx, keyshare registration and per-validator keysharer.yaml setup
  # as ve_tests/multi_val.sh, with fresh keys and a sixth, non-signing node.
  local i j home config peers priv name
  for ((i=0; i<node_count; i++)); do
    home="$run/homes/node$((i+1))"
    homes[i]=$home
    daemon init "node$((i+1))" --chain-id "$chain_id" --home "$home" --default-denom "$denom" \
      > "$run/logs/init-node$((i+1)).log" 2>&1
    cp "$HOME/.fairyring/config/client.toml" "$home/config/client.toml"
    node_ids[i]=$(daemon tendermint show-node-id --home "$home")
    if ((i < validator_count)); then
      daemon keys add validator --home "$home" --keyring-backend test >/dev/null 2>&1
      validators[i]=$(daemon keys show validator -a --home "$home" --keyring-backend test)
      cons_addrs[i]=$(jq -er '.address' "$home/config/priv_validator_key.json")
      priv=$(export_key validator "$home")
      cat > "$home/keysharer.yaml" <<YAML
enabled: true
validator_account: "${validators[i]}"
app_secp256k1_priv_hex: "$priv"
invalid_share_pause_threshold: 3
YAML
    fi
  done
  for name in generator sender recipient; do
    daemon keys add "$name" --home "${homes[0]}" --keyring-backend test >/dev/null 2>&1
  done
  generator=$(daemon keys show generator -a --home "${homes[0]}" --keyring-backend test)
  sender=$(daemon keys show sender -a --home "${homes[0]}" --keyring-backend test)
  recipient=$(daemon keys show recipient -a --home "${homes[0]}" --keyring-backend test)
  for name in "${validators[@]}" "$generator" "$sender" "$recipient"; do
    daemon genesis add-genesis-account "$name" "1000000000000$denom" --home "${homes[0]}" --keyring-backend test >/dev/null
  done
  for ((i=0; i<validator_count; i++)); do
    home=${homes[i]}
    if ((i > 0)); then
      daemon genesis add-genesis-account "${validators[i]}" "1000000000000$denom" --home "$home" --keyring-backend test >/dev/null
    fi
    daemon genesis gentx validator "500000000000$denom" --chain-id "$chain_id" --home "$home" \
      --keyring-backend test > "$run/logs/gentx-node$((i+1)).log" 2>&1
    if ((i > 0)); then cp "$home"/config/gentx/*.json "${homes[0]}/config/gentx/"; fi
  done
  daemon genesis collect-gentxs --home "${homes[0]}" > "$run/logs/collect-gentxs.log" 2>&1

  local genesis="${homes[0]}/config/genesis.json"
  jq --arg ve "$ve_height" --arg expiry "$epoch_blocks" --arg generator "$generator" '
    if .consensus.params then .consensus.params.abci.vote_extensions_enable_height = $ve
    elif .consensus_params then .consensus_params.abci.vote_extensions_enable_height = $ve
    else error("Missing consensus parameters") end |
    .app_state.keyshare.params.trusted_addresses = [$generator] |
    .app_state.keyshare.params.key_expiry = $expiry |
    .app_state.pep.params.is_source_chain = true
  ' "$genesis" > "$genesis.tmp"
  mv "$genesis.tmp" "$genesis"

  for ((i=0; i<node_count; i++)); do
    home=${homes[i]}
    if ((i > 0)); then cp "$genesis" "$home/config/genesis.json"; fi
    config="$home/config/config.toml"
    peers=
    for ((j=0; j<node_count; j++)); do
      if ((j != i)); then peers+="${node_ids[j]}@127.0.0.1:$((base_port + 4*j + 1)),"; fi
    done
    sed -i -E \
      -e 's|^laddr = ".*:26657"|laddr = "tcp://127.0.0.1:'"$((base_port + 4*i))"'"|' \
      -e 's|^laddr = ".*:26656"|laddr = "tcp://127.0.0.1:'"$((base_port + 4*i + 1))"'"|' \
      -e 's|^external_address = .*|external_address = ""|' \
      -e 's|^persistent_peers = .*|persistent_peers = "'"${peers%,}"'"|' \
      -e 's|^seeds = .*|seeds = ""|' \
      -e 's|^addr_book_strict = .*|addr_book_strict = false|' \
      -e 's|^allow_duplicate_ip = .*|allow_duplicate_ip = true|' \
      -e 's|^pex = .*|pex = false|' \
      -e 's|^pprof_laddr = .*|pprof_laddr = ""|' \
      -e 's|^timeout_commit = .*|timeout_commit = "1s"|' \
      -e 's|^timeout_propose = .*|timeout_propose = "1s"|' \
      "$config"
    sed -i -E \
      -e 's|^minimum-gas-prices = .*|minimum-gas-prices = "0'"$denom"'"|' \
      -e 's|^address = ".*:9090"|address = "127.0.0.1:'"$((base_port + 4*i + 2))"'"|' \
      -e 's|^address = ".*:1317"|address = "tcp://127.0.0.1:'"$((base_port + 4*i + 3))"'"|' \
      "$home/config/app.toml"
  done
  write_client_config .fairyringclient validator
  write_client_config .ShareGenerationClient generator
}

export_key() {
  local priv
  priv=$(printf 'y\n' | daemon keys export "$1" --home "$2" --keyring-backend test --unsafe --unarmored-hex 2>/dev/null)
  [[ "$priv" =~ ^[[:xdigit:]]{64}$ ]] || fail "Could not export test key $1"
  printf '%s\n' "$priv"
}

write_client_config() {
  mkdir -p "$HOME/$1"
  # Both clients bind metrics to all interfaces and have no disable flag.
  # An out-of-range port disables that optional listener in both versions.
  cat > "$HOME/$1/config.yml" <<YAML
fairyringnode:
  chainid: $chain_id
  denom: $denom
  grpcport: $grpc_port
  ip: 127.0.0.1
  port: $rpc_port
  protocol: http
  gasprice: "0.025"
privatekey: "$(export_key "$2" "${homes[0]}")"
checkinterval: 1
invalidsharepausethreshold: 5
submitblockwisekeyshares: false
metricsport: 65536
YAML
}

start_nodes() {
  local i
  for ((i=0; i<node_count; i++)); do
    node_logs[i]="$run/logs/$phase-node$((i+1)).log"
    "$run/bin/$phase/fairyringd" start --home "${homes[i]}" --log_no_color --log_format json --pruning nothing \
      > "${node_logs[i]}" 2>&1 &
    node_pids[i]=$!
  done
}

start_clients() {
  local name
  for name in fairyringclient ShareGenerationClient; do
    local log="$run/logs/$phase-$name.log"
    "$run/bin/$phase/$name" start > "$log" 2>&1 &
    client_pids+=("$!")
    client_logs+=("$log")
  done
}

health() {
  local pid log
  for pid in "${node_pids[@]}" "${client_pids[@]}"; do
    kill -0 "$pid" 2>/dev/null || fail "Test process $pid exited in $phase phase"
  done
  for log in "${node_logs[@]}" "${client_logs[@]}"; do
    if grep -Eq '^panic:|^fatal error:|"level":"(fatal|panic)"|CONSENSUS FAILURE|error on replay|wrong Block.Header.AppHash|address already in use|Failed to load config|Error loading config' "$log"; then
      fail "Fatal error in $log"
    fi
  done
}

min_synced() {
  local i status h min=0 max=0
  for ((i=0; i<node_count; i++)); do
    status=$(rpc "$i" status 2>/dev/null) || return 1
    h=$(jq -er --arg chain "$chain_id" '
      .result | select(.node_info.network == $chain and .sync_info.catching_up == false) |
      .sync_info.latest_block_height | tonumber | select(. > 0)' <<< "$status") || return 1
    if ((min == 0 || h < min)); then min=$h; fi
    if ((h > max)); then max=$h; fi
  done
  ((max - min <= 2)) || return 1
  printf '%s\n' "$min"
}

wait_height() {
  local target=$1 timeout=${2:-$block_timeout}
  local deadline=$((SECONDS + timeout)) min last=0 last_progress=$SECONDS
  while true; do
    health
    if min=$(min_synced); then
      if ((min >= target)); then return; fi
      if ((min > last)); then
        last=$min
        last_progress=$SECONDS
      fi
    fi
    ((SECONDS < deadline && SECONDS - last_progress < block_timeout)) ||
      fail "Six synced nodes did not reach height $target (last common height $last)"
    sleep 1
  done
}

wait_clients() {
  local deadline=$((SECONDS + startup_timeout))
  until grep -q 'Latest Block Height:' "${client_logs[0]}" && grep -q 'Latest Block Height:' "${client_logs[1]}"; do
    health
    ((SECONDS < deadline)) || fail "Both auxiliary clients must process block events"
    sleep 1
  done
}

commit_tx() {
  local label=$1 response=$2 hash tx deadline=$((SECONDS + block_timeout))
  jq '{code, txhash, codespace, raw_log}' <<< "$response" > "$run/evidence/$label-checktx.json"
  hash=$(jq -er 'select(.code == 0) | .txhash | select(test("^[0-9A-F]{64}$"))' <<< "$response") ||
    fail "$label failed CheckTx (see $label-checktx.json)"
  until tx=$(query tx "$hash" 2>/dev/null); do
    health
    ((SECONDS < deadline)) || fail "$label was not indexed: $hash"
    sleep 1
  done
  jq '{height, code, txhash, codespace, raw_log}' <<< "$tx" > "$run/evidence/$label-tx.json"
  jq -e '.code == 0 and (.height | tonumber) > 0' <<< "$tx" >/dev/null || fail "$label failed DeliverTx: $hash"
  printf '%s\n' "$tx"
}

send_tx() {
  local label=$1 home=$2 signer=$3 tx
  shift 3
  tx=$(daemon tx "$@" --from "$signer" --home "$home" --chain-id "$chain_id" --node "$rpc_tcp" \
    --keyring-backend test --broadcast-mode sync --gas 900000 --gas-prices "0.025$denom" -o json -y)
  commit_tx "$label" "$tx"
}

register_validators() {
  local i
  for ((i=0; i<validator_count; i++)); do
    send_tx "register-$((i+1))" "${homes[i]}" validator keyshare register-validator >/dev/null
  done
  query keyshare list-validator-set | jq -e '.validator_set | length == 5' > /dev/null
}

# Return only public-key identifiers and expiry. Never copy shares or private
# config into the evidence folder.
epoch() {
  query keyshare show-active-pub-key 2>/dev/null | jq -ce '
    {active: (.active_pubkey | {id: .public_key, expiry: (.expiry // "0"|tonumber), validators: (.number_of_validators // "0"|tonumber)}),
     queued: (.queued_pubkey | {id: .public_key, expiry: (.expiry // "0"|tonumber), validators: (.number_of_validators // "0"|tonumber)})} |
    select((.active.id | length) > 0 and .active.validators == 5 and
           (.queued.id | length) > 0 and .queued.validators == 5 and .queued.expiry > .active.expiry)'
}

wait_epoch() {
  local prior=${1:-} deadline=$((SECONDS + block_timeout)) keys
  until keys=$(epoch) && jq -e --arg prior "$prior" '.active.id != $prior' <<< "$keys" >/dev/null; do
    health
    ((SECONDS < deadline)) || fail "No usable active and queued IBE epochs (previous active ID: $prior)"
    sleep 1
  done
  printf '%s\n' "$keys"
}

record_generated_key() {
  local key=$1 expiry=$2 activation=$3 tx evidence hash
  tx=$(query txs --query "queued-pubkey-created.pubkey='$key' AND tx.height > $stopped_max")
  evidence=$(jq -ce --arg key "$key" --arg creator "$generator" --arg expiry "$expiry" \
    --arg activation "$activation" '
      .txs | select(length == 1) | .[0] |
      select((.code // 0) == 0 and (.height | tonumber) < ($activation | tonumber)) |
      select(any(.events[]; .type == "queued-pubkey-created" and
        (.attributes | from_entries |
          .pubkey == $key and .creator == $creator and .["expiry-height"] == $expiry and
          .["active-pubkey-expiry-height"] == $activation))) |
      {key_id:$key, queue_tx:.txhash, queued_at:(.height|tonumber), expiry:($expiry|tonumber)}' <<< "$tx") ||
    fail "Missing successful queue transaction for the upgraded generator key $key"
  hash=$(jq -er '.queue_tx' <<< "$evidence")
  grep -Fq "Tx Broadcasted: $hash" "${client_logs[1]}" ||
    fail "Upgraded ShareGenerationClient did not broadcast queue transaction $hash"
  printf '%s\n' "$evidence"
}

check_active_key() {
  local module=$1 height=$2 key=$3
  query "$module" show-active-pub-key --height "$height" |
    jq -e --arg key "$key" '.active_pubkey.public_key == $key' >/dev/null ||
    fail "$module: expected active key $key at committed height $height"
}

record_activation() {
  local label=$1 previous=$2 key=$3 height=$4
  query keyshare show-active-pub-key --height "$((height-1))" |
    jq -e --arg previous "$previous" --arg key "$key" '
      .active_pubkey.public_key == $previous and .queued_pubkey.public_key == $key' >/dev/null ||
    fail "$label: expected previous active and queued keys before height $height"
  check_active_key keyshare "$height" "$key"
  check_active_key pep "$height" "$key"
  jq -cn --arg label "$label" --arg key "$key" --argjson height "$height" \
    '{epoch:$label, key_id:$key, activated_at:$height}' | tee -a "$run/evidence/activations.jsonl"
}

check_key() {
  local label=$1 target=$2 key pep deadline=$((SECONDS + block_timeout))
  until key=$(query keyshare show-decryption-key "$target" 2>/dev/null | jq -er '
    .decryption_key.data | select(type == "string" and length > 0)'); do
    health
    ((SECONDS < deadline)) || fail "$label: no keyshare decryption key at $target"
    sleep 1
  done
  pep=$(query pep latest-height | jq -er '.height | tonumber')
  ((pep >= target)) || fail "$label: PEP mirror stale (PEP $pep, keyshare $target)"
  printf '%s keyshare_height=%s pep_latest_height=%s key_sha256=%s\n' \
    "$label" "$target" "$pep" "$(printf '%s' "$key" | sha256sum | cut -d ' ' -f 1)" | tee -a "$run/evidence/keys.txt"
}

balance() {
  query bank balances "$recipient" | jq -er --arg denom "$denom" '.balances[] | select(.denom == $denom) | .amount | tonumber'
}

nonce() { query pep show-pep-nonce "$sender" | jq -er '.pep_nonce.nonce | tonumber'; }

ordinary_send() {
  local label=$1 before tx after amount=17
  before=$(balance)
  tx=$(send_tx "$label" "${homes[0]}" sender bank send "$sender" "$recipient" "$amount$denom")
  after=$(balance)
  ((after == before + amount)) || fail "$label: recipient balance did not increase by $amount"
  jq -c --arg label "$label" --argjson before "$before" --argjson after "$after" \
    '{label:$label, height, code, txhash, balance_before:$before, balance_after:$after}' <<< "$tx" | tee -a "$run/evidence/ordinary.jsonl"
}

submit_encrypted() {
  local label=$1 target=$2 key=$3 signed cipher tx index account
  encrypted_target=$target
  encrypted_balance=$(balance)
  encrypted_nonce=$(nonce)
  account=$(query auth account-info "$sender" | jq -er '.info.account_number | tonumber')
  daemon tx bank send "$sender" "$recipient" "23$denom" --from sender --generate-only --gas 200000 \
    --chain-id "$chain_id" --home "${homes[0]}" --keyring-backend test --node "$rpc_tcp" -o json > "$run/homes/unsigned.json"
  signed=$(daemon tx sign "$run/homes/unsigned.json" --from sender --offline --account-number "$account" \
    --sequence "$encrypted_nonce" --home "${homes[0]}" --keyring-backend test --chain-id "$chain_id")
  cipher=$(daemon encrypt "$target" "$key" "$signed" --home "${homes[0]}" --node "$rpc_tcp")
  tx=$(send_tx "$label" "${homes[0]}" sender pep submit-encrypted-tx "$cipher" "$target")
  index=$(jq -er --arg height "$target" '
    .events[] | select(.type == "new-encrypted-tx-submitted") |
    (.attributes | map({key, value}) | from_entries) |
    select(.["target-height"] == $height) | .index | tonumber
  ' <<< "$tx")
  encrypted_index=$index
  encrypted_submit_height=$(jq -er '.height | tonumber' <<< "$tx")
  encrypted_hash=$(jq -er '.txhash' <<< "$tx")
  encrypted_cipher=$cipher
  check_pending || fail "$label: encrypted transaction did not enter pending state"
  printf '%s submitted=%s height=%s target=%s index=%s\n' "$label" "$encrypted_hash" "$encrypted_submit_height" "$target" "$index" |
    tee -a "$run/evidence/encrypted.txt"
}

# Proto3 JSON may omit default-valued fields, including the pending height,
# the first index, and the false expired flag.
check_pending() {
  query pep show-encrypted-tx "$encrypted_target" "$encrypted_index" "$@" |
    jq -e --arg cipher "$encrypted_cipher" --arg sender "$sender" --argjson target "$encrypted_target" \
      --argjson index "$encrypted_index" '
      .encrypted_tx | .data == $cipher and .creator == $sender and (.target_height | tonumber) == $target and
      (.index // "0" | tonumber) == $index and (.processed_at_chain_height // "0" | tonumber) == 0 and
      (.expired // false) == false' >/dev/null
}

finish_encrypted() {
  local label=$1 processed result deadline=$((SECONDS + block_timeout)) after next_nonce
  until processed=$(query pep show-encrypted-tx "$encrypted_target" "$encrypted_index" |
    jq -er --arg cipher "$encrypted_cipher" '
      .encrypted_tx | select(.data == $cipher and (.expired // false) == false) |
      .processed_at_chain_height // "0" | tonumber | select(. > 0)'); do
    health
    ((SECONDS < deadline)) || fail "$label: encrypted execution was not recorded (target $encrypted_target)"
    sleep 1
  done
  result=$(rpc 0 "block_results?height=$processed")
  jq -c --arg height "$encrypted_target" --arg index "$encrypted_index" --arg creator "$sender" '
    .result.finalize_block_events[] | select(.type == "executed-encrypted-tx" or .type == "reverted-encrypted-tx") |
    (.attributes | from_entries) as $a | select($a.creator == $creator and $a.index == $index and
    ($a.identity // $a["target-height"] // $a.height) == $height) | {type, reason: $a.reason}
  ' <<< "$result" > "$run/evidence/$label-execution.json"
  jq -es 'length == 1 and .[0].type == "executed-encrypted-tx"' "$run/evidence/$label-execution.json" >/dev/null ||
    fail "$label: encrypted transaction failed at block $processed (see $label-execution.json)"
  after=$(balance)
  next_nonce=$(nonce)
  ((processed >= encrypted_target && after == encrypted_balance + 23 && next_nonce == encrypted_nonce + 1)) ||
    fail "$label: unexpected execution height, balance or PEP nonce"
  printf '%s executed height=%s balance=%s->%s nonce=%s->%s\n' \
    "$label" "$processed" "$encrypted_balance" "$after" "$encrypted_nonce" "$next_nonce" | tee -a "$run/evidence/encrypted.txt"
  check_key "$label" "$encrypted_target"
  encrypted_execution_height=$processed
}

# The result of committing H appears in header H+1.
hash_at() {
  local node=$1 height=$2 block successor
  block=$(rpc "$node" "block?height=$height")
  successor=$(rpc "$node" "block?height=$((height+1))")
  jq -cen --argjson block "$block" --argjson next "$successor" --arg height "$height" '
    select($block.result.block.header.height == $height) |
    {height:($height|tonumber), block_hash:$block.result.block_id.hash,
     app_hash:$next.result.block.header.app_hash} |
    select((.block_hash|test("^[A-F0-9]{64}$")) and (.app_hash|test("^[A-F0-9]{64}$")))'
}

check_hashes() {
  local height=$1 label=$2 expected=${3:-} i pair
  for ((i=0; i<node_count; i++)); do
    pair=$(hash_at "$i" "$height")
    jq -c --arg node "node$((i+1))" '. + {node:$node}' <<< "$pair" >> "$run/evidence/$label-hashes.jsonl"
    if [[ -z "$expected" ]]; then expected=$pair; fi
    [[ "$pair" == "$expected" ]] || fail "$label: node$((i+1)) hash mismatch at $height"
  done
  printf '%s %s\n' "$label" "$expected"
}

snapshot() {
  local label=$1 min i
  health
  min=$(min_synced) || fail "$label: a node is down, catching up, or more than two heights behind"
  for ((i=0; i<node_count; i++)); do
    rpc "$i" status | jq -c --arg node "node$((i+1))" '
      .result | {node:$node, height:(.sync_info.latest_block_height|tonumber),
      catching_up:.sync_info.catching_up, address:.validator_info.address,
      power:(.validator_info.voting_power|tonumber)}' >> "$run/evidence/$label-status.jsonl"
  done
  snapshot_height=$((min-1))
  check_hashes "$snapshot_height" "$label"
}

participation() {
  local label=$1 end=$2 start=$(( $2 - 7 )) i addr set block h emitted
  local expected="$run/evidence/validator-addresses.json"
  set=$(rpc 0 "validators?height=$end")
  jq -e --slurpfile expected "$expected" '
    [.result.validators[].address] | sort == ($expected[0]|sort)' <<< "$set" >/dev/null ||
    fail "$label: validator set does not match the five initialized validators"
  jq -e '[.result.validators[].voting_power|tonumber] | length == 5 and min > 0 and min == max' \
    <<< "$set" >/dev/null || fail "$label: voting weights differ"
  for ((h=start; h<=end; h++)); do
    block=$(rpc 0 "block?height=$((h+1))")
    jq -c --argjson h "$h" '
      .result.block.last_commit |
      select((.height|tonumber) == $h) |
      {height:$h, signers:[.signatures[] | select(.block_id_flag == 2) | .validator_address]}' <<< "$block" \
      >> "$run/evidence/$label-signers.jsonl"
  done
  for ((i=0; i<validator_count; i++)); do
    addr=${cons_addrs[i]}
    emitted=$(jq -Rrs --argjson start "$start" --argjson end "$end" '
      [split("\n")[] | fromjson? |
      select(.message == "KeyshareVE/ExtendVote: emit" and .height >= $start and .height <= $end and .bytes > 0) |
      .height] | unique | length' "${node_logs[i]}")
    jq -sce --arg address "$addr" --argjson emitted "$emitted" '
      {address:$address, commits:([.[] | select(.signers | index($address))] | length), vote_extensions:$emitted} |
      select(.commits > 0 and .vote_extensions > 0)' "$run/evidence/$label-signers.jsonl" |
      tee -a "$run/evidence/$label-participation.jsonl" ||
      fail "$label: node$((i+1)) did not sign commits and emit vote extensions in $start..$end"
  done
  jq -se 'length == 6 and .[5].power == 0 and (.[5].catching_up | not)' "$run/evidence/$label-status.jsonl" >/dev/null ||
    fail "$label: sixth node must be a synced non-validator"
}

observe_until() {
  local deadline=$1 last h last_progress=$SECONDS
  last=$(min_synced)
  while ((SECONDS < deadline)); do
    health
    if h=$(min_synced) && ((h > last)); then
      last=$h
      last_progress=$SECONDS
    fi
    ((SECONDS - last_progress < block_timeout)) || fail "No progress on all six nodes in the $phase observation window"
    sleep 2
  done
  snapshot "$2"
}

record_static_files() {
  local i home
  for ((i=0; i<node_count; i++)); do
    home=${homes[i]}
    sha256sum "$home/config/"{genesis.json,priv_validator_key.json,node_key.json,client.toml,config.toml,app.toml}
    if ((i < validator_count)); then sha256sum "$home/keysharer.yaml"; fi
  done
  sha256sum "$HOME"/{.fairyringclient,.ShareGenerationClient}/config.yml
}

record_boundary() {
  local i home f
  local boundary="$run/evidence"
  stop_group client_pids || fail "An auxiliary client failed to stop cleanly"
  stop_group node_pids || fail "A node failed to stop cleanly"
  # Run only after the old processes have released the database locks.
  for ((i=0; i<node_count; i++)); do
    home=${homes[i]}
    f="$boundary/stopped-node$((i+1)).json"
    timeout 15 "$run/bin/stopped-state" "$home/data" "$snapshot_height" > "$f"
    jq -e --slurpfile hashes "$boundary/before-swap-hashes.jsonl" '
      .blocks[0] == ($hashes[0] | del(.node))' "$f" >/dev/null ||
      fail "Stopped node$((i+1)) disagrees with the last live checkpoint"
    printf 'Stopped node%s: %s\n' "$((i+1))" "$(jq -c 'del(.blocks)' "$f")"
    if ((i < validator_count)); then
      jq -e '{height, round, step} | select((.height|tonumber) > 0)' "$home/data/priv_validator_state.json" \
        > "$boundary/signing-node$((i+1)).json"
      sha256sum "$home/data/priv_validator_state.json" >> "$boundary/stopped-signing.sha256"
    fi
  done
  jq -se '[.[].blocks[]] | group_by(.height) | all(
    (map(.block_hash) | unique | length) == 1 and
    (map(.app_hash // empty) | unique | length) <= 1)' "$boundary"/stopped-node*.json >/dev/null ||
    fail "Stopped nodes disagree at a common committed height"
  # Use the greatest stored block, including any tail pending replay.
  stopped_max=$(jq -ser 'map(.block_height) | max' "$boundary"/stopped-node*.json)
  ((encrypted_submit_height <= snapshot_height && encrypted_target > stopped_max)) ||
    fail "Cross-upgrade ciphertext was not committed and pending at shutdown"
  sha256sum --quiet -c "$boundary/static.sha256"
  sha256sum --quiet -c "$boundary/stopped-signing.sha256"
}

check_restarted_boundary() {
  local boundary="$run/evidence" i f app_height app_hash state_height store_height row h
  local handshake
  for ((i=0; i<node_count; i++)); do
    f="$boundary/stopped-node$((i+1)).json"
    read -r app_height app_hash state_height store_height < <(jq -r '
      [.app_height,.app_hash,.state_height,.block_height]|@tsv' "$f")
    handshake=$(jq -Rrsce --argjson app "$app_height" --arg hash "$app_hash" \
      --argjson state "$state_height" --argjson store "$store_height" '
      [split("\n")[] | fromjson? |
        select(.message == "ABCI Handshake App Info" or .message == "ABCI Replay Blocks" or
               (.message | strings | startswith("Completed ABCI Handshake")))] |
      select(any(.[]; .message == "ABCI Handshake App Info" and .height == $app and .hash == $hash) and
             any(.[]; .message == "ABCI Replay Blocks" and .appHeight == $app and .stateHeight == $state and .storeHeight == $store) and
             any(.[]; (.message | strings | startswith("Completed ABCI Handshake"))))
    ' "${node_logs[i]}") || fail "node$((i+1)): startup handshake does not match stopped state"
    printf '%s\n' "$handshake" > "$boundary/restart-node$((i+1)).json"
  done
  # Verify all recorded overlapping blocks after replay or block sync. For any
  # app commit present on disk, also compare the H+1 header's hash with it.
  while IFS= read -r row; do
    h=$(jq -r '.height' <<< "$row")
    if jq -e 'has("app_hash")' <<< "$row" >/dev/null; then
      check_hashes "$h" "resumed-$h" "$row"
    else
      local block_hash block
      block_hash=$(jq -r '.block_hash' <<< "$row")
      for ((i=0; i<node_count; i++)); do
        block=$(rpc "$i" "block?height=$h" | jq -er '.result.block_id.hash')
        [[ "$block" == "$block_hash" ]] || fail "node$((i+1)): replayed block hash differs at $h"
      done
      check_hashes "$h" "resumed-$h"
    fi
  done < <(jq -sc '[.[].blocks[]] | group_by(.height)[] | max_by(has("app_hash"))' "$boundary"/stopped-node*.json)
}

stage=genesis
init_network
printf '%s\n' "${cons_addrs[@]}" | jq -R . | jq -s . > "$run/evidence/validator-addresses.json"
stage=old-readiness
start_nodes
wait_height 2
register_validators
start_clients
wait_clients
old_keys=$(wait_epoch)
old_key=$(jq -er '.active.id' <<< "$old_keys")
old_expiry=$(jq -er '.active.expiry' <<< "$old_keys")
printf '%s\n' "$old_keys" | tee "$run/evidence/old-epochs.json"
wait_height "$((ve_height+9))"
check_key before-readiness "$(( $(min_synced) + 2 ))"
snapshot before-ready
old_ready=$SECONDS

stage=old-baseline
ordinary_send before-bank
submit_encrypted before-encrypted "$(( $(min_synced) + 12 ))" "$old_key"
finish_encrypted before-encrypted
observe_until "$((old_ready + before_seconds))" before-baseline
participation before-baseline "$snapshot_height"
printf 'Old baseline elapsed=%ss\n' "$((SECONDS - old_ready))" | tee -a "$run/evidence/timing.txt"

stage=before-swap
[[ $(epoch | jq -er .active.id) == "$old_key" ]] || fail "Active epoch rotated before the swap"
cross_target=$(( $(min_synced) + 24 ))
((cross_target + 12 < old_expiry)) || fail "Existing epoch too short to exercise the swap (increase EPOCH_BLOCKS)"
submit_encrypted across-swap "$cross_target" "$old_key"
wait_height "$((encrypted_submit_height+1))"
snapshot before-swap
record_static_files > "$run/evidence/static.sha256"
stage=stopped-boundary
record_boundary

stage=new-readiness
phase=new
node_logs=()
client_logs=()
start_nodes
wait_height "$((stopped_max+1))"
start_clients
wait_clients
check_restarted_boundary
sha256sum --quiet -c "$run/evidence/static.sha256"
[[ $(epoch | jq -er .active.id) == "$old_key" ]] || fail "Existing IBE epoch did not survive the swap"
check_pending --height "$stopped_max" || fail "Cross-upgrade ciphertext was missing from preserved state"
new_ready=$SECONDS
snapshot after-ready

stage=new-existing-epoch
finish_encrypted across-swap
ordinary_send after-bank
# The cross-upgrade ciphertext exercised the previous epoch with the new node
# binaries. Its key must have been produced beyond the stopped boundary.
((cross_target > stopped_max && cross_target < old_expiry)) || fail "Missing post-swap key under the existing epoch"
snapshot after-existing-epoch

stage=new-subsequent-epoch
# Wait until the original queued key naturally becomes active, and the
# restarted generator has produced its replacement queue entry.
wait_height "$((old_expiry+1))"
new_keys=$(wait_epoch "$old_key")
printf '%s\n' "$new_keys" | tee "$run/evidence/new-epochs.json"
jq -e --argjson previous "$old_keys" '
  .active == $previous.queued and .queued.id != $previous.queued.id' <<< "$new_keys" >/dev/null ||
  fail "Subsequent epoch activation and queue renewal did not match the original key schedule"
new_key=$(jq -er '.active.id' <<< "$new_keys")
record_activation old-queued "$old_key" "$new_key" "$old_expiry"
generated_key=$(jq -er '.queued.id' <<< "$new_keys")
generated_expiry=$(jq -er '.queued.expiry' <<< "$new_keys")
generated_activation=$(jq -er '.active.expiry' <<< "$new_keys")
[[ "$generated_key" != "$old_key" ]] || fail "Upgraded generator reused the original active key"
record_generated_key "$generated_key" "$generated_expiry" "$generated_activation" |
  tee "$run/evidence/upgraded-generator-queue.json"
submit_encrypted next-epoch-encrypted "$(( $(min_synced) + 12 ))" "$new_key"
finish_encrypted next-epoch-encrypted

stage=new-observation
observe_until "$((new_ready + after_seconds))" after-observation
participation after-observation "$snapshot_height"
printf 'New observation elapsed=%ss\n' "$((SECONDS - new_ready))" | tee -a "$run/evidence/timing.txt"

stage=upgraded-generator-epoch
printf 'Waiting for the upgraded generator key to activate at height %s (timeout %ss)\n' \
  "$generated_activation" "$epoch_timeout"
wait_height "$generated_activation" "$epoch_timeout"
record_activation upgraded-generator "$new_key" "$generated_key" "$generated_activation"
generated_target=$(( $(min_synced) + 12 ))
((generated_target < generated_expiry)) || fail "Upgraded generator epoch expires before the transfer target"
submit_encrypted upgraded-generator-encrypted "$generated_target" "$generated_key"
finish_encrypted upgraded-generator-encrypted
check_active_key keyshare "$encrypted_execution_height" "$generated_key"
check_active_key pep "$encrypted_execution_height" "$generated_key"
wait_height "$((encrypted_execution_height+1))"
check_hashes "$generated_activation" upgraded-generator-activation
check_hashes "$encrypted_execution_height" upgraded-generator-execution
snapshot upgraded-generator-epoch
participation upgraded-generator-epoch "$snapshot_height"
printf 'Total upgraded elapsed=%ss\n' "$((SECONDS - new_ready))" | tee -a "$run/evidence/timing.txt"

stage=final-shutdown
stop_group client_pids || fail "Upgraded auxiliary clients failed to stop cleanly"
stop_group node_pids || fail "Upgraded nodes failed to stop cleanly"
printf 'PASS. Evidence: %s/evidence\n' "$run"
