#!/usr/bin/env bash
# Full-size ceremony rehearsal on this machine: a full-size phase 1 (2^19, two local
# contributions standing in for the Perpetual Powers of Tau), the
# coordinator on all three real circuits, one browser and one CLI
# contribution, then sealing and proving with the result. It measures the
# real timings and file sizes. It is NOT a secure ceremony: one machine
# made every contribution. Usage: scripts/ceremony-rehearsal.sh [WORKDIR]
set -euo pipefail
cd "$(dirname "$0")/.."
WORK=${1:-$(mktemp -d)}
mkdir -p "$WORK"
SHIELD="$WORK/speakeasy"
pids=()
cleanup() { for p in "${pids[@]:-}"; do [[ -n "$p" ]] && kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT
t() { date +%s; }
CGO_ENABLED=0 go build -o "$SHIELD" ./cmd/speakeasy
GOOS=js GOARCH=wasm go build -o web/speakeasy.wasm ./cmd/wasm
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" web/
D="$WORK/ceremony"
s=$(t); "$SHIELD" ceremony contribute1 -dir "$D"; "$SHIELD" ceremony contribute1 -dir "$D"; e=$(t)
echo "TIMING phase1 two contributions: $((e - s))s"
s=$(t); "$SHIELD" ceremony seal1 -dir "$D" -beacon "rehearsal beacon 1"; e=$(t)
echo "TIMING phase1 seal: $((e - s))s"
s=$(t)
"$SHIELD" ceremony serve -dir "$D" -listen 127.0.0.1:8090 -slot 60m >"$WORK/serve.log" 2>&1 &
pids+=($!)
for i in $(seq 1 1800); do curl -sf http://127.0.0.1:8090/api/status >/dev/null && break; sleep 1; done
e=$(t); echo "TIMING coordinator start (initial phase 2 states): $((e - s))s"
(cd tests/web && [[ -d node_modules ]] || npm install --no-audit --no-fund >/dev/null)
s=$(t)
SINGLE=1 SHOTS="${SHOTS:-$WORK}" CEREMONY_URL=http://127.0.0.1:8090/ceremony.html node tests/web/ceremony.mjs || { tail -20 "$WORK/serve.log"; exit 1; }
e=$(t); echo "TIMING browser contribution (all circuits, incl. download/upload): $((e - s))s"
s=$(t); "$SHIELD" ceremony contribute2 -coordinator http://127.0.0.1:8090 -name rehearsal-cli; e=$(t)
echo "TIMING CLI contribution: $((e - s))s"
du -h "$D"/*/0001.ph2 "$D"/srs.bin | sed 's/^/SIZE /'
s=$(t); CGO_ENABLED=0 go run ./cmd/verify-transcript -partial -start=false -prove "$D" insert withdraw transact; e=$(t)
echo "TIMING verify + seal + prove all circuits: $((e - s))s"
echo "CEREMONY REHEARSAL PASS"
