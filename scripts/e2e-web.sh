#!/usr/bin/env bash
# Browser end-to-end test: gnodev + relayer + the app, driven by Chromium.
# A relayer that quotes but refuses every submission is listed first, so
# every relayed transaction also tests failover.
# Usage: GNOROOT=/path/to/gno scripts/e2e-web.sh   (needs gnodev, gnokey, node)
# PROTOCOL_BPS=25 runs it against a vault with a 0.25% protocol fee and
# checks that the treasury was paid.
set -euo pipefail
: "${GNOROOT:?set GNOROOT to a gnolang/gno checkout}"
cd "$(dirname "$0")/.."
GNODEV=${GNODEV:-gnodev}
GNOKEY=${GNOKEY:-gnokey}
WORK=$(mktemp -d)
CLI="$WORK/speakeasy"
REMOTE=http://127.0.0.1:26657
APP_PORT=${APP_PORT:-8090}
APP=http://127.0.0.1:$APP_PORT
pids=()
cleanup() { for p in "${pids[@]:-}"; do [[ -n "$p" ]] && kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT

CGO_ENABLED=0 go build -o "$CLI" ./cmd/speakeasy
make web >/dev/null
KEYS=${SPEAKEASY_KEYS:-keys/ceremony}
[[ -f $KEYS/transact.pk ]] || { echo "$KEYS has no proving keys: run make keys, or use throwaway ones (SPEAKEASY_KEYS=keys/dev make setup vectors)" >&2; exit 1; }
if curl -sf "$REMOTE/status" >/dev/null 2>&1; then echo "something already serves $REMOTE"; exit 1; fi
if curl -s -o /dev/null "$APP/" 2>/dev/null; then echo "something already serves $APP (set APP_PORT)"; exit 1; fi

RELAYER_MNEMONIC=$("$GNOKEY" generate)
USER_MNEMONIC=$("$GNOKEY" generate)
addr() { SPEAKEASY_MNEMONIC="$1" "$CLI" address; }
RECIPIENT=$(addr "$("$GNOKEY" generate)")
RECIPIENT2=$(addr "$("$GNOKEY" generate)")
# A second private account (CLI wallet) the browser pays.
"$CLI" vault init -wallet "$WORK/bob.json" >/dev/null
BOB_ADDR=$("$CLI" vault address -wallet "$WORK/bob.json")
# The vault. With PROTOCOL_BPS, a second vault is deployed with that fee,
# exactly as `speakeasy deploy -protocol-fee` deploys one, and the app and
# relayer use it.
BPS=${PROTOCOL_BPS:-0}
VAULT=gno.land/r/speakeasy/vault

(cd realm/r/speakeasy/pool && GNOROOT="$GNOROOT" exec "$GNODEV" local -no-web -no-watch \
  -add-account "$(addr "$RELAYER_MNEMONIC")=10000000000ugnot" -add-account "$(addr "$USER_MNEMONIC")=10000000000ugnot" . ../vault) >"$WORK/gnodev.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 120); do curl -sf "$REMOTE/status" >/dev/null 2>&1 && break; sleep 1; done
for _ in $(seq 1 60); do "$CLI" status >/dev/null 2>&1 && break; sleep 1; done
if [[ "$BPS" != 0 ]]; then
  TREASURY=$(addr "$("$GNOKEY" generate)")
  VAULT=gno.land/r/speakeasytest/webfeevault
  SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$CLI" deploy -pool "$VAULT" -src realm/r/speakeasy/vault \
    -protocol-fee "$(awk "BEGIN{print $BPS/100}")" -treasury "$TREASURY" >"$WORK/deploy.log" 2>&1 || { cat "$WORK/deploy.log"; exit 1; }
fi

SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$CLI" relay -listen 127.0.0.1:8545 -rate 300 -insert-every 2s -vault "$VAULT" >"$WORK/relay.log" 2>&1 &
pids+=($!)
node tests/web/flaky-relayer.mjs 8547 http://127.0.0.1:8545 >"$WORK/flaky.log" 2>&1 &
pids+=($!)
# A node that never answers is listed first, so every chain read also tests
# that the app moves past a hanging node quickly.
node tests/web/hanging-node.mjs 8549 >"$WORK/hanging.log" 2>&1 &
pids+=($!)
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$CLI" web -dev-signer -listen 127.0.0.1:$APP_PORT -chain-name "Local gnodev" \
  -relayer-url http://127.0.0.1:8545 -vault "$VAULT" -public-rpc http://127.0.0.1:8549,$REMOTE \
  -vault-relayer-url http://127.0.0.1:8547,http://127.0.0.1:8545 >"$WORK/web.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 60); do curl -sf $APP/config.json >/dev/null && curl -sf http://127.0.0.1:8545/v1/vault/info >/dev/null && break; sleep 0.5; done

(cd tests/web && [[ -d node_modules ]] || npm install --no-audit --no-fund >/dev/null)
SHOTS="${SHOTS:-$WORK/shots}"; mkdir -p "$SHOTS"
PROTOCOL_BPS="$BPS" FLAKY_RELAYER=127.0.0.1:8547 BOB_ADDR="$BOB_ADDR" RECIPIENT="$RECIPIENT" RECIPIENT2="$RECIPIENT2" SHOTS="$SHOTS" APP_URL="$APP/" node tests/web/app.mjs ||
  { tail -n 20 "$WORK/web.log" "$WORK/relay.log"; exit 1; }
for _ in $(seq 1 30); do
  "$CLI" vault balance -pool "$VAULT" -wallet "$WORK/bob.json" >"$WORK/bob.txt" && grep -q "balance: 700000 ugnot spendable" "$WORK/bob.txt" && break
  sleep 2
done
cat "$WORK/bob.txt"
grep -q "balance: 700000 ugnot" "$WORK/bob.txt" || { echo "FAIL: bob should have received 0.7 GNOT privately"; exit 1; }
grep -q "refused POST" "$WORK/flaky.log" || { echo "FAIL: the flaky relayer was never tried"; exit 1; }
grep -q "held POST" "$WORK/hanging.log" || { echo "FAIL: the hanging node was never tried"; exit 1; }
if [[ "$BPS" != 0 ]]; then
  tb=$(curl -s "$REMOTE" -H 'Content-Type: application/json' -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"abci_query\",\"params\":{\"path\":\"bank/balances/$TREASURY\",\"data\":\"\"}}" |
    python3 -c 'import sys,json,base64,re; d=json.load(sys.stdin)["result"]["response"]["ResponseBase"]["Data"]; m=re.search(r"(\d+)ugnot", base64.b64decode(d or b"").decode()); print(m.group(1) if m else 0)')
  echo "treasury $TREASURY received $tb ugnot"
  [[ "$tb" -gt 0 ]] || { echo "FAIL: the treasury received no protocol fee"; exit 1; }
fi
A11Y_APP_URL=$APP/ node tests/web/a11y.mjs
echo "screenshots in $SHOTS"
echo "E2E WEB PASS"
