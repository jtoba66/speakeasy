#!/usr/bin/env bash
# A crowd round on an existing ceremony transcript (e.g. after
# scripts/ceremony-rehearsal.sh): browser and CLI contributors queue at
# once, one contributor gives up their turn, one uploads a contribution that
# adds nothing (must be refused), then the transcript is re-verified and
# every key proves. One machine plays everyone, so this tests the process,
# not security. Usage: scripts/ceremony-crowd.sh WORKDIR
set -euo pipefail
cd "$(dirname "$0")/.."
WORK=${1:?usage: ceremony-crowd.sh WORKDIR}
D="$WORK/ceremony"
SHIELD="$WORK/speakeasy"
URL=http://127.0.0.1:8090
pids=()
cleanup() { for p in "${pids[@]:-}"; do [[ -n "$p" ]] && kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT
[[ -x "$SHIELD" ]] || CGO_ENABLED=0 go build -o "$SHIELD" ./cmd/speakeasy
"$SHIELD" ceremony serve -dir "$D" -listen 127.0.0.1:8090 -slot 40m >"$WORK/crowd-serve.log" 2>&1 &
pids+=($!)
for i in $(seq 1 600); do curl -sf $URL/api/status >/dev/null && break; sleep 1; done
BEFORE=$(curl -sf $URL/api/status | grep -o '"n":' | wc -l)
echo "transcript resumed with $BEFORE contributions"

json() { sed -n "s/.*\"$1\":\"\\{0,1\\}\\([^\",}]*\\).*/\\1/p"; }
wait_turn() { # token
  while :; do
    pos=$(curl -sf -H "X-Ceremony-Token: $1" "$URL/api/status" | json position)
    [[ "$pos" == "0" ]] && return 0
    [[ "$pos" == "-1" ]] && return 1
    sleep 3
  done
}
quitter() { # joins, gives up when its turn comes
  tok=$(curl -sf -X POST -H 'Content-Type: application/json' -d '{"name":"quitter"}' $URL/api/join | json token)
  wait_turn "$tok" && curl -sf -X POST -H "X-Ceremony-Token: $tok" "$URL/api/leave" >/dev/null && echo "- quitter gave up their turn"
}
cheater() { # uploads the head unchanged (no contribution); must be refused
  tok=$(curl -sf -X POST -H 'Content-Type: application/json' -d '{"name":"cheater"}' $URL/api/join | json token)
  wait_turn "$tok" || return 0
  curl -sf -H "X-Ceremony-Token: $tok" "$URL/api/head/withdraw" -o "$WORK/cheat.bin"
  code=$(curl -s -o "$WORK/cheat.txt" -w '%{http_code}' -X POST --data-binary @"$WORK/cheat.bin" -H 'Content-Type: application/octet-stream' -H "X-Ceremony-Token: $tok" "$URL/api/contribute/withdraw")
  curl -sf -X POST -H "X-Ceremony-Token: $tok" "$URL/api/leave" >/dev/null
  if [[ "$code" == "422" ]]; then echo "- cheater's empty contribution refused ($(cat "$WORK/cheat.txt"))"; else echo "FAIL: cheater got $code"; exit 1; fi
}

start=$(date +%s)
quitter & q=$!
sleep 1
(NAMES=browser-1,browser-2,browser-3 CEREMONY_URL=$URL/ceremony.html node tests/web/crowd.mjs) & b=$!
sleep 2
cheater & c=$!
sleep 1
for i in 1 2 3; do ("$SHIELD" ceremony contribute2 -coordinator $URL -name "cli-$i" | tail -4 | sed "s/^/  [cli-$i] /") & eval "cli$i=\$!"; done
fail=0
for p in $q $b $c $cli1 $cli2 $cli3; do wait "$p" || fail=1; done
[[ $fail == 0 ]] || { tail -30 "$WORK/crowd-serve.log"; echo "CROWD FAIL"; exit 1; }
AFTER=$(curl -sf $URL/api/status | grep -o '"n":' | wc -l)
echo "TIMING crowd round: $(( $(date +%s) - start ))s; contributions $BEFORE -> $AFTER"
[[ $((AFTER - BEFORE)) == 6 ]] || { echo "FAIL: expected 6 new contributions"; exit 1; }
grep -E "joined|accepted|gave up|rejected|ran out" "$WORK/crowd-serve.log" | sed 's/^/LOG /'
go run ./cmd/verify-transcript -partial -start=false -prove "$D" insert withdraw transact
echo "CEREMONY CROWD PASS"
