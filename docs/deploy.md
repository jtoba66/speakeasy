# Deploying

## 1. Keys

Mainnet keys come from a ceremony ([ceremony.md](ceremony.md)), which writes
`keys/ceremony/*` and the realm's `vk.gno`. Regenerate and run the realm
tests against them:

```sh
speakeasy testvectors -keys keys/ceremony
make test-realm
```

## 2. Realm

The realm must live under a namespace you control (mainnet enforces
namespaces through `r/sys/names`). Deploy with your registered key:

```sh
speakeasy deploy -pool gno.land/r/<you>/pool -remote https://rpc.gno.land:443 -chainid gnoland-1 \
  -key <name> -home ~/.gnokey
```

`deploy` uploads the realm sources (tests excluded) with `gnomod.toml`
rewritten to the target path and the package renamed to the path's last
element (gno.land requires they match). `-denom 10` sets the note size;
deploy one pool per size, for example `.../pool` (1 GNOT), `.../pool10`,
`.../pool100`. All sizes share the same circuits and keys, and each pool
needs its own relayer process (`speakeasy relay -pool ...`).
`-asp g1…` names an association-set provider (Privacy Pools; off by
default): withdrawals must then prove membership in a set it publishes
with `speakeasy asp publish`. `-deposit-fee 0.001` adds a fee per
deposit that pays whoever inserts it (relayers do automatically), so
inserters fund themselves and filling the tree costs more. On mainnet the inert code policy stores the
package first; the approver oracle activates it once it type-checks.
Deployment measured on gnodev: ~36M gas plus the storage deposit for the
code (100 ugnot per byte).

Deploy the vault the same way, from its own sources (it shares the
Insert circuit and has its own Transact keys):

```sh
speakeasy deploy -pool gno.land/r/<you>/vault -src realm/r/speakeasy/vault \
  -remote https://rpc.gno.land:443 -chainid gnoland-1 -key <name> -home ~/.gnokey
```

**Protocol fee.** Add `-protocol-fee 0.75 -treasury g1…` to either command
to take 0.75% of all value leaving the realm for the treasury: every
withdrawal, and the relayer fee of a private transfer. Deposits pay none. The rate is fixed for the deployment and capped at 1%
in the realm code; `deploy` refuses a higher rate, a missing or invalid
treasury, and the realm's own address. Use a multisig or an entity as the
treasury, after legal advice. Run relayers with `-fee-percent` (0.25% by
default) so the total a user pays stays at 1%.

**Token pools and vaults.** Add `-token <grc20reg key>` (for example
`gno.land/r/demo/defi/foo20.FOO`) to either command: the realm then holds
that GRC20 token instead of GNOT. `deploy` checks the key in the registry,
reads its decimals, and reads `-denom` and `-deposit-fee` in the token's
unit. It installs `realm/assets/grc20.gno` in place of the realm's
`asset.gno`; nothing else changes. The token realm must offer the usual
top-level `Approve(cur, spender, amount)` (foo20 does), since deposits
approve the pool or vault and then deposit, in one transaction. Run its
relayer with a fee in the token (`-fee`, `-vault-fee`) or `-token-rate`.

The realms are immutable: there is no admin key and no upgrade path. A fix
means deploying a new pool and asking users to withdraw from the old one,
which always stays withdrawable.

## 3. Relayer

Run at least one relayer, funded with GNOT for gas and nullifier storage
(health checks, metrics, alerts and restarts: [relayer.md](relayer.md)):

```sh
SPEAKEASY_MNEMONIC="..." speakeasy relay -pool gno.land/r/<you>/pool \
  -remote https://rpc.gno.land:443 -chainid gnoland-1 -listen :8545
```

Add `-vault gno.land/r/<you>/vault` to serve the vault from the same
process and key (and insert its queued notes). Vault transactions cost the
relayer ~0.065 GNOT each (mostly storage deposit), so fund it accordingly.
Put it behind TLS (any reverse proxy). It quotes fees from the chain's gas
price; set `-fee` to fix one instead.

**Run two or more.** Clients fail over automatically: list every relayer
in `speakeasy web -relayer-url https://r1.example,https://r2.example` (per
pool: `-pools path=https://r1+https://r2`). Use separate keys, hosts and,
ideally, operators. Keep their fees within 10% of each other, or failover
to the dearer ones will be skipped.

**Onion service.** With the `tor` package installed, add
`-onion /var/lib/speakeasy/relay-onion`: the relayer also answers at a
`.onion` address (printed at startup, advertised in `/v1/info`, stable as
long as the directory is kept; back it up like a key). Onion requests share
one rate-limit budget (`-onion-rate`, default 300 per minute) because Tor
hides client addresses. If you run tor yourself instead, point a
`HiddenServicePort 80 127.0.0.1:8545` at the relayer; note that its
requests then all come from 127.0.0.1 and share the per-IP limit.

## 4. Web app

```sh
make web
speakeasy web -pool gno.land/r/<you>/pool -vault gno.land/r/<you>/vault -chainid gnoland-1 \
  -remote https://rpc.gno.land:443 -relayer-url https://relayer.example -listen :8080
```

The served files are static except `config.json` and `/keys/*`, so they can
also be hosted on any static host: copy `web/`, the key files under
`keys/` (`withdraw.*`, `transact.*`; the 90 MB insert key is never needed
by browsers), and a `config.json` like:

```json
{"rpc": "https://rpc.gno.land:443", "chainId": "gnoland-1", "pool": "gno.land/r/<you>/pool",
 "relayer": "https://relayer.example", "vault": "gno.land/r/<you>/vault", "vaultRelayer": "https://relayer.example"}
```

Never pass `-dev-signer` outside local testing.

**Onion address.** `-onion DIR` publishes the app as a `.onion` service.
Give the endpoints Tor Browser visitors should use, so their requests never
leave the onion network: `-onion-rpc http://….onion:26657`,
`-onion-relayer-url http://….onion` (and `-onion-vault-relayer-url`), and
per pool `-pools path=https://relayer|http://relayer.onion`. Clearnet
visitors see the app's onion address in its Tor notice. On a static host,
put the same values under `"onion"` in `config.json`:
`{"self": "http://….onion", "rpc": "…", "relayer": "…", "vaultRelayer": "…", "pools": {"path": "…"}}`.

On a static host, add the headers `speakeasy web` sends itself:
`Content-Security-Policy: … frame-ancestors 'none'`, `X-Frame-Options: DENY`,
`Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff` (the page's
own meta CSP cannot express `frame-ancestors`).

## Checklist before real funds

- [ ] A stronger proof curve than BN254 (README, "BN254 and the post-quantum path")
- [ ] Ceremony with independent contributors, transcript published
- [ ] Audit of circuits, verifier, realm
- [ ] Testnet run (Onyx) with the exact mainnet build
- [ ] At least two independent relayers
- [ ] Deposit cap or staged rollout while the pool is new
