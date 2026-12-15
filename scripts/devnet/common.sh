#!/usr/bin/env bash

devnet_error() {
  echo "ERROR: $*" >&2
  return 1
}

devnet_wait() {
  local description=$1 deadline=$((SECONDS + $2))
  shift 2
  until "$@"; do
    if (( SECONDS >= deadline )); then
      devnet_error "timed out waiting for $description"
      return 1
    fi
    sleep 1
  done
}

devnet_tx_included() {
  local hash=$1 response
  response=$(curl -fsS --max-time 3 "$RPC_HTTP/tx?hash=0x$hash" 2>/dev/null) || return 1
  jq -ce '.result | select(.tx_result != null)' <<<"$response"
}

devnet_wait_tx() {
  local hash
  hash=$(jq -er '.txhash | select(test("^[0-9A-Fa-f]{64}$"))' <<<"$1") || return 1
  devnet_wait "transaction $hash inclusion" "${DEVNET_TX_TIMEOUT:-45}" devnet_tx_included "$hash"
}

devnet_height() {
  curl -fsS --max-time 3 "$RPC_HTTP/status" 2>/dev/null |
    jq -er --arg chain "$CHAINID" '.result | select(.node_info.network == $chain) | .sync_info.latest_block_height | tonumber'
}

devnet_at_height() {
  local height
  height=$(devnet_height) || return 1
  (( height >= $1 ))
}
