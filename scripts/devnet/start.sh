#!/usr/bin/env bash
set -euo pipefail
umask 077
shopt -s inherit_errexit

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
cd "$ROOT_DIR"
source scripts/devnet/common.sh

CHAIN_DIR=$(realpath -m "${DEVNET_DIR:-$ROOT_DIR/devnet_data}")
CHAINID=fairyring_devnet
CHAIN_HOME="$CHAIN_DIR/$CHAINID"
RPC_HTTP=http://127.0.0.1:26657
RPC_NODE=tcp://127.0.0.1:26657
P2PPORT=26656
RPCPORT=26657
RESTPORT=1317
ROSETTA=8080
GRPCPORT=9090
VE_ENABLE_HEIGHT=${VE_ENABLE_HEIGHT:-30}
KEYSHARER_INVALID_SHARE_PAUSE_THRESHOLD=${KEYSHARER_INVALID_SHARE_PAUSE_THRESHOLD:-3}
APP_PRIV_HEX=${APP_PRIV_HEX:-}
ZKP_GENESIS_TRUSTED_CONTRACT=${ZKP_GENESIS_TRUSTED_CONTRACT:-fairy14hj2tavq8fpesdwxxcu44rty3hh90vhujrvcmstl4zr3txmfvw9stsyf7v}
WITH_FAIRYPORT=${DEVNET_WITH_FAIRYPORT:-1}
DEPS_DIR=$(realpath -m "${DEVNET_DEPS_DIR:-$ROOT_DIR/.devnet_deps}")

process_start() {
  awk '{print $22}' "/proc/$1/stat" 2>/dev/null
}

