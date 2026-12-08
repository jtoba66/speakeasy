#!/usr/bin/env bash
# Smoke test of a deployed vault on a live testnet. It does NOT deploy: run
# it after the vault is deployed. It starts a local vault-only relayer,
# deposits 1 GNOT from USER_MNEMONIC's account, withdraws 0.5 GNOT to a
# fresh address through the relayer, and checks the address was paid.
# Usage:
#   VAULT=gno.land/r/<you>/speakeasy USER_MNEMONIC=... RELAYER_MNEMONIC=... scripts/testnet-smoke.sh
# Defaults target onyx; override REMOTE and CHAINID for another network.
set -euo pipefail
cd "$(dirname "$0")/.."
: "${VAULT:?}" "${USER_MNEMONIC:?}" "${RELAYER_MNEMONIC:?}"
REMOTE=${REMOTE:-https://rpc.onyx.testnets.gno.land:443}
CHAINID=${CHAINID:-onyx-1}
WORK=$(mktemp -d)
CLI="$WORK/speakeasy"
CGO_ENABLED=0 go build -o "$CLI" ./cmd/speakeasy
net=(-remote "$REMOTE" -chainid "$CHAINID" -tor off)
bal() { curl -s "$REMOTE" -H 'Content-Type: application/json' -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"abci_query\",\"params\":{\"path\":\"bank/balances/$1\",\"data\":\"\"}}" |
  python3 -c 'import sys,json,base64,re; d=json.load(sys.stdin)["result"]["response"]["ResponseBase"]["Data"]; m=re.search(r"(\d+)ugnot", base64.b64decode(d or b"").decode()); print(m.group(1) if m else 0)'; }

SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$CLI" relay "${net[@]}" -no-pool -vault "$VAULT" -listen 127.0.0.1:8545 >"$WORK/relay.log" 2>&1 &
RELAY=$!
trap 'kill $RELAY 2>/dev/null || true' EXIT
for _ in $(seq 1 60); do curl -sf http://127.0.0.1:8545/v1/vault/info >/dev/null && break; sleep 1; done
curl -sf http://127.0.0.1:8545/v1/vault/info >/dev/null || { cat "$WORK/relay.log"; exit 1; }

W="$WORK/wallet.json"
"$CLI" vault init "${net[@]}" -pool "$VAULT" -wallet "$W" >/dev/null
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$CLI" vault deposit "${net[@]}" -pool "$VAULT" -wallet "$W" -amount 1
for _ in $(seq 1 40); do
  "$CLI" vault balance "${net[@]}" -pool "$VAULT" -wallet "$W" | grep -q "balance: 1000000 ugnot spendable" && break
  sleep 6
done
RECIPIENT=$(SPEAKEASY_MNEMONIC="$("${GNOKEY:-gnokey}" generate)" "$CLI" address)
"$CLI" vault withdraw "${net[@]}" -pool "$VAULT" -wallet "$W" -to "$RECIPIENT" -amount 0.5 -relayer http://127.0.0.1:8545
# The recipient gets 0.5 GNOT minus the vault's protocol fee, rounded up.
q=$(printf '%s' "$VAULT.ProtocolFee()" | base64)
BPS=$(curl -s "$REMOTE" -H 'Content-Type: application/json' -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"abci_query\",\"params\":{\"path\":\"vm/qeval\",\"data\":\"$q\"}}" |
  python3 -c 'import sys,json,base64,re; d=json.load(sys.stdin)["result"]["response"]["ResponseBase"]["Data"]; print(re.search(r"\((\d+) int64\)", base64.b64decode(d).decode()).group(1))')
WANT=$(( 500000 - (500000 / 10000 * BPS + (500000 % 10000 * BPS + 9999) / 10000) ))
[[ "$(bal "$RECIPIENT")" == "$WANT" ]] || { echo "FAIL: $RECIPIENT was not paid $WANT ugnot"; tail -n 20 "$WORK/relay.log"; exit 1; }
echo "TESTNET SMOKE PASS: 0.5 GNOT withdrawn through the relayer, $RECIPIENT received $WANT ugnot (protocol fee $BPS bps)"
