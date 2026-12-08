#!/usr/bin/env bash
# Tor end-to-end test. One local tor publishes the app, the relayer and the
# node as onion services; Tor Browser itself (driven by the test) reaches
# them only through that tor. A private account funded from the CLI is
# restored from its backup key in the browser (no wallet), sends privately
# and withdraws through the onion relayer; the test fails if any request
# goes anywhere but a .onion address. Needs network access to Tor.
# Usage: GNOROOT=/path/to/gno TOR_BROWSER_APP="/path/to/Tor Browser.app" scripts/e2e-tor.sh
#        (uses the tor inside the app; TOR_BIN overrides it)
set -euo pipefail
: "${GNOROOT:?set GNOROOT to a gnolang/gno checkout}"
: "${TOR_BROWSER_APP:?set TOR_BROWSER_APP to Tor Browser.app}"
TOR_BIN=${TOR_BIN:-"$TOR_BROWSER_APP/Contents/MacOS/Tor/tor"}
cd "$(dirname "$0")/.."
GNODEV=${GNODEV:-gnodev}
GNOKEY=${GNOKEY:-gnokey}
WORK=$(mktemp -d)
CLI="$WORK/speakeasy"
REMOTE=http://127.0.0.1:26657
SOCKS=127.0.0.1:9152
pids=()
cleanup() { for p in "${pids[@]:-}"; do [[ -n "$p" ]] && kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT

CGO_ENABLED=0 go build -o "$CLI" ./cmd/speakeasy
make web >/dev/null
if curl -sf "$REMOTE/status" >/dev/null 2>&1; then echo "something already serves $REMOTE"; exit 1; fi

RELAYER_MNEMONIC=$("$GNOKEY" generate)
USER_MNEMONIC=$("$GNOKEY" generate)
addr() { SPEAKEASY_MNEMONIC="$1" "$CLI" address; }
RECIPIENT=$(addr "$("$GNOKEY" generate)")
"$CLI" vault init -wallet "$WORK/bob.json" >/dev/null
BOB_ADDR=$("$CLI" vault address -wallet "$WORK/bob.json")

(cd realm/r/speakeasy/pool && GNOROOT="$GNOROOT" exec "$GNODEV" local -no-web -no-watch \
  -add-account "$(addr "$RELAYER_MNEMONIC")=10000000000ugnot" -add-account "$(addr "$USER_MNEMONIC")=10000000000ugnot" . ../vault) >"$WORK/gnodev.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 120); do curl -sf "$REMOTE/status" >/dev/null 2>&1 && break; sleep 1; done
for _ in $(seq 1 60); do "$CLI" status >/dev/null 2>&1 && break; sleep 1; done

SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$CLI" relay -listen 127.0.0.1:8545 -rate 300 -insert-every 2s -vault gno.land/r/speakeasy/vault >"$WORK/relay.log" 2>&1 &
pids+=($!)

# One tor, three onion services, and a SOCKS port for the browser.
T="$WORK/tor"
mkdir -p "$T/data" "$T/web" "$T/relay" "$T/rpc"
chmod 700 "$T/data" "$T/web" "$T/relay" "$T/rpc"
cat >"$T/torrc" <<EOF
DataDirectory $T/data
SocksPort $SOCKS
HiddenServiceDir $T/web
HiddenServicePort 80 127.0.0.1:8090
HiddenServiceDir $T/relay
HiddenServicePort 80 127.0.0.1:8545
HiddenServiceDir $T/rpc
HiddenServicePort 80 127.0.0.1:26657
EOF
"$TOR_BIN" -f "$T/torrc" >"$WORK/tor.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 180); do grep -q "Bootstrapped 100%" "$WORK/tor.log" && [[ -f "$T/rpc/hostname" ]] && break; sleep 1; done
grep -q "Bootstrapped 100%" "$WORK/tor.log" || { tail -20 "$WORK/tor.log"; echo "FAIL: tor did not bootstrap"; exit 1; }
WEB="http://$(cat "$T/web/hostname")"
RELAY="http://$(cat "$T/relay/hostname")"
RPC="http://$(cat "$T/rpc/hostname")"
echo "app $WEB  relayer $RELAY  node $RPC"

"$CLI" web -listen 127.0.0.1:8090 -chain-name "Local gnodev" -vault gno.land/r/speakeasy/vault \
  -vault-relayer-url http://127.0.0.1:8545 -onion-url "$WEB" -onion-rpc "$RPC" -onion-vault-relayer-url "$RELAY" >"$WORK/web.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 60); do curl -sf http://127.0.0.1:8090/config.json >/dev/null && curl -sf http://127.0.0.1:8545/v1/vault/info >/dev/null && break; sleep 0.5; done

# A private account with 3 GNOT, funded from the CLI; the browser only
# ever sees its backup key.
CAROL="$WORK/carol.json"
BACKUP=$("$CLI" vault init -wallet "$CAROL" | grep '^speakeasy-key-v1-')
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$CLI" vault deposit -amount 3 -insert -wallet "$CAROL" >/dev/null

(cd tests/web && [[ -d node_modules ]] || npm install --no-audit --no-fund >/dev/null)
SHOTS="${SHOTS:-$WORK/shots}"; mkdir -p "$SHOTS"
TOR_BROWSER="$TOR_BROWSER_APP/Contents/MacOS/firefox" APP_URL="$WEB/" SOCKS="$SOCKS" BACKUP="$BACKUP" BOB_ADDR="$BOB_ADDR" RECIPIENT="$RECIPIENT" SHOTS="$SHOTS" node tests/web/tor.mjs ||
  { tail -n 20 "$WORK/web.log" "$WORK/relay.log" "$WORK/tor.log"; exit 1; }
paid=$(curl -s "$REMOTE" -H 'Content-Type: application/json' -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"abci_query\",\"params\":{\"path\":\"bank/balances/$RECIPIENT\",\"data\":\"\"}}" |
  python3 -c 'import sys,json,base64,re; d=json.load(sys.stdin)["result"]["response"]["ResponseBase"]["Data"]; m=re.search(r"(\d+)ugnot", base64.b64decode(d or b"").decode()); print(m.group(1) if m else 0)')
[[ "$paid" == 500000 ]] || { echo "FAIL: the recipient holds $paid, not 500000"; exit 1; }
for _ in $(seq 1 30); do
  "$CLI" vault balance -wallet "$WORK/bob.json" | grep -q "balance: 400000 ugnot spendable" && break
  sleep 2
done
"$CLI" vault balance -wallet "$WORK/bob.json" | grep -q "balance: 400000 ugnot spendable" || { echo "FAIL: bob should hold 0.4 GNOT"; exit 1; }
echo "screenshots in $SHOTS"
echo "TOR E2E PASS"
