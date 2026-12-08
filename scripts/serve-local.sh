#!/usr/bin/env bash
# Runs the app on a throwaway gnodev chain: http://127.0.0.1:8090
# Starts gnodev with the pool and the vault, a relayer (which also inserts
# deposits into the tree), and the web app. Every key is generated here and
# thrown away. Ctrl-C stops everything.
#
# Usage: scripts/serve-local.sh
# Env:   GNOROOT  a gno v1.8.1 source tree (default: the Go module cache copy)
#        FUND     space-separated g1 addresses to give 1000 GNOT each (your Adena)
#        DEV=1    add a test stand-in for Adena, signed by a funded local key
#        LISTEN   default 127.0.0.1:8090
set -euo pipefail
cd "$(dirname "$0")/.."

GNOROOT=${GNOROOT:-$(go env GOMODCACHE)/github.com/gnolang/gno@v1.8.1}
GNODEV=${GNODEV:-gnodev}
GNOKEY=${GNOKEY:-gnokey}
WORK=$(mktemp -d -t speakeasy-local)
RPC=http://127.0.0.1:26657
LISTEN=${LISTEN:-127.0.0.1:8090}

pids=()
cleanup() { for p in "${pids[@]:-}"; do [[ -n "$p" ]] && kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT INT TERM

if curl -sf -m 1 "$RPC/status" >/dev/null 2>&1; then echo "something already serves $RPC" >&2; exit 1; fi
KEYS=${SPEAKEASY_KEYS:-keys/ceremony}
[[ -f $KEYS/transact.pk ]] || { echo "$KEYS has no proving keys: run make keys, or use throwaway ones (SPEAKEASY_KEYS=keys/dev make setup vectors)" >&2; exit 1; }
CGO_ENABLED=0 go build -o "$WORK/speakeasy" ./cmd/speakeasy
[[ -f web/speakeasy.wasm && -f web/wasm_exec.js ]] || make web

RELAYER_MNEMONIC=$("$GNOKEY" generate)
USER_MNEMONIC=$("$GNOKEY" generate)
addr() { SPEAKEASY_MNEMONIC="$1" "$WORK/speakeasy" address; }
accounts=(-add-account "$(addr "$RELAYER_MNEMONIC")=10000000000ugnot" -add-account "$(addr "$USER_MNEMONIC")=10000000000ugnot")
for a in ${FUND:-}; do accounts+=(-add-account "$a=1000000000ugnot"); done

(cd realm/r/speakeasy/pool && GNOROOT="$GNOROOT" exec "$GNODEV" local -no-watch "${accounts[@]}" . ../vault) >"$WORK/gnodev.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 120); do curl -sf -m 1 "$RPC/status" >/dev/null 2>&1 && break; sleep 1; done
for _ in $(seq 1 60); do "$WORK/speakeasy" status >/dev/null 2>&1 && break; sleep 1; done

SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$WORK/speakeasy" relay -listen 127.0.0.1:8545 -insert-every 3s \
  -vault gno.land/r/speakeasy/vault >"$WORK/relay.log" 2>&1 &
pids+=($!)
dev=()
[[ "${DEV:-0}" == 1 ]] && dev=(-dev-signer)
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$WORK/speakeasy" web ${dev[@]+"${dev[@]}"} -listen "$LISTEN" \
  -chain-name "Local gnodev" -gnoweb http://127.0.0.1:8888/r/speakeasy/vault \
  -relayer-url http://127.0.0.1:8545 -vault gno.land/r/speakeasy/vault -vault-relayer-url http://127.0.0.1:8545 >"$WORK/web.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 60); do curl -sf "http://$LISTEN/config.json" >/dev/null && curl -sf http://127.0.0.1:8545/v1/vault/info >/dev/null && break; sleep 0.5; done
echo "open http://$LISTEN  (chain dev, logs in $WORK)"
wait