stop_devnet() {
  local file pid started
  for file in "$CHAIN_DIR"/pids/*.pid; do
    [[ -f "$file" ]] || continue
    read -r pid started < "$file"
    if [[ "$pid" =~ ^[0-9]+$ && -n "$started" && "$(process_start "$pid")" == "$started" ]]; then
      kill -- "-$pid" 2>/dev/null || true
    fi
  done
}

if [[ "${1:-}" == stop ]]; then
  stop_devnet
  exit 0
fi

for tool in git go jq curl python3 bwrap setsid; do
  command -v "$tool" >/dev/null || devnet_error "missing $tool"
done
[[ "$VE_ENABLE_HEIGHT" =~ ^[1-9][0-9]*$ ]] || devnet_error "VE_ENABLE_HEIGHT must be positive"
[[ "$WITH_FAIRYPORT" == 0 || "$WITH_FAIRYPORT" == 1 ]] || devnet_error "DEVNET_WITH_FAIRYPORT must be 0 or 1"
[[ ! -e "$CHAIN_DIR" ]] || devnet_error "$CHAIN_DIR already exists. Stop its devnet or select a fresh DEVNET_DIR."

# Probe the exact local listeners without stopping any existing processes.
python3 - "$P2PPORT" "$RPCPORT" "$RESTPORT" "$GRPCPORT" <<'PY'
import socket
import sys

for port in map(int, sys.argv[1:]):
    with socket.socket() as sock:
        try:
            sock.bind(("127.0.0.1", port))
        except OSError as exc:
            sys.exit(f"Devnet cannot bind local port {port}: {exc}")
PY

mkdir -p "$CHAIN_HOME" "$CHAIN_DIR/bin" "$CHAIN_DIR/pids" "$CHAIN_DIR/config"
export FAIRYRINGD_HOME="$CHAIN_HOME"
build_client() {
  local name=$1 url=$2 ref=$3 repo="$DEPS_DIR/$1.git" dest="$CHAIN_DIR/bin/$1"
  local revision source
  mkdir -p "$DEPS_DIR"
  if [[ ! -d "$repo" ]]; then
    git init --quiet --bare "$repo"
  fi
  git -C "$repo" fetch --depth=1 --no-tags "$url" "$ref"
  revision=$(git -C "$repo" rev-parse FETCH_HEAD)
  source=$(mktemp -d "$DEPS_DIR/$name.XXXXXX")
  git -C "$repo" archive "$revision" | tar -x -C "$source"
  (cd "$source" && GOWORK=off go build -mod=readonly -o "$dest" .) >&2
  printf '%s %s\n' "$name" "$revision" >> "$CHAIN_DIR/revisions.txt"
  printf '%s\n' "$dest"
}

BINARY=${DEVNET_FAIRYRINGD:-$CHAIN_DIR/bin/fairyringd}
if [[ -z "${DEVNET_FAIRYRINGD:-}" ]]; then
  go build -mod=readonly -tags netgo -o "$BINARY" ./cmd/fairyringd
fi
FAIRYRINGCLIENT=${DEVNET_FAIRYRINGCLIENT:-}
if [[ -z "$FAIRYRINGCLIENT" ]]; then
  FAIRYRINGCLIENT=$(build_client fairyringclient https://github.com/Fairblock/fairyringclient.git refs/heads/ibe-security-fix)
fi
SHAREGENERATIONCLIENT=${DEVNET_SHAREGENERATIONCLIENT:-}
if [[ -z "$SHAREGENERATIONCLIENT" ]]; then
  SHAREGENERATIONCLIENT=$(build_client ShareGenerationClient https://github.com/Fairblock/ShareGenerationClient.git refs/heads/ibe-security-fix)
fi
FAIRYPORT=${DEVNET_FAIRYPORT:-}
if [[ "$WITH_FAIRYPORT" == 1 && -z "$FAIRYPORT" ]]; then
  # This revision implements the Cosmos-to-Cosmos configuration used by this devnet.
  FAIRYPORT=$(build_client fairyport https://github.com/Fairblock/fairyport.git fe8790bf550d6961cdc864917943170cedc8a3d3)
fi

BINARY=$(realpath -e "$BINARY")
FAIRYRINGCLIENT=$(realpath -e "$FAIRYRINGCLIENT")
SHAREGENERATIONCLIENT=$(realpath -e "$SHAREGENERATIONCLIENT")
binaries=("$BINARY" "$FAIRYRINGCLIENT" "$SHAREGENERATIONCLIENT")
if [[ "$WITH_FAIRYPORT" == 1 ]]; then
  FAIRYPORT=$(realpath -e "$FAIRYPORT")
  binaries+=("$FAIRYPORT")
fi
for binary in "${binaries[@]}"; do
  [[ -x "$binary" ]] || devnet_error "$binary is not executable"
  go version -m "$binary" >> "$CHAIN_DIR/revisions.txt"
done
printf '%s\n' "$BINARY" > "$CHAIN_DIR/fairyringd.path"

trap 'status=$?; if (( status != 0 )); then stop_devnet; echo "Devnet startup failed. See $CHAIN_DIR/*.log" >&2; fi' EXIT

start_service() {
  local name=$1 pid
  shift
  nohup setsid "$@" </dev/null > "$CHAIN_DIR/$name.log" 2>&1 &
  pid=$!
  printf '%s %s\n' "$pid" "$(process_start "$pid")" > "$CHAIN_DIR/pids/$name.pid"
}

service_running() {
  local pid started
  read -r pid started < "$CHAIN_DIR/pids/$1.pid"
  [[ -n "$started" && "$(process_start "$pid")" == "$started" ]] &&
    [[ "$(ps -o stat= -p "$pid")" != Z* ]]
}
VAL_MNEMONIC_1="clock post desk civil pottery foster expand merit dash seminar song memory figure uniform spice circle try happy obvious trash crime hybrid hood cushion"

WALLET_MNEMONIC_1="banner spread envelope side kite person disagree path silver will brother under couch edit food venture squirrel civil budget number acquire point work mass"
WALLET_MNEMONIC_2="veteran try aware erosion drink dance decade comic dawn museum release episode original list ability owner size tuition surface ceiling depth seminar capable only"
WALLET_MNEMONIC_3="vacuum burst ordinary enact leaf rabbit gather lend left chase park action dish danger green jeans lucky dish mesh language collect acquire waste load"
WALLET_MNEMONIC_4="open attitude harsh casino rent attitude midnight debris describe spare cancel crisp olive ride elite gallery leaf buffalo sheriff filter rotate path begin soldier"
WALLET_MNEMONIC_5="sleep garage unaware monster slide cruel barely blade sudden basic review mimic screen box human wing ritual use smooth ripple tuna ostrich pony eye"
WALLET_MNEMONIC_6="polar account muffin credit dice holiday honey diesel faculty maze senior curve clap hard similar club evolve wolf stable hedgehog secret used rebuild help"

RLY_MNEMONIC_1="alley afraid soup fall idea toss can goose become valve initial strong forward bright dish figure check leopard decide warfare hub unusual join cart"

echo "Initializing $CHAINID ..."
"$BINARY" init devnet --home "$CHAIN_HOME" --default-denom ufair --chain-id=$CHAINID &> /dev/null

echo "Adding genesis accounts..."
printf '%s\n' "$VAL_MNEMONIC_1" | "$BINARY" keys add val1 --home "$CHAIN_HOME" --recover --keyring-backend test >/dev/null 2>&1
printf '%s\n' "$WALLET_MNEMONIC_1" | "$BINARY" keys add wallet1 --home "$CHAIN_HOME" --recover --keyring-backend test >/dev/null 2>&1
printf '%s\n' "$WALLET_MNEMONIC_2" | "$BINARY" keys add wallet2 --home "$CHAIN_HOME" --recover --keyring-backend test >/dev/null 2>&1
printf '%s\n' "$WALLET_MNEMONIC_3" | "$BINARY" keys add wallet3 --home "$CHAIN_HOME" --recover --keyring-backend test >/dev/null 2>&1
printf '%s\n' "$WALLET_MNEMONIC_4" | "$BINARY" keys add wallet4 --home "$CHAIN_HOME" --recover --keyring-backend test >/dev/null 2>&1
printf '%s\n' "$WALLET_MNEMONIC_5" | "$BINARY" keys add wallet5 --home "$CHAIN_HOME" --recover --keyring-backend test >/dev/null 2>&1
printf '%s\n' "$WALLET_MNEMONIC_6" | "$BINARY" keys add wallet6 --home "$CHAIN_HOME" --recover --keyring-backend test >/dev/null 2>&1

printf '%s\n' "$RLY_MNEMONIC_1" | "$BINARY" keys add rly1 --home "$CHAIN_HOME" --recover --keyring-backend test >/dev/null 2>&1

VAL1_ADDR=$("$BINARY" keys show val1 --home "$CHAIN_HOME" -a --keyring-backend test)
WALLET1_ADDR=$("$BINARY" keys show wallet1 --home "$CHAIN_HOME" -a --keyring-backend test)
WALLET2_ADDR=$("$BINARY" keys show wallet2 --home "$CHAIN_HOME" -a --keyring-backend test)
WALLET3_ADDR=$("$BINARY" keys show wallet3 --home "$CHAIN_HOME" -a --keyring-backend test)
WALLET4_ADDR=$("$BINARY" keys show wallet4 --home "$CHAIN_HOME" -a --keyring-backend test)
WALLET5_ADDR=$("$BINARY" keys show wallet5 --home "$CHAIN_HOME" -a --keyring-backend test)
WALLET6_ADDR=$("$BINARY" keys show wallet6 --home "$CHAIN_HOME" -a --keyring-backend test)
RLY1_ADDR=$("$BINARY" keys show rly1 --home "$CHAIN_HOME" -a --keyring-backend test)

"$BINARY" genesis add-genesis-account $VAL1_ADDR 1000000000000ufair --home "$CHAIN_HOME" --keyring-backend test
"$BINARY" genesis add-genesis-account $WALLET1_ADDR 10000000000000000ufair,1000000000000fusdc --home "$CHAIN_HOME" --keyring-backend test
"$BINARY" genesis add-genesis-account $WALLET2_ADDR 1000000000000ufair --home "$CHAIN_HOME" --keyring-backend test
"$BINARY" genesis add-genesis-account $WALLET3_ADDR 1000000000000ufair --vesting-amount 1000000000000ufair --vesting-start-time $(date +%s) --vesting-end-time $(($(date '+%s') + 100000023)) --home "$CHAIN_HOME" --keyring-backend test
"$BINARY" genesis add-genesis-account $WALLET4_ADDR 1000000000000ufair --vesting-amount 1000000000000ufair --vesting-start-time $(date +%s) --vesting-end-time $(($(date '+%s') + 100000023)) --home "$CHAIN_HOME" --keyring-backend test
"$BINARY" genesis add-genesis-account $WALLET5_ADDR 1000000000000ufair --home "$CHAIN_HOME" --keyring-backend test
"$BINARY" genesis add-genesis-account $WALLET6_ADDR 10000000000000000ufair --home "$CHAIN_HOME" --keyring-backend test
"$BINARY" genesis add-genesis-account $RLY1_ADDR 1000000000000ufair --home "$CHAIN_HOME" --keyring-backend test

echo "Creating and collecting gentx..."
"$BINARY" genesis gentx val1 100000000000ufair --home "$CHAIN_HOME" --chain-id $CHAINID --keyring-backend test
"$BINARY" genesis collect-gentxs --home "$CHAIN_HOME" &> /dev/null
echo "Changing defaults and ports in app.toml and config.toml files..."

sed -i -e 's/cors_allowed_origins = \[\]/cors_allowed_origins = \["*"\]/g' "$CHAIN_HOME"/config/config.toml
sed -i -e 's#"tcp://0.0.0.0:26656"#"tcp://127.0.0.1:'"$P2PPORT"'"#g' "$CHAIN_HOME"/config/config.toml
sed -i -e 's#"tcp://127.0.0.1:26657"#"tcp://127.0.0.1:'"$RPCPORT"'"#g' "$CHAIN_HOME"/config/config.toml
sed -i -e 's/^timeout_commit = .*/timeout_commit = "'"${DEVNET_BLOCK_TIME:-5s}"'"/' "$CHAIN_HOME"/config/config.toml
sed -i -e 's/timeout_propose = "3s"/timeout_propose = "5s"/g' "$CHAIN_HOME"/config/config.toml
sed -i -e 's/index_all_keys = false/index_all_keys = true/g' "$CHAIN_HOME"/config/config.toml

# Increase RPC max request body size to allow large transactions (e.g., 500 transfers with proofs)
# Default is usually 1MB, increase to 50MB to handle large batch transactions
if ! grep -q "max_body_bytes" "$CHAIN_HOME"/config/config.toml; then
    # Add max_body_bytes setting to [rpc] section if it doesn't exist
    sed -i '/\[rpc\]/a max_body_bytes = 52428800' "$CHAIN_HOME"/config/config.toml
else
    # Update existing max_body_bytes setting
    sed -i -e 's/^max_body_bytes = .*/max_body_bytes = 52428800/g' "$CHAIN_HOME"/config/config.toml
fi

# Increase CometBFT mempool tx size limit (network-level) to match app and genesis limits
# Default max_tx_bytes here is usually 1MB; bump to 50MB so large txs pass CheckTx
if grep -q "^max_tx_bytes" "$CHAIN_HOME"/config/config.toml; then
    sed -i -e 's/^max_tx_bytes = .*/max_tx_bytes = 52428800/g' "$CHAIN_HOME"/config/config.toml
fi

sed -i -e 's/cors = false/cors = true/g' "$CHAIN_HOME"/config/app.toml
sed -i -e '/^\[api\]/,/^\[/s/^enable = false/enable = true/' "$CHAIN_HOME"/config/app.toml
sed -i -e 's/swagger = false/swagger = true/g' "$CHAIN_HOME"/config/app.toml
sed -i -e 's#"tcp://localhost:1317"#"tcp://localhost:'"$RESTPORT"'"#g' "$CHAIN_HOME"/config/app.toml
sed -i -e 's#":8080"#":'"$ROSETTA"'"#g' "$CHAIN_HOME"/config/app.toml
sed -i -e 's/minimum-gas-prices = ""/minimum-gas-prices = "0ufair"/g' "$CHAIN_HOME"/config/app.toml

# Increase transaction size limits to allow large batch transactions with proofs
# Default max_tx_bytes is usually 1MB, increase to 50MB
# First ensure [mempool] section exists
if ! grep -q "^\[mempool\]" "$CHAIN_HOME"/config/app.toml; then
    echo "" >> "$CHAIN_HOME"/config/app.toml
    echo "[mempool]" >> "$CHAIN_HOME"/config/app.toml
fi

if ! grep -q "^max_tx_bytes" "$CHAIN_HOME"/config/app.toml; then
    # Add max_tx_bytes setting after [mempool] section
    sed -i '/^\[mempool\]/a max_tx_bytes = 52428800' "$CHAIN_HOME"/config/app.toml
else
    # Update existing max_tx_bytes setting
    sed -i -e 's/^max_tx_bytes = .*/max_tx_bytes = 52428800/g' "$CHAIN_HOME"/config/app.toml
fi

# The application supplies its wasm capabilities.
sed -i -E 's/^query_gas_limit = .*/query_gas_limit = 3000000/' "$CHAIN_HOME/config/app.toml"

echo "Changing genesis.json..."
sed -i -e 's/"max_deposit_period": "172800s"/"max_deposit_period": "10s"/g' "$CHAIN_HOME"/config/genesis.json
sed -i -e 's/"voting_period": "172800s"/"voting_period": "10s"/g' "$CHAIN_HOME"/config/genesis.json
sed -i -e 's/"reward_delay_time": "604800s"/"reward_delay_time": "0s"/g' "$CHAIN_HOME"/config/genesis.json

# Increase max_tx_bytes in genesis.json to allow large transactions
# Default is usually 1MB (1048576), increase to 50MB (52428800)
# This is the most important setting as it's enforced at consensus level
# Use jq to properly modify JSON instead of sed to avoid syntax errors
jq --arg veh "$VE_ENABLE_HEIGHT" '
  .consensus.params.abci.vote_extensions_enable_height = $veh |
  .consensus.params.block.max_tx_bytes = "52428800" |
  .consensus.params.evidence.max_tx_bytes = "52428800"
' "$CHAIN_HOME/config/genesis.json" > "$CHAIN_HOME/config/genesis.json.tmp"
mv "$CHAIN_HOME/config/genesis.json.tmp" "$CHAIN_HOME/config/genesis.json"

# ZKP module: trusted CosmWasm contracts and authority at genesis
if command -v jq &> /dev/null; then
  jq \
    --arg addr "$ZKP_GENESIS_TRUSTED_CONTRACT" \
    --arg authority "$WALLET1_ADDR" \
    '.app_state.zkp //= {} |
     .app_state.zkp.trusted_contracts = [$addr] |
     .app_state.zkp.params //= {} |
     .app_state.zkp.params.authority = $authority' \
    "$CHAIN_HOME"/config/genesis.json > "$CHAIN_HOME"/config/genesis.json.tmp && mv "$CHAIN_HOME"/config/genesis.json.tmp "$CHAIN_HOME"/config/genesis.json
fi

sed -i -e 's/"trusted_addresses": \[\]/"trusted_addresses": \["'"$VAL1_ADDR"'","'"$RLY1_ADDR"'","'"$WALLET5_ADDR"'"\]/g' "$CHAIN_HOME"/config/genesis.json
TRUSTED_PARTIES='{"client_id": "07-tendermint-0", "connection_id": "connection-0", "channel_id": "channel-0"}'

sed -i -e 's/"trusted_counter_parties": \[\]/"trusted_counter_parties": \['"$TRUSTED_PARTIES"'\]/g' "$CHAIN_HOME"/config/genesis.json
sed -i -e 's/"key_expiry": "100"/"key_expiry": "1000000"/g' "$CHAIN_HOME"/config/genesis.json
sed -i -e 's/"is_source_chain": false/"is_source_chain": true/g' "$CHAIN_HOME"/config/genesis.json

# ─────────────── Vote Extensions: keysharer.yaml ───────────────
# Needed so the validator can attach VE payloads (keyshares) during consensus.
# If APP_PRIV_HEX env var isn't set, derive it from the val1 key in the local keyring.
if [ -z "$APP_PRIV_HEX" ]; then
  APP_PRIV_HEX=$(printf 'y\n' | "$BINARY" keys export val1 --home "$CHAIN_HOME" --unsafe --unarmored-hex --keyring-backend test 2>/dev/null | tail -n 1 | tr -d '\r\n')
fi

[[ "$APP_PRIV_HEX" =~ ^[[:xdigit:]]{64}$ ]] || devnet_error "could not derive the local validator key"

cat > "$CHAIN_HOME/keysharer.yaml" <<EOF
enabled: true
validator_account: "$VAL1_ADDR"
app_secp256k1_priv_hex: "$APP_PRIV_HEX"
invalid_share_pause_threshold: $KEYSHARER_INVALID_SHARE_PAUSE_THRESHOLD
EOF
cp -f "$CHAIN_HOME/keysharer.yaml" "$CHAIN_HOME"/config/keysharer.yaml

# The pinned clients' optional metrics listeners bind all interfaces. An out-of-range
# port disables those listeners in these local config copies.
CLIENT_HOME="$CHAIN_DIR/client-home"
mkdir -p "$CLIENT_HOME/.fairyringclient" "$CLIENT_HOME/.ShareGenerationClient"
sed '/^metricsport:/d' scripts/devnet/fairyringclient_config.yml > "$CLIENT_HOME/.fairyringclient/config.yml"
sed '/^metricsport:/d' scripts/devnet/sharegenerationclient_config.yml > "$CLIENT_HOME/.ShareGenerationClient/config.yml"
printf '\nmetricsport: 65536\nsubmitblockwisekeyshares: false\n' >> "$CLIENT_HOME/.fairyringclient/config.yml"
printf '\nmetricsport: 65536\n' >> "$CLIENT_HOME/.ShareGenerationClient/config.yml"

# These client revisions reread their default config in the start command.
# Present the devnet configs at those paths only inside the client processes.
start_key_client() {
  local name=$1 binary=$2 config_dir=$3
  local wasmvm_lib="$(go env GOMODCACHE)/github.com/!cosm!wasm/wasmvm/v2@v2.0.3/internal/api/libwasmvm.x86_64.so"

  [[ -f "$wasmvm_lib" ]] || devnet_error "Missing WasmVM library: $wasmvm_lib"

  start_service "$name" bwrap --ro-bind / / --dev-bind /dev /dev --unshare-pid --proc /proc \
    --ro-bind "$CLIENT_HOME" "$HOME" --tmpfs /run --ro-bind "$binary" /run/devnet-client \
    --dir /run/devnet-lib \
    --ro-bind "$wasmvm_lib" /run/devnet-lib/libwasmvm.x86_64.so \
    --setenv LD_LIBRARY_PATH /run/devnet-lib \
    --chdir /run /run/devnet-client start --config "$HOME/$config_dir/config.yml"
}
if [[ "$WITH_FAIRYPORT" == 1 ]]; then
  cp scripts/devnet/config.yml "$CHAIN_DIR/config/fairyport.yml"
fi

start_service fairyringd "$BINARY" start --log_level info --log_format json \
  --home "$CHAIN_HOME" --pruning=nothing --grpc.address="127.0.0.1:$GRPCPORT" \
  --api.address="tcp://127.0.0.1:$RESTPORT" --p2p.laddr="tcp://127.0.0.1:$P2PPORT" --rpc.laddr="$RPC_NODE"

node_past_start() { service_running fairyringd && devnet_at_height 2; }
devnet_wait "block production on $RPC_HTTP" "${DEVNET_READY_TIMEOUT:-240}" node_past_start
registration=$("$BINARY" tx keyshare register-validator --from val1 --gas-prices 1ufair   --home "$CHAIN_HOME" --chain-id "$CHAINID" --node "$RPC_NODE"   --keyring-backend test --broadcast-mode sync -o json -y)
jq -e '(.code | tonumber) == 0' <<<"$registration" >/dev/null
registered_tx=$(devnet_wait_tx "$registration")
jq -e --arg address "$VAL1_ADDR" '
  (.tx_result.code | tonumber) == 0 and
  any(.tx_result.events[]; .type == "new-validator-registered" and
    any(.attributes[]; .key == "creator" and .value == $address))
' <<<"$registered_tx" >/dev/null

start_key_client ShareGenerationClient "$SHAREGENERATIONCLIENT" .ShareGenerationClient
active_pubkey() {
  service_running ShareGenerationClient &&
    "$BINARY" query keyshare show-active-pub-key --home "$CHAIN_HOME" --node "$RPC_NODE" -o json 2>/dev/null |
    jq -e '.active_pubkey.public_key | strings | length > 0' >/dev/null
}
devnet_wait "an active IBE public key" "${DEVNET_READY_TIMEOUT:-240}" active_pubkey

start_key_client fairyringclient "$FAIRYRINGCLIENT" .fairyringclient
ready_key_height=$(( $(devnet_height) + 2 ))
if (( ready_key_height <= VE_ENABLE_HEIGHT )); then ready_key_height=$((VE_ENABLE_HEIGHT + 1)); fi
keys_ready() {
  service_running fairyringd && service_running fairyringclient && service_running ShareGenerationClient &&
    devnet_at_height "$((ready_key_height + 2))" &&
    "$BINARY" query keyshare show-decryption-key "$ready_key_height" --home "$CHAIN_HOME" --node "$RPC_NODE" -o json 2>/dev/null |
    jq -e '.decryption_key.data | strings | test("^[[:xdigit:]]{192}$")' >/dev/null
}
devnet_wait "post-activation VE decryption key for height $ready_key_height" "${DEVNET_READY_TIMEOUT:-240}" keys_ready
if [[ "$WITH_FAIRYPORT" == 1 ]]; then
  cp "$CHAIN_DIR/config/fairyport.yml" "$CHAIN_DIR/config/config.yml"
  (cd "$CHAIN_DIR/config" && start_service fairyport "$FAIRYPORT" start --config "$CHAIN_DIR/config/fairyport.yml")
  devnet_wait "Fairyport startup" 10 service_running fairyport
fi
printf 'Ready %s | validator %s | vote extensions at %s | decryption key at %s\n' \
  "$CHAINID" "$VAL1_ADDR" "$VE_ENABLE_HEIGHT" "$ready_key_height"
printf 'RPC %s | REST http://127.0.0.1:%s | gRPC 127.0.0.1:%s | logs %s\n' \
  "$RPC_HTTP" "$RESTPORT" "$GRPCPORT" "$CHAIN_DIR"
