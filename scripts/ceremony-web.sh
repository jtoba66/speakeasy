#!/usr/bin/env bash
# Ceremony dry run through the web page: a small phase 1, a coordinator on
# the two smaller circuits, two browser contributors, then an independent
# re-verification of the transcript. Usage: scripts/ceremony-web.sh
set -euo pipefail
cd "$(dirname "$0")/.."
WORK=$(mktemp -d)
SHIELD="$WORK/speakeasy"
pids=()
cleanup() { for p in "${pids[@]:-}"; do [[ -n "$p" ]] && kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT
CGO_ENABLED=0 go build -o "$SHIELD" ./cmd/speakeasy
GOOS=js GOARCH=wasm go build -o web/speakeasy.wasm ./cmd/wasm
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" web/
D="$WORK/ceremony"
# Phase 1 sized for withdraw and transact (2^15), two contributors.
"$SHIELD" ceremony contribute1 -dir "$D" -domain 32768 >/dev/null
"$SHIELD" ceremony contribute1 -dir "$D" -domain 32768 >/dev/null
"$SHIELD" ceremony seal1 -dir "$D" -domain 32768 -beacon "dry run beacon 1"
"$SHIELD" ceremony serve -dir "$D" -circuits withdraw,transact -listen 127.0.0.1:8090 -slot 5m >"$WORK/serve.log" 2>&1 &
pids+=($!)
for i in $(seq 1 120); do curl -sf http://127.0.0.1:8090/api/status >/dev/null && break; sleep 1; done
(cd tests/web && [[ -d node_modules ]] || npm install --no-audit --no-fund >/dev/null)
SHOTS="${SHOTS:-$WORK}" CEREMONY_URL=http://127.0.0.1:8090/ceremony.html node tests/web/ceremony.mjs || { tail -20 "$WORK/serve.log"; exit 1; }
# A CLI contributor through the same coordinator.
"$SHIELD" ceremony contribute2 -coordinator http://127.0.0.1:8090 -name carol-cli
# Anyone can download the transcript and check it independently.
curl -sf http://127.0.0.1:8090/transcript/log.json | grep -q '"carol-cli"'
go run ./cmd/verify-transcript -partial -start=false "$D" withdraw transact
echo "CEREMONY DRY RUN PASS"
