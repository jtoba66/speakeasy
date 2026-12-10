# Running a relayer

A relayer submits withdrawals and private vault transactions for users
whose fresh addresses have no GNOT for gas. It pays the gas, takes the fee
the user's proof commits to, and also inserts queued deposits into the
tree. This guide covers running one reliably. Deployment basics (realms,
keys, TLS) are in [deploy.md](deploy.md).

## 1. Start

```sh
SPEAKEASY_MNEMONIC="relayer key" speakeasy relay \
  -remote https://rpc.example:443 -chainid <chain> \
  -pool gno.land/r/<you>/pool -vault gno.land/r/<you>/vault \
  -listen 127.0.0.1:8545 -ops-listen 127.0.0.1:9545 \
  -min-balance 20000000 -alert-webhook https://hooks.slack.com/services/…
```

Put the public listener behind a TLS reverse proxy (with `-trust-proxy` so
rate limits see client IPs) and, ideally, also publish it as an onion
service (`-onion DIR`). Keep `-ops-listen` private: bind it to localhost or
a management network.

`-remote` takes one node or a comma-separated list. The relayer sends each
request to the node that last answered and moves to the next only when one
cannot be reached; every node that answers at startup must serve the
configured chain id. The app's `config.json` `rpc` field works the same
way, so the hosted app lists the same nodes.

