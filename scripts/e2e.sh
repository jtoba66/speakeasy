#!/usr/bin/env bash
# End-to-end test on a local gnodev chain:
#   deposit 2 notes from the dev account, start a relayer, withdraw one note
#   to a fresh address through the relayer, and check every balance.
# Usage: GNOROOT=/path/to/gno scripts/e2e.sh   (needs gnodev, gnokey on PATH)
set -euo pipefail
: "${GNOROOT:?set GNOROOT to a gnolang/gno checkout}"
cd "$(dirname "$0")/.."
ROOT=$(pwd)
WORK=$(mktemp -d)
SHIELD="$WORK/speakeasy"
REMOTE=http://127.0.0.1:26657
pids=()
cleanup() { for p in "${pids[@]:-}"; do [[ -n "$p" ]] && kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT

CGO_ENABLED=0 go build -o "$SHIELD" ./cmd/speakeasy
KEYS=${SPEAKEASY_KEYS:-keys/ceremony}
[[ -f $KEYS/transact.pk ]] || { echo "$KEYS has no proving keys: run make keys, or use throwaway ones (SPEAKEASY_KEYS=keys/dev make setup vectors)" >&2; exit 1; }

USER_MNEMONIC="source bonus chronic canvas draft south burst lottery vacant surface solve popular case indicate oppose farm nothing bullet exhibit title speed wink action roast"
RELAYER_MNEMONIC=$(gnokey generate)
RECIPIENT_MNEMONIC=$(gnokey generate)
LOWBAL_MNEMONIC=$(gnokey generate) # holds 1.03 GNOT: just a note plus gas and storage
addr() { SPEAKEASY_MNEMONIC="$1" "$SHIELD" address; }
USER=$(addr "$USER_MNEMONIC")
RELAYER=$(addr "$RELAYER_MNEMONIC")
RECIPIENT=$(addr "$RECIPIENT_MNEMONIC")
LOWBAL=$(addr "$LOWBAL_MNEMONIC")
RELAYER_B_MNEMONIC=$(gnokey generate) # a second relayer, for failover
RELAYER_B=$(addr "$RELAYER_B_MNEMONIC")
RECIPIENT2=$(addr "$(gnokey generate)")
echo "user=$USER relayer=$RELAYER recipient=$RECIPIENT lowbal=$LOWBAL"

balance() {
  gnokey query "bank/balances/$1" -remote "$REMOTE" 2>/dev/null | sed -n 's/^data: "\([0-9]*\)ugnot"$/\1/p' | head -1
}

if curl -sf "$REMOTE/status" >/dev/null 2>&1; then
  echo "something is already serving $REMOTE; stop it first"; exit 1
fi
pushd realm/r/speakeasy/pool >/dev/null
# foo20 is preloaded: a lazy load mid test reloads the chain, and a tx sent
# during that reload is refused as unauthorized.
GNOROOT="$GNOROOT" gnodev local -no-web -no-watch -paths gno.land/r/demo/defi/foo20 \
  -add-account "$RELAYER=10000000000ugnot" -add-account "$LOWBAL=1030000ugnot" -add-account "$RELAYER_B=10000000000ugnot" . ../vault >"$WORK/gnodev.log" 2>&1 &
pids+=($!) # gnodev itself, not a wrapper shell, so cleanup really stops it
popd >/dev/null
for i in $(seq 1 120); do
  curl -sf "$REMOTE/status" >/dev/null 2>&1 && break
  sleep 1
done
curl -sf "$REMOTE/status" >/dev/null || { tail -30 "$WORK/gnodev.log"; exit 1; }
# gnodev reports ready before the realm is loaded; wait until it answers.
for i in $(seq 1 60); do "$SHIELD" status >/dev/null 2>&1 && break; sleep 1; done

SPEAKEASY_WALLET="$WORK/wallet.json"
"$SHIELD" status
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deposit -n 2 -wallet "$SPEAKEASY_WALLET"
# An account holding little more than one note must still be able to deposit
# (simulation must not be priced at the gas ceiling).
SPEAKEASY_MNEMONIC="$LOWBAL_MNEMONIC" "$SHIELD" deposit -wallet "$WORK/lowbal.json"
"$SHIELD" notes -wallet "$SPEAKEASY_WALLET"
"$SHIELD" status
# Anyone can insert; here the user does it. Relayers also run an inserter.
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" insert
"$SHIELD" notes -sync -wallet "$SPEAKEASY_WALLET"
"$SHIELD" status

SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$SHIELD" relay -listen 127.0.0.1:8545 -ops-listen 127.0.0.1:9545 -fee-percent 0 -no-insert -vault gno.land/r/speakeasy/vault >"$WORK/relay.log" 2>&1 &
pids+=($!)
for i in $(seq 1 30); do curl -sf http://127.0.0.1:8545/v1/info >/dev/null && break; sleep 0.5; done

FEE=$(curl -sf http://127.0.0.1:8545/v1/info | sed -n 's/.*"fee":\([0-9]*\).*/\1/p')
echo "relayer quotes fee: $FEE ugnot"
RELAYER_BEFORE=$(balance "$RELAYER")
"$SHIELD" withdraw -to "$RECIPIENT" -relayer http://127.0.0.1:8545 -wallet "$SPEAKEASY_WALLET"
RECIPIENT_AFTER=$(balance "$RECIPIENT")
RELAYER_AFTER=$(balance "$RELAYER")
echo "recipient balance: ${RECIPIENT_AFTER:-0} ugnot"
NET=$(( ${RELAYER_AFTER:-0} - ${RELAYER_BEFORE:-0} ))
echo "relayer net change: $NET ugnot (fee minus gas and storage)"
[[ "${RECIPIENT_AFTER:-0}" == "$(( 1000000 - FEE ))" ]] || { echo "FAIL: recipient should hold $(( 1000000 - FEE ))"; cat "$WORK/relay.log"; exit 1; }
(( NET > 0 )) || { echo "FAIL: relayer lost money"; exit 1; }

# Spending the same note again must be refused.
if "$SHIELD" withdraw -to "$RECIPIENT" -relayer http://127.0.0.1:8545 -wallet "$SPEAKEASY_WALLET" -note 0 2>&1 | grep -q "not an unspent note"; then
  echo "double spend refused by wallet: ok"
fi
"$SHIELD" notes -wallet "$SPEAKEASY_WALLET"

# Batched withdrawal: three notes to three fresh addresses in one relayed
# transaction, at the relayer's per-note batch fee.
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deposit -n 3 -insert -wallet "$WORK/batch.json"
BATCH_TO=""
for i in 1 2 3; do BATCH_TO="$BATCH_TO${BATCH_TO:+,}$(addr "$(gnokey generate)")"; done
BFEE=$(curl -sf http://127.0.0.1:8545/v1/info | sed -n 's/.*"batch_fee":\([0-9]*\).*/\1/p')
echo "relayer quotes batch fee: $BFEE ugnot per note (single: $FEE)"
(( BFEE < FEE )) || { echo "FAIL: a batch should cost less per note"; exit 1; }
RB=$(balance "$RELAYER")
"$SHIELD" withdraw -n 3 -to "$BATCH_TO" -relayer http://127.0.0.1:8545 -wallet "$WORK/batch.json" | tee "$WORK/batch.txt"
grep -q "withdrew 3 notes" "$WORK/batch.txt" || { echo "FAIL: batch withdrawal"; exit 1; }
for a in ${BATCH_TO//,/ }; do
  [[ "$(balance "$a")" == "$(( 1000000 - BFEE ))" ]] || { echo "FAIL: $a should hold $(( 1000000 - BFEE ))"; cat "$WORK/relay.log"; exit 1; }
done
RA=$(balance "$RELAYER"); echo "relayer net on the batch: $(( RA - RB )) ugnot"
(( RA > RB )) || { echo "FAIL: relayer lost money on the batch"; exit 1; }
BGAS=$(sed -n 's/.*gas \([0-9]*\)).*/\1/p' "$WORK/batch.txt")
echo "batched withdrawal: ok (3 notes in one transaction, $BGAS gas, $(( BGAS / 3 )) per note)"

# One backup for everything: pool notes are derived from the shielded
# account key. Deposit two, then recover them into a fresh wallet that has
# only the backup key, and withdraw one from there.
REC_W="$WORK/rec.json"; REC_W2="$WORK/rec2.json"
RKEY=$("$SHIELD" vault init -wallet "$REC_W" | tail -1)
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deposit -n 2 -insert -wallet "$REC_W"
"$SHIELD" vault import -backup "$RKEY" -wallet "$REC_W2" >/dev/null
"$SHIELD" notes -recover -wallet "$REC_W2" | tee "$WORK/rec.txt"
grep -q "recovered 2 note(s)" "$WORK/rec.txt" && grep -q "2 unspent note(s)" "$WORK/rec.txt" || { echo "FAIL: notes not recovered from the backup key"; exit 1; }
REC_TO=$(addr "$(gnokey generate)")
"$SHIELD" withdraw -to "$REC_TO" -relayer http://127.0.0.1:8545 -wallet "$REC_W2"
[[ "$(balance "$REC_TO")" == "$(( 1000000 - FEE ))" ]] || { echo "FAIL: withdrawal of a recovered note"; exit 1; }
"$SHIELD" notes -sync -wallet "$REC_W" | grep -q "1 unspent note(s)" || { echo "FAIL: original wallet should see the recovered note spent"; exit 1; }
echo "backup-key recovery: ok (2 pool notes recovered from the key alone, one withdrawn)"

# Several relayers, automatic failover: the first relayer quotes but answers
# 503 to every submission; the client re-proves for the second (a different
# address) and withdraws through it.
SPEAKEASY_MNEMONIC="$RELAYER_B_MNEMONIC" "$SHIELD" relay -listen 127.0.0.1:8548 -fee-percent 0 -no-insert >"$WORK/relayb.log" 2>&1 &
pids+=($!)
node tests/web/flaky-relayer.mjs 8549 http://127.0.0.1:8545 >"$WORK/flaky.log" 2>&1 &
pids+=($!)
for i in $(seq 1 30); do curl -sf http://127.0.0.1:8548/v1/info >/dev/null && curl -sf http://127.0.0.1:8549/v1/info >/dev/null && break; sleep 0.5; done
FO_TO=$(addr "$(gnokey generate)")
BB=$(balance "$RELAYER_B")
"$SHIELD" withdraw -to "$FO_TO" -relayer http://127.0.0.1:8549,http://127.0.0.1:8548 -wallet "$REC_W" 2>&1 | tee "$WORK/failover.txt"
grep -q "127.0.0.1:8549 failed" "$WORK/failover.txt" || { echo "FAIL: first relayer should have failed"; exit 1; }
grep -q "refused POST" "$WORK/flaky.log" || { echo "FAIL: flaky relayer never got the submission"; exit 1; }
FOFEE=$(curl -sf http://127.0.0.1:8548/v1/info | sed -n 's/.*"fee":\([0-9]*\).*/\1/p')
[[ "$(balance "$FO_TO")" == "$(( 1000000 - FOFEE ))" ]] || { echo "FAIL: failover withdrawal not paid"; exit 1; }
BA=$(balance "$RELAYER_B"); (( BA > BB )) || { echo "FAIL: second relayer should have earned the fee"; exit 1; }
# Operating a relayer: health, readiness, metrics, low balance, shutdown.
curl -sf http://127.0.0.1:8545/healthz | grep -q '"status":"ok"' || { echo "FAIL: healthz"; exit 1; }
curl -sf http://127.0.0.1:8545/readyz | grep -q '"ready":true' || { curl -s http://127.0.0.1:8545/readyz; echo "FAIL: readyz"; exit 1; }
curl -sf http://127.0.0.1:9545/status | grep -q '"vk_transact":"ok"' || { echo "FAIL: status should check the vault key"; exit 1; }
curl -sf http://127.0.0.1:9545/metrics >"$WORK/metrics.txt"
grep -q '^speakeasy_relay_submissions_total{kind="withdraw"} [1-9]' "$WORK/metrics.txt" && grep -q '^speakeasy_relay_submissions_total{kind="batch"} 1' "$WORK/metrics.txt" \
  && grep -q '^speakeasy_relay_ready 1' "$WORK/metrics.txt" || { cat "$WORK/metrics.txt"; echo "FAIL: metrics"; exit 1; }
if curl -sf http://127.0.0.1:8545/metrics >/dev/null; then echo "FAIL: metrics must not be on the public listener"; exit 1; fi
# Relayer B with a minimum above its balance: not ready, and an alert.
LB_W="$WORK/lb.json"
SPEAKEASY_MNEMONIC="$LOWBAL_MNEMONIC" "$SHIELD" relay -listen 127.0.0.1:8550 -fee-percent 0 -no-insert -min-balance 50000000000 -wallet "$LB_W" >"$WORK/relaylb.log" 2>&1 &
LBPID=$!; pids+=($LBPID)
for i in $(seq 1 30); do curl -s http://127.0.0.1:8550/healthz >/dev/null 2>&1 && break; sleep 0.5; done
CODE=$(curl -s -o "$WORK/readylb.json" -w '%{http_code}' http://127.0.0.1:8550/readyz)
[[ "$CODE" == 503 ]] && grep -q '"failing":\["balance"\]' "$WORK/readylb.json" || { cat "$WORK/readylb.json"; echo "FAIL: low-balance relayer should not be ready ($CODE)"; exit 1; }
grep -q "ALERT: .*below the minimum" "$WORK/relaylb.log" || { cat "$WORK/relaylb.log"; echo "FAIL: low-balance alert"; exit 1; }
if grep -q '[0-9]' <(sed -n 's/.*"balance_ugnot":\([0-9]*\).*/\1/p' "$WORK/readylb.json"); then echo "FAIL: public readyz shows the balance"; exit 1; fi
kill -TERM "$LBPID"
for i in $(seq 1 20); do kill -0 "$LBPID" 2>/dev/null || break; sleep 0.5; done
grep -q "relay: stopped cleanly" "$WORK/relaylb.log" || { cat "$WORK/relaylb.log"; echo "FAIL: relayer did not shut down cleanly on SIGTERM"; exit 1; }
echo "relayer operations: ok (healthz, readyz, private metrics, low-balance alert, graceful SIGTERM)"
echo "relayer failover: ok (first relayer refused, second re-proved and paid, relayer B net $(( BA - BB )) ugnot)"

# A second pool with 10 GNOT notes; 12 GNOT splits into 1x10 + 2x1.
POOL10=gno.land/r/speakeasytest/pool10
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deploy -pool "$POOL10" -denom 10
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deposit -amount 12 -pools "gno.land/r/speakeasy/pool,$POOL10" -insert -wallet "$WORK/split.json"
"$SHIELD" status -pool "$POOL10" | grep -q "note size: 10000000 ugnot" || { echo "FAIL: pool10 note size"; exit 1; }
B10=$("$SHIELD" status -pool "$POOL10" | sed -n 's/^balance: *\([0-9]*\) ugnot$/\1/p')
[[ "$B10" == "10000000" ]] || { echo "FAIL: pool10 should hold 10 GNOT, has $B10"; exit 1; }
echo "split deposit: ok"

# A pool with a 0.01 GNOT deposit fee: the inserter (here the relayer key)
# is paid 0.01 per inserted deposit and the pool keeps exactly the notes.
POOLF=gno.land/r/speakeasytest/poolreward
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deploy -pool "$POOLF" -deposit-fee 0.01
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deposit -pool "$POOLF" -n 2 -wallet "$WORK/fee.json"
BF=$("$SHIELD" status -pool "$POOLF" | sed -n 's/^balance: *\([0-9]*\) ugnot$/\1/p')
[[ "$BF" == "2020000" ]] || { echo "FAIL: fee pool should hold 2.02 GNOT before insert, has $BF"; exit 1; }
SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$SHIELD" insert -pool "$POOLF" -wallet "$WORK/relayer-fee.json" | tee "$WORK/insfee.txt"
BF=$("$SHIELD" status -pool "$POOLF" | sed -n 's/^balance: *\([0-9]*\) ugnot$/\1/p')
[[ "$BF" == "2000000" ]] || { echo "FAIL: fee pool should hold 2 GNOT after paying the inserter, has $BF"; exit 1; }
echo "inserter reward: ok (paid 20000 ugnot for 2 deposits)"

# Privacy Pools: a pool with an association-set provider (here the relayer
# key). The provider vouches for deposit 0 but not deposit 1: note 0 can
# be withdrawn, note 1 cannot until the provider includes it.
POOLA=gno.land/r/speakeasytest/poolprov
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deploy -pool "$POOLA" -asp "$RELAYER"
# Deposits open only after the provider's first set.
if SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deposit -pool "$POOLA" -wallet "$WORK/asp-early.json" >/dev/null 2>&1; then
  echo "FAIL: deposit accepted before the provider's first set"; exit 1
fi
"$SHIELD" asp build -pool "$POOLA" -out "$WORK/set0.json"
SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$SHIELD" asp publish -pool "$POOLA" -set "$WORK/set0.json" -uri https://asp.invalid/set.json
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deposit -pool "$POOLA" -n 2 -insert -wallet "$WORK/asp.json"
"$SHIELD" asp build -pool "$POOLA" -exclude 1 -out "$WORK/set.json"
SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$SHIELD" asp publish -pool "$POOLA" -set "$WORK/set.json" -uri https://asp.invalid/set.json
ASP_TO=$(addr "$(gnokey generate)")
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" withdraw -pool "$POOLA" -to "$ASP_TO" -note 0 -asp-set "$WORK/set.json" -wallet "$WORK/asp.json" 2>&1 | tee "$WORK/asp0.txt"
[[ "$(balance "$ASP_TO")" == "1000000" ]] || { echo "FAIL: approved note not withdrawn"; exit 1; }
if SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" withdraw -pool "$POOLA" -to "$ASP_TO" -note 1 -asp-set "$WORK/set.json" -wallet "$WORK/asp.json" >"$WORK/asp1.txt" 2>&1; then
  echo "FAIL: excluded note was withdrawn"; exit 1
fi
grep -q "not in the provider's association set" "$WORK/asp1.txt" || { cat "$WORK/asp1.txt"; echo "FAIL: wrong refusal"; exit 1; }
echo "association set: ok (approved note withdrawn, excluded note refused)"

# Vault: variable amounts and private transfers between shielded addresses.
VAULT=gno.land/r/speakeasy/vault
ALICE_W="$WORK/alice.json"; BOB_W="$WORK/bob.json"
"$SHIELD" vault init -wallet "$ALICE_W" >/dev/null
"$SHIELD" vault init -wallet "$BOB_W" >/dev/null
BOB_ADDR=$("$SHIELD" vault address -wallet "$BOB_W")
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault deposit -amount 5 -insert -wallet "$ALICE_W"
"$SHIELD" vault balance -wallet "$ALICE_W" | tee "$WORK/alice1.txt"
grep -q "balance: 5000000 ugnot spendable" "$WORK/alice1.txt" || { echo "FAIL: alice should hold 5 GNOT"; exit 1; }
VFEE=$(curl -sf http://127.0.0.1:8545/v1/vault/info | sed -n 's/.*"fee":\([0-9]*\).*/\1/p')
echo "vault relayer fee: $VFEE ugnot"
RB=$(balance "$RELAYER")
# The send goes through Tor: a logging SOCKS proxy stands in for it, found
# the way a running Tor is (SPEAKEASY_TOR_SOCKS replaces 9050/9150 here).
CGO_ENABLED=0 go build -o "$WORK/socks5" ./tests/socks5
"$WORK/socks5" -log "$WORK/socks.log" >"$WORK/socks.addr" &
pids+=($!)
for i in $(seq 1 50); do [[ -s "$WORK/socks.addr" ]] && break; sleep 0.1; done
SPEAKEASY_TOR_SOCKS=$(cat "$WORK/socks.addr") "$SHIELD" vault send -tor on -to "$BOB_ADDR" -amount 2 -relayer http://127.0.0.1:8545 -wallet "$ALICE_W" 2>&1 | tee "$WORK/torsend.txt"
grep -q "using the Tor already running" "$WORK/torsend.txt" || { echo "FAIL: send did not pick up Tor"; exit 1; }
sleep 0.3
grep -q "127.0.0.1:8545" "$WORK/socks.log" && grep -q "127.0.0.1:26657" "$WORK/socks.log" || { echo "FAIL: relayer and node traffic must go through Tor"; cat "$WORK/socks.log"; exit 1; }
echo "send through Tor: ok (node and relayer reached only via the SOCKS proxy)"
RA=$(balance "$RELAYER"); echo "vault relayer net on send: $(( RA - RB )) ugnot"
(( RA > RB )) || { echo "FAIL: vault relayer lost money"; exit 1; }
# Relayers normally insert; this one runs with -no-insert, so the user does.
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault insert
"$SHIELD" vault withdraw -to "$RECIPIENT2" -amount 1.5 -relayer http://127.0.0.1:8545 -wait 120s -wallet "$BOB_W"
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault insert
"$SHIELD" vault balance -wallet "$BOB_W" | tee "$WORK/bob.txt"
grep -q "balance: $(( 500000 - VFEE )) ugnot spendable" "$WORK/bob.txt" || { echo "FAIL: bob should keep $(( 500000 - VFEE ))"; exit 1; }
R2=$(balance "$RECIPIENT2")
[[ "${R2:-0}" == "1500000" ]] || { echo "FAIL: recipient2 should hold 1500000, has ${R2:-0}"; cat "$WORK/relay.log"; exit 1; }
"$SHIELD" vault balance -wallet "$ALICE_W" | tee "$WORK/alice2.txt"
ALICE_LEFT=$(( 3000000 - VFEE ))
grep -q "balance: $ALICE_LEFT ugnot spendable" "$WORK/alice2.txt" || { echo "FAIL: alice should hold $ALICE_LEFT"; exit 1; }
"$SHIELD" vault status | tee "$WORK/vault.txt"
VACC=$(sed -n 's/^accounted: *\([0-9]*\) ugnot$/\1/p' "$WORK/vault.txt")
VBAL=$(sed -n 's/^balance: *\([0-9]*\) ugnot$/\1/p' "$WORK/vault.txt")
EXPECT=$(( 5000000 - 2 * VFEE - 1500000 ))
[[ "$VACC" == "$EXPECT" && "$VBAL" == "$EXPECT" ]] || { echo "FAIL: vault should hold $EXPECT (accounted $VACC, bank $VBAL)"; exit 1; }
echo "vault private transfer + withdrawal: ok"

# Vault with an association-set provider (label mode): value stays tied to
# its deposit, and withdrawals prove the deposit is in the provider's set.
VA=gno.land/r/speakeasytest/vaultprov   # not a realm folder (vaultasp is), so gnodev has not loaded it
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deploy -pool "$VA" -src realm/r/speakeasy/vault -asp "$RELAYER"
"$SHIELD" asp build -pool "$VA" -vault -out "$WORK/vset0.json"
SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$SHIELD" asp publish -pool "$VA" -set "$WORK/vset0.json" -uri https://asp.invalid/vset.json
CAROL_W="$WORK/carol.json"
"$SHIELD" vault init -pool "$VA" -wallet "$CAROL_W" >/dev/null
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault deposit -pool "$VA" -amount 2 -wallet "$CAROL_W"
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault deposit -pool "$VA" -amount 1 -insert -wallet "$CAROL_W"
"$SHIELD" asp build -pool "$VA" -vault -exclude 1 -out "$WORK/vset.json"   # vouch for deposit 0 only
SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$SHIELD" asp publish -pool "$VA" -set "$WORK/vset.json" -uri https://asp.invalid/vset.json
VA_TO=$(addr "$(gnokey generate)")
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault withdraw -pool "$VA" -to "$VA_TO" -amount 1.5 -asp-set "$WORK/vset.json" -wallet "$CAROL_W" 2>/dev/null
[[ "$(balance "$VA_TO")" == "1500000" ]] || { echo "FAIL: approved vault withdrawal"; exit 1; }
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault insert -pool "$VA"
if SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault withdraw -pool "$VA" -to "$VA_TO" -amount 0.9 -asp-set "$WORK/vset.json" -wallet "$CAROL_W" >"$WORK/va1.txt" 2>&1; then
  echo "FAIL: excluded deposit withdrawn from the vault"; exit 1
fi
grep -q "not in the association-set provider's current set" "$WORK/va1.txt" || { cat "$WORK/va1.txt"; echo "FAIL: wrong refusal"; exit 1; }
echo "vault association set: ok (approved deposit withdrawn, excluded deposit refused)"
# Relayed sends pay a fee, which is value leaving the vault: they too must
# prove the deposit is approved.
SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$SHIELD" relay -listen 127.0.0.1:8546 -fee-percent 0 -no-insert -vault "$VA" >"$WORK/relay2.log" 2>&1 &
pids+=($!)
for i in $(seq 1 30); do curl -sf http://127.0.0.1:8546/v1/vault/info >/dev/null && break; sleep 0.5; done
DAVE_W="$WORK/dave.json"
"$SHIELD" vault init -pool "$VA" -wallet "$DAVE_W" >/dev/null
DAVE=$("$SHIELD" vault address -pool "$VA" -wallet "$DAVE_W")
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault send -pool "$VA" -to "$DAVE" -amount 0.2 -relayer http://127.0.0.1:8546 -asp-set "$WORK/vset.json" -wallet "$CAROL_W" 2>/dev/null
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault insert -pool "$VA"
"$SHIELD" vault balance -pool "$VA" -wallet "$DAVE_W" | grep -q "balance: 200000 ugnot spendable" || { echo "FAIL: relayed label-mode send"; exit 1; }
# 0.8 + the relayer fee fits in the excluded 1 GNOT deposit alone.
if "$SHIELD" vault send -pool "$VA" -to "$DAVE" -amount 0.8 -relayer http://127.0.0.1:8546 -asp-set "$WORK/vset.json" -wallet "$CAROL_W" >"$WORK/va2.txt" 2>&1; then
  echo "FAIL: excluded deposit sent through a relayer"; exit 1
fi
grep -q "not in the association-set provider's current set" "$WORK/va2.txt" || { cat "$WORK/va2.txt"; echo "FAIL: wrong refusal"; exit 1; }
echo "relayed send in label mode: ok (approved sent, excluded refused)"
# Ragequit: the excluded 1 GNOT deposit goes back publicly to the address
# that made it, without the provider's approval. Only that address can.
XLABEL=$(gnokey query vm/qeval -remote "$REMOTE" -data "$VA.Deposits(1, 1)" 2>/dev/null | sed -n 's/^data: ("\([0-9a-f]*\):.*$/\1/p')
[[ -n "$XLABEL" ]] || { echo "FAIL: could not read the excluded deposit's label"; exit 1; }
if SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$SHIELD" vault ragequit -pool "$VA" -label "$XLABEL" -wallet "$CAROL_W" >"$WORK/rq0.txt" 2>&1; then
  echo "FAIL: an address that did not make the deposit ragequit it"; exit 1
fi
grep -q "no spendable notes from deposits made by $RELAYER" "$WORK/rq0.txt" || { cat "$WORK/rq0.txt"; echo "FAIL: wrong ragequit refusal"; exit 1; }
VH0=$("$SHIELD" vault status -pool "$VA" | sed -n 's/^accounted: *\([0-9]*\) ugnot$/\1/p')
CB0=$("$SHIELD" vault balance -pool "$VA" -wallet "$CAROL_W" | sed -n 's/^balance: \([0-9]*\) ugnot spendable.*/\1/p')
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault ragequit -pool "$VA" -label "$XLABEL" -wallet "$CAROL_W" | tee "$WORK/rq.txt"
grep -q "back to $USER" "$WORK/rq.txt" || { echo "FAIL: ragequit should pay the depositor"; exit 1; }
VH1=$("$SHIELD" vault status -pool "$VA" | sed -n 's/^accounted: *\([0-9]*\) ugnot$/\1/p')
CB1=$("$SHIELD" vault balance -pool "$VA" -wallet "$CAROL_W" | sed -n 's/^balance: \([0-9]*\) ugnot spendable.*/\1/p')
(( VH0 - VH1 == 1000000 && CB0 - CB1 == 1000000 )) || { echo "FAIL: ragequit should take exactly the excluded 1 GNOT out (vault $VH0 -> $VH1, carol $CB0 -> $CB1)"; exit 1; }
if SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault ragequit -pool "$VA" -label "$XLABEL" -wallet "$CAROL_W" >/dev/null 2>&1; then
  echo "FAIL: a second ragequit of the same deposit"; exit 1
fi
echo "ragequit: ok (excluded deposit returned to its depositor only)"
# A viewing key sees the same balance and history, and cannot spend.
VK=$("$SHIELD" vault viewkey -pool "$VA" -wallet "$CAROL_W" 2>/dev/null)
"$SHIELD" vault audit -pool "$VA" -view "$VK" -csv "$WORK/audit.csv" | tee "$WORK/audit.txt"
CB=$("$SHIELD" vault balance -pool "$VA" -wallet "$CAROL_W" | sed -n 's/^balance: \([0-9]*\) ugnot spendable.*/\1/p')
grep -q "balance:  $CB ugnot spendable" "$WORK/audit.txt" || { echo "FAIL: audit balance differs from the wallet's ($CB)"; exit 1; }
grep -q "Deposit .*deposit by $USER" "$WORK/audit.txt" || { echo "FAIL: audit should show the deposit and who made it"; exit 1; }
grep -q "Sent " "$WORK/audit.txt" || { echo "FAIL: audit should show the send to dave"; exit 1; }
head -1 "$WORK/audit.csv" | grep -q "^seq,type,received_gnot" && grep -q "^[0-9]*,Sent," "$WORK/audit.csv" || { cat "$WORK/audit.csv"; echo "FAIL: audit CSV"; exit 1; }
# The report adds up: received - spent = spendable + incoming.
read -r TIN TOUT < <(sed -n 's/^received: \([0-9]*\) ugnot, spent \([0-9]*\) ugnot$/\1 \2/p' "$WORK/audit.txt")
INC=$(sed -n 's/^balance: .* \([0-9]*\) ugnot incoming$/\1/p' "$WORK/audit.txt")
(( TIN - TOUT == CB + INC )) || { echo "FAIL: audit totals do not add up"; exit 1; }
echo "viewing key audit: ok"

# Fees: a pool and a vault deployed with a 0.75% protocol fee to a treasury,
# and a relayer taking gas plus its 0.25% share. Every unit is accounted for.
TREAS=$(addr "$(gnokey generate)")
FEEPOOL=gno.land/r/speakeasytest/feepool; FEEVAULT=gno.land/r/speakeasytest/feevault
if SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deploy -pool gno.land/r/speakeasytest/greedy -protocol-fee 1.5 -treasury "$TREAS" >"$WORK/greedy.txt" 2>&1; then
  echo "FAIL: deployed a protocol fee above the 1% cap"; exit 1
fi
grep -q "above the 1% cap" "$WORK/greedy.txt" || { cat "$WORK/greedy.txt"; echo "FAIL: wrong refusal for a fee above the cap"; exit 1; }
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deploy -pool "$FEEPOOL" -protocol-fee 0.75 -treasury "$TREAS"
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deploy -pool "$FEEVAULT" -src realm/r/speakeasy/vault -protocol-fee 0.75 -treasury "$TREAS"
SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$SHIELD" relay -pool "$FEEPOOL" -vault "$FEEVAULT" -listen 127.0.0.1:8552 -no-insert >"$WORK/relayfee.log" 2>&1 &
pids+=($!)
for i in $(seq 1 60); do curl -sf http://127.0.0.1:8552/v1/vault/info >/dev/null && break; sleep 0.5; done
curl -sf http://127.0.0.1:8552/v1/info | grep -q '"protocol_fee_bps":75' || { echo "FAIL: relayer should report the protocol fee"; exit 1; }
curl -sf http://127.0.0.1:8552/v1/vault/info | grep -q '"fee_bps":25' || { echo "FAIL: vault relayer should report its 0.25% share"; exit 1; }
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deposit -pool "$FEEPOOL" -insert -wallet "$WORK/fee.json"
PF=$(curl -sf http://127.0.0.1:8552/v1/info | sed -n 's/.*"fee":\([0-9]*\).*/\1/p')
FEE_TO=$(addr "$(gnokey generate)")
"$SHIELD" withdraw -pool "$FEEPOOL" -to "$FEE_TO" -relayer http://127.0.0.1:8552 -wallet "$WORK/fee.json" | tee "$WORK/feew.txt"
grep -q "protocol fee 7500" "$WORK/feew.txt" || { echo "FAIL: withdraw should report the protocol fee"; exit 1; }
[[ "$(balance "$FEE_TO")" == "$(( 1000000 - PF - 7500 ))" ]] || { echo "FAIL: pool recipient should get the note minus relayer fee ($PF) and 0.75%"; exit 1; }
[[ "$(balance "$TREAS")" == "7500" ]] || { echo "FAIL: treasury should hold 0.75% of the note"; exit 1; }
FV_W="$WORK/fv.json"
"$SHIELD" vault init -pool "$FEEVAULT" -wallet "$FV_W" >/dev/null
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault deposit -pool "$FEEVAULT" -amount 10 -insert -wallet "$FV_W"
VF=$(curl -sf http://127.0.0.1:8552/v1/vault/info | sed -n 's/.*"fee":\([0-9]*\).*/\1/p')
FEE_TO2=$(addr "$(gnokey generate)")
"$SHIELD" vault withdraw -pool "$FEEVAULT" -to "$FEE_TO2" -amount 4 -relayer http://127.0.0.1:8552 -wallet "$FV_W" | tee "$WORK/feevw.txt"
grep -q "the recipient receives 3970000 ugnot" "$WORK/feevw.txt" || { echo "FAIL: vault withdraw should show the protocol fee"; exit 1; }
[[ "$(balance "$FEE_TO2")" == "3970000" ]] || { echo "FAIL: vault recipient should get 4 GNOT minus 0.75%"; exit 1; }
# The vault also takes 0.75% of the relayer fee, so the relayer's 0.25%
# share (10000) is paid grossed up, and the treasury gets 0.75% of the fee.
# Both round as the realm does: the protocol fee up, so the gross-up is the
# smallest fee that still leaves the relayer its 10000.
SHARE=$(( (10000 * 10000 + (10000 - 75) - 1) / (10000 - 75) ))
RF=$(( VF + SHARE ))
RPF=$(( RF / 10000 * 75 + (RF % 10000 * 75 + 9999) / 10000 ))
[[ "$(balance "$TREAS")" == "$(( 37500 + RPF ))" ]] || { echo "FAIL: treasury should hold 7500 + 30000 + $RPF (0.75% of the relayer fee $RF), has $(balance "$TREAS")"; exit 1; }
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault insert -pool "$FEEVAULT" >/dev/null 2>&1 || true
"$SHIELD" vault balance -pool "$FEEVAULT" -wallet "$FV_W" | grep -q "balance: $(( 10000000 - 4000000 - RF )) ugnot spendable" \
  || { "$SHIELD" vault balance -pool "$FEEVAULT" -wallet "$FV_W"; echo "FAIL: relayer should take gas ($VF) plus 0.25% of 4 GNOT, grossed up ($SHARE)"; exit 1; }
echo "fees: ok (0.75% to the treasury on pool and vault withdrawals and vault relayer fees, relayer gas + 0.25%, 1% cap enforced at deploy)"

# GRC20 token notes: a pool and a vault holding the foo20 demo token. The
# user approves and deposits in one transaction; the relayer is paid in FOO.
TOKEN=gno.land/r/demo/defi/foo20.FOO
tbal() { gnokey query vm/qeval -remote "$REMOTE" -data "gno.land/r/demo/defi/foo20.BalanceOf(\"$1\")" 2>/dev/null | sed -n 's/^data: (\([0-9]*\) int64)$/\1/p'; }
POOLT=gno.land/r/speakeasytest/pooltok; VAULTT=gno.land/r/speakeasytest/vaulttok
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" call -path gno.land/r/demo/defi/foo20 -func Faucet
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deploy -pool "$POOLT" -token "$TOKEN" -denom 100
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deploy -pool "$VAULTT" -src realm/r/speakeasy/vault -token "$TOKEN"
"$SHIELD" status -pool "$POOLT" | grep -q "note size: 100 FOO" || { echo "FAIL: token pool note size"; exit 1; }
T0=$(tbal "$USER")
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" deposit -pool "$POOLT" -n 2 -insert -wallet "$WORK/tok.json"
[[ "$(tbal "$USER")" == "$(( T0 - 2000000 ))" ]] || { echo "FAIL: two 100 FOO deposits should take 2000000 base units"; exit 1; }
if SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" relay -pool "$POOLT" -listen 127.0.0.1:8553 -no-insert >"$WORK/relaynofee.log" 2>&1; then echo "FAIL: token relayer started without a fee"; exit 1; fi
grep -q "set -fee in its base unit" "$WORK/relaynofee.log" || { cat "$WORK/relaynofee.log"; echo "FAIL: token relayer should ask for a fee"; exit 1; }
SPEAKEASY_MNEMONIC="$RELAYER_B_MNEMONIC" "$SHIELD" relay -pool "$POOLT" -vault "$VAULTT" -listen 127.0.0.1:8551 -fee-percent 0 -no-insert -fee 20000 -vault-fee 1000 >"$WORK/relayt.log" 2>&1 &
pids+=($!)
for i in $(seq 1 60); do curl -sf http://127.0.0.1:8551/v1/info >/dev/null && break; sleep 0.5; done
curl -sf http://127.0.0.1:8551/v1/info | grep -q '"asset":"'"$TOKEN"'"' || { echo "FAIL: relayer should report the token"; exit 1; }
RT0=$(tbal "$RELAYER_B"); RT0=${RT0:-0}
TOK_TO=$(addr "$(gnokey generate)")
"$SHIELD" withdraw -pool "$POOLT" -to "$TOK_TO" -relayer http://127.0.0.1:8551 -wallet "$WORK/tok.json" | tee "$WORK/tokw.txt"
grep -q "withdrew 98 FOO" "$WORK/tokw.txt" && [[ "$(tbal "$TOK_TO")" == "980000" ]] || { echo "FAIL: token pool withdrawal"; exit 1; }
[[ "$(tbal "$RELAYER_B")" == "$(( RT0 + 20000 ))" ]] || { echo "FAIL: relayer should be paid 2 FOO"; exit 1; }
"$SHIELD" status -pool "$POOLT" | grep -q "balance:   100 FOO" || { echo "FAIL: token pool should hold one note"; exit 1; }
echo "token pool: ok (approve+deposit in one tx, relayed withdrawal paid in FOO)"
TA_W="$WORK/ta.json"; TB_W="$WORK/tb.json"
"$SHIELD" vault init -pool "$VAULTT" -wallet "$TA_W" >/dev/null
"$SHIELD" vault init -pool "$VAULTT" -wallet "$TB_W" >/dev/null
TB=$("$SHIELD" vault address -pool "$VAULTT" -wallet "$TB_W")
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault deposit -pool "$VAULTT" -amount 50 -insert -wallet "$TA_W"
"$SHIELD" vault send -pool "$VAULTT" -to "$TB" -amount 10 -relayer http://127.0.0.1:8551 -wallet "$TA_W"
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault insert -pool "$VAULTT"
"$SHIELD" vault balance -pool "$VAULTT" -wallet "$TA_W" | grep -q "balance: 39.9 FOO spendable" || { echo "FAIL: token vault sender balance"; exit 1; }
"$SHIELD" vault balance -pool "$VAULTT" -wallet "$TB_W" | grep -q "balance: 10 FOO spendable" || { echo "FAIL: token vault recipient balance"; exit 1; }
TOK_TO2=$(addr "$(gnokey generate)")
"$SHIELD" vault withdraw -pool "$VAULTT" -to "$TOK_TO2" -amount 5 -max-fee 5000 -relayer http://127.0.0.1:8551 -wallet "$TB_W"
[[ "$(tbal "$TOK_TO2")" == "50000" ]] || { echo "FAIL: token vault withdrawal"; exit 1; }
"$SHIELD" vault status -pool "$VAULTT" | grep -q "balance:   44.8 FOO" || { echo "FAIL: token vault should hold 44.8 FOO"; exit 1; }
"$SHIELD" vault audit -pool "$VAULTT" -wallet "$TA_W" -csv "$WORK/ta.csv" >/dev/null
grep -q "^2,Sent,39.9000,50.0000,-10.1000," "$WORK/ta.csv" || { cat "$WORK/ta.csv"; echo "FAIL: token audit CSV"; exit 1; }
echo "token vault: ok (deposit, private send, relayed withdrawal and audit, all in FOO)"
# One account in both vaults, and a token withdrawal that brings GNOT for
# gas along (from the GNOT vault, to the same fresh address).
TC_W="$WORK/tc.json"
"$SHIELD" vault init -wallet "$TC_W" >/dev/null
"$SHIELD" vault init -pool "$VAULTT" -wallet "$TC_W" >"$WORK/tcinit.txt" 2>&1
grep -q "using your existing shielded account" "$WORK/tcinit.txt" || { cat "$WORK/tcinit.txt"; echo "FAIL: token vault should reuse the account"; exit 1; }
[[ "$("$SHIELD" vault address -wallet "$TC_W")" == "$("$SHIELD" vault address -pool "$VAULTT" -wallet "$TC_W")" ]] || { echo "FAIL: one address for both vaults"; exit 1; }
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault deposit -amount 2 -insert -wallet "$TC_W" >/dev/null
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault deposit -pool "$VAULTT" -amount 20 -insert -wallet "$TC_W" >/dev/null
GAS_TO=$(addr "$(gnokey generate)")
"$SHIELD" vault withdraw -pool "$VAULTT" -to "$GAS_TO" -amount 5 -gas 0.5 -max-fee 5000 -relayer http://127.0.0.1:8551,http://127.0.0.1:8545 -wallet "$TC_W" | tee "$WORK/gasw.txt"
[[ "$(tbal "$GAS_TO")" == "50000" ]] || { echo "FAIL: 5 FOO should arrive"; exit 1; }
[[ "$(balance "$GAS_TO")" == "500000" ]] || { echo "FAIL: 0.5 GNOT for gas should arrive"; exit 1; }
echo "token + gas withdrawal: ok (one account in both vaults; 5 FOO and 0.5 GNOT to the same fresh address)"

# Private swap: GNOT from the shielded vault, swapped on the test AMM, the
# output re-shielded in the FOO vault, all in one transaction through the
# adapter realm (gno.land/r/speakeasytest/swap, loaded by gnodev).
FOOV=gno.land/r/speakeasytest/vaulttoken; AMM=gno.land/r/speakeasytest/amm
AMM_ADDR=$("$SHIELD" address -realm "$AMM")
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" call -path gno.land/r/demo/defi/foo20 -func Approve "$AMM_ADDR" 5000000 >/dev/null
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" call -path "$AMM" -func AddLiquidity -send 10000000ugnot 5000000 >/dev/null
SW_W="$WORK/sw.json"
"$SHIELD" vault init -wallet "$SW_W" >/dev/null
"$SHIELD" vault init -pool "$FOOV" -wallet "$SW_W" >/dev/null 2>&1
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault deposit -amount 5 -insert -wallet "$SW_W" >/dev/null
SPEAKEASY_MNEMONIC="$RELAYER_MNEMONIC" "$SHIELD" relay -listen 127.0.0.1:8554 -no-insert -vault gno.land/r/speakeasy/vault -swap-adapter gno.land/r/speakeasytest/swap >"$WORK/relayswap.log" 2>&1 &
pids+=($!)
for i in $(seq 1 60); do curl -sf http://127.0.0.1:8554/v1/vault/info >/dev/null && break; sleep 0.5; done
curl -sf http://127.0.0.1:8554/v1/vault/info | grep -q '"adapters":\["gno.land/r/speakeasytest/swap"\]' || { echo "FAIL: relayer should list the swap adapter"; exit 1; }
RT=$(tbal "$RELAYER"); RT=${RT:-0}
"$SHIELD" vault swap -to-vault "$FOOV" -amount 2 -relayer http://127.0.0.1:8554 -wallet "$SW_W" | tee "$WORK/swap.txt"
MINOUT=$(sed -n 's/.*minimum \([0-9.]*\) FOO$/\1/p' "$WORK/swap.txt")
SPEAKEASY_MNEMONIC="$USER_MNEMONIC" "$SHIELD" vault insert -pool "$FOOV" >/dev/null
"$SHIELD" vault balance -pool "$FOOV" -wallet "$SW_W" | grep -q "balance: $MINOUT FOO spendable" || { "$SHIELD" vault balance -pool "$FOOV" -wallet "$SW_W"; echo "FAIL: the swap output ($MINOUT FOO) should be a private note"; exit 1; }
(( $(tbal "$RELAYER") > RT )) || { echo "FAIL: the relayer should get the surplus as a tip"; exit 1; }
echo "private swap: ok (2 GNOT from the vault, swapped on the AMM, $MINOUT FOO re-shielded, one transaction)"

# Invariant: the pool holds exactly one denomination per unspent note.
POOL=$("$SHIELD" status | sed -n 's/^balance: *\([0-9]*\) ugnot$/\1/p')
echo "pool balance: $POOL ugnot"
[[ "$POOL" == "4000000" ]] || { echo "FAIL: 1 GNOT pool should hold 4 notes (1 user + 1 low-balance + 2 from the split), has $POOL"; exit 1; }
echo "E2E PASS"
