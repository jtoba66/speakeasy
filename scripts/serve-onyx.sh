#!/usr/bin/env bash
# Runs a vault relayer and the app against the onyx testnet, once the vault
# is deployed. It sends transactions only when visitors send or withdraw
# through the relayer, and inserts their deposits into the tree. It does
# not deploy anything.
#
# Usage: VAULT=gno.land/r/<you>/speakeasy RELAYER_URL=https://relay.example scripts/serve-onyx.sh
# Env:   VAULT        realm path of the deployed vault (required)
#        RELAYER_URL  the relayer's public HTTPS URL, as browsers reach it (required)
#        SPEAKEASY_MNEMONIC  the relayer key (asked if unset; never pass it on the command line)
#        RELAY_LISTEN default 127.0.0.1:8545, WEB_LISTEN default 127.0.0.1:8090
#                     (put both behind a TLS reverse proxy)
set -euo pipefail
cd "$(dirname "$0")/.."

: "${VAULT:?set VAULT to the deployed vault realm path}"
: "${RELAYER_URL:?set RELAYER_URL to the public https URL of the relayer}"
CHAIN=onyx-1
# Nodes in failover order: the official RPC, then a community one.
RPC=https://rpc.onyx.testnets.gno.land:443,https://rpc.onyx-1.gno.aviaone.com
if [[ -z "${SPEAKEASY_MNEMONIC:-}" ]]; then
  read -r -s -p "relayer mnemonic: " SPEAKEASY_MNEMONIC; echo
  export SPEAKEASY_MNEMONIC
fi

[[ -f web/speakeasy.wasm && -f web/wasm_exec.js ]] || make web
KEYS=${SPEAKEASY_KEYS:-keys/ceremony}
[[ -f $KEYS/transact.pk ]] || { echo "$KEYS has no proving keys: run make keys (they must be the ones the vault was deployed with)" >&2; exit 1; }
bin=$(mktemp -d)/speakeasy
CGO_ENABLED=0 go build -o "$bin" ./cmd/speakeasy

pids=()
cleanup() { for p in "${pids[@]:-}"; do [[ -n "$p" ]] && kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT INT TERM

"$bin" relay -no-pool -vault "$VAULT" -remote "$RPC" -chainid "$CHAIN" -tor off \
  -listen "${RELAY_LISTEN:-127.0.0.1:8545}" -trust-proxy -min-balance 5000000 &
pids+=($!)
"$bin" web -vault "$VAULT" -vault-relayer-url "$RELAYER_URL" -remote "$RPC" -chainid "$CHAIN" \
  -chain-name "Gno.land onyx" \
  -explorer "https://gnoscan.io/transactions/details?txhash={hash}&chainId=$CHAIN" \
  -gnoweb "https://onyx.testnets.gno.land/${VAULT#gno.land/}" \
  -listen "${WEB_LISTEN:-127.0.0.1:8090}" &
pids+=($!)
wait