| Flag | Default | What it does |
|---|---|---|
| `-fee` | 0 (priced from gas) | fixed fee per withdrawal, in ugnot (or the token's base unit for a token pool) |
| `-fee-percent` | 0.25 | your share on top of gas, in percent of each withdrawal (private transfers pay gas only; clients refuse more than 1%) |
| `-vault-fee` | `-fee` | fixed fee per vault transaction, in the vault asset's base unit |
| `-swap-adapter` | none | adapter realms you submit private swaps to (comma separated); see below |
| `-token-rate` | none | ugnot one token base unit is worth, to price token fees from gas |
| `-rate` | 30 | requests per client IP per minute |
| `-onion-rate` | 300 | requests per minute over the onion service (shared) |
| `-mix-every` | 0 | timing mixing: submit in shuffled rounds (max 90s) |
| `-no-insert`, `-insert-every` | inserter on, 5s | the deposit inserter loop |
| `-min-balance` | 2000000 (2 GNOT) | below this the relayer is not ready and alerts |
| `-ops-listen` | off | private `/metrics` and `/status` |
| `-alert-webhook` | off | POST `{"text": …}` on low balance |
| `-check-every` | 1m | how often health checks run |

## 2. Fund it

Your income per withdrawal is the margin on gas (gas × 1.5 + storage ×
1.1 covers your cost) plus your percentage share (`-fee-percent`, 0.25% by
default) of the amount withdrawn. On a 1,000 GNOT withdrawal that is about
2.5 GNOT plus a few hundredths. A vault with a protocol fee takes it from
relayer fees too, so a vault relayer quotes its fees grossed up and still
nets its price. Private transfers pay gas only, because their amount is
hidden. The realm's own protocol fee, if any, goes to its treasury, not to
you; `/v1/info` reports it as `protocol_fee_bps`.

Each submission costs the relayer gas plus a storage deposit. The quoted
fee covers both with a margin (gas × 1.5 + storage × 1.1), so the balance
grows as the relayer works. Fees measured on a local chain at 1 ugnot per
1,000 gas:

| Transaction | Gas | Fee |
|---|---|---|
| Pool withdrawal | ~11.9M | ~0.048 GNOT |
| Batch withdrawal | ~16.1M for 2 | ~0.040 GNOT per note |
| Vault send or withdrawal | ~17 to 17.5M, ~760 B storage | ~0.113 GNOT (nets ~0.013) |
| Private swap (spend, AMM trade, re-shield) | ~39 to 43M | ~0.21 GNOT |
| Insertion (up to 32 deposits) | ~11.4M (vault: ~11.9M) | paid by the pool's deposit fee, if it sets one |

The balance only needs to cover bursts and insertions. Set
`-min-balance` to a few hours of peak traffic.

**Token pools and vaults.** Gas is paid in GNOT but fees arrive in the
token, so a relayer for a token realm refuses to start without a fixed fee
in the token (`-fee`, `-vault-fee`) or a `-token-rate`. With a rate, quotes
follow the gas price and a submission whose fee no longer covers gas is
refused; with a fixed fee, choosing a fee that covers gas is up to you.
`/v1/info` reports `asset`, `symbol` and `decimals` so clients show fees in
the token. Keep GNOT on the relayer for gas.

**Private swaps.** With `-swap-adapter gno.land/r/…/swap`, the relayer
also accepts `POST /v1/vault/swap`: a withdrawal to the adapter whose proof
binds the adapter call, plus the re-shield deposit. `/v1/vault/info` lists
`adapters` and `swap_fee`, the gas fee for the larger transaction (priced
like the others from a 50M gas budget; measured ~0.21 GNOT). Your
percentage share is added on top. Output above the user's minimum is sent
to you as a tip, in the output asset. You can only submit the call as
proven; changing anything makes the proof fail.

## 3. Health checks

| Endpoint | Listener | Answer |
|---|---|---|
| `GET /healthz` | public | 200 while the process runs (liveness) |
| `GET /readyz` | public | 200 `{"ready":true}`, or 503 with the failing check names |
| `GET /status` | ops | full report: every check, the balance, when it ran |
| `GET /metrics` | ops | Prometheus text format |

Readiness checks, run every `-check-every` and at most every 10s on request:

- **node**: the RPC node answers and serves the configured chain id.
- **vk_withdraw**, **vk_transact**: the deployed realms still use the
  verifying keys this relayer loaded (a redeployed realm with new keys
  would make every proof check fail).
- **balance**: the relayer holds at least `-min-balance`.

Point a load balancer's health check at `/readyz`, and an uptime monitor at
both. The public answer names failing checks but never the balance.

## 4. Metrics

All metrics are counters or gauges about the relayer as a whole: no
addresses, IPs, nullifiers or per-request times. Even so they show when
traffic happens, which is why they live on the private listener.

| Metric | Type | Labels |
|---|---|---|
| `speakeasy_relay_requests_total` | counter | `route` (API paths, else `other`), `code` |
| `speakeasy_relay_submissions_total` | counter | `kind`: `withdraw`, `batch`, `vault` |
| `speakeasy_relay_notes_total` | counter | `kind` (a batch counts each withdrawal) |
| `speakeasy_relay_submit_failures_total` | counter | `kind` |
| `speakeasy_relay_fees_ugnot_total` | counter | `kind` |
| `speakeasy_relay_gas_used_total` | counter | `kind` |
| `speakeasy_relay_inserted_total` | counter | `realm` |
| `speakeasy_relay_insert_errors_total` | counter | `realm` |
| `speakeasy_relay_last_insert_timestamp` | gauge | `realm` |
| `speakeasy_relay_balance_ugnot` | gauge | |
| `speakeasy_relay_ready`, `speakeasy_relay_check_ok` | gauge | `check` |
| `speakeasy_relay_mix_queue` | gauge | requests waiting for a mixing round |
| `speakeasy_relay_low_balance_alerts_total` | counter | |
| `speakeasy_relay_uptime_seconds` | gauge | |

Suggested alerts (Prometheus rules):

```yaml
- alert: RelayerNotReady
  expr: speakeasy_relay_ready == 0
  for: 5m
- alert: RelayerBalanceLow
  expr: speakeasy_relay_balance_ugnot < 20000000
- alert: RelayerSubmissionsFailing
  expr: rate(speakeasy_relay_submit_failures_total[15m]) > 0.1 * rate(speakeasy_relay_submissions_total[15m])
- alert: InserterStuck
  expr: time() - speakeasy_relay_last_insert_timestamp > 3600 and rate(speakeasy_relay_insert_errors_total[15m]) > 0
```

## 5. Alerts

When the balance first drops below `-min-balance`, the relayer logs
`ALERT: …` and, with `-alert-webhook`, posts `{"text": "…"}` to the URL
(Slack and Mattermost incoming webhooks, Discord's `/slack` endpoint, and
most chat tools accept this). It alerts again only after the balance
recovered and dropped again.

## 6. Restarts and upgrades

On SIGTERM or SIGINT the relayer stops accepting connections, lets
in-flight requests finish (a waiting mixing round is submitted at once),
stops the inserter and exits, logging `relay: stopped cleanly`. It waits at
most 2.5 minutes. With systemd:

```ini
[Service]
EnvironmentFile=/etc/speakeasy/relayer.env   # SPEAKEASY_MNEMONIC=..., mode 0600
ExecStart=/usr/local/bin/speakeasy relay -listen 127.0.0.1:8545 -ops-listen 127.0.0.1:9545 ...
Restart=always
TimeoutStopSec=180
```

Clients fail over automatically: list several relayers in the web app
(`speakeasy web -relayer-url https://r1,https://r2`) and users keep working
while one restarts. A failed submission is safe to retry elsewhere: a note
can only be spent once, and every relayer checks that off chain before
paying gas.

## 7. Privacy duties

- Logs carry transaction hashes, fees and gas, never recipients or IPs.
  Keep it that way if you add logging; turn off proxy access logs or strip
  IPs from them.
- Do not run the RPC node your users' wallets query on the same host
  under the same name: it would see both the queries and the submissions.
- Offer an onion address; Tor users are otherwise visible to you by IP.
