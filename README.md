# Speakeasy

Private GNOT on [Gno.land](https://gno.land). Deposit any amount into a
shared vault, pay other Speakeasy accounts with the amount, sender and
recipient hidden, and withdraw any amount to a fresh `g1` address that
nothing links back to you.

Speakeasy is a set of ordinary realms. It needs no chain fork, no new
natives and no wallet changes. Zero knowledge proofs are made in your
browser and checked in Gno with the BN254 pairing functions Gno.land
already ships ([see the BN254 notice](#bn254-and-the-post-quantum-path)).
Your private account is a key made in your browser, with a Secret
Recovery Key to keep safe, the way Railgun and Privacy Pools wallets work.

> **Testnet prototype.** The proving keys come from a 3-person setup
> ceremony on testnet, and the code has had internal reviews, not an
> outside audit. Proofs use the BN254 curve, which the Ethereum Foundation
> now advises treating as insecure ([why we still build on it](#bn254-and-the-post-quantum-path)).
> Use testnet funds only.

**Live on onyx:** the app is at https://usespeakeasy.app, the vault realm
is [gno.land/r/g19m3rt0ahcfe9j75jnjyyk5p2uqfkd55n8vqsml/speakeasy/v0](https://onyx.testnets.gno.land/r/g19m3rt0ahcfe9j75jnjyyk5p2uqfkd55n8vqsml/speakeasy/v0)
and the relayer is at https://relay.usespeakeasy.app. The checksums of
the live build are on the [latest release](https://github.com/speakeasy-gno/speakeasy/releases/latest)
([how to check it](#checking-the-hosted-app)), and the proving keys are on
the [ceremony release](https://github.com/speakeasy-gno/speakeasy/releases/tag/ceremony-2026-12-02).

<p>
<img src="docs/screenshots/withdraw-review.png" width="49%" alt="Reviewing a withdrawal sent by a relayer, with privacy warnings">
<img src="docs/screenshots/account.png" width="49%" alt="Account drawer with private balance and activity">
</p>

## Try it

1. Open the app and click **Connect wallet**, then **Adena**. If Adena is on
   another network, the app offers to add and switch to the right one.
2. Click **Unlock private balance**, then **Create a private account**.
   As in MetaMask, you pick a device password, then the app reveals your
   Secret Recovery Key and asks for its last characters back. The password
   only unlocks this browser and cannot be reset; the Secret Recovery Key
   restores your balance in any browser.
3. **Deposit** some GNOT. The deposit is public, like any transfer. It
   becomes spendable within a minute, once a relayer adds it to the tree.
4. **Send** to a `speakeasy1` address: the chain sees a proof and a relayer
   fee, not who paid whom or how much. Addresses end in a checksum, so a
   typo is caught before you send.
5. **Withdraw** to a fresh `g1` address. Keep **Relayer** selected: it sends
   the transaction and takes its fee from the proof, so the new address
   needs no gas from an account linked to you.
6. Open the account menu: click an activity row to see **what the chain
   saw**, or get a **viewing key** and an **audit report** for an
   accountant.

## What makes it different

- **No chain change.** Groth16 proofs are verified in plain Gno (about 2.4M
  gas). Hashing a Merkle path with Poseidon2, the circuit friendly hash,
  would cost about 1.3B gas in Gno, so **the realm never hashes**: every tree update arrives with its own proof, and
  the realm only compares roots.
- **Your key, not a signature.** A new account is a random key made in the
  browser. The user confirms they saved its Secret Recovery Key, and can
  keep it on the device encrypted with a device password. Unlocking from
  an Adena signature is still offered, behind a warning, until wallets
  bind signatures to the site that asked for them.
- **Notes are found, not stored.** Every note is encrypted on chain to its
  owner, and the encryption is proved in the circuit. The app downloads the
  whole public log and trial-decrypts it in the browser, so the node never
  learns which notes are yours.
- **Disclosure is the owner's choice.** A viewing key shows one account's
  full history but cannot spend. There is no operator or master key.
- **Plain warnings.** Before you confirm, the app says when a withdrawal
  would be easy to link: the recipient is an address you deposit from, the
  amount matches a deposit, the deposit was minutes ago, the amount is
  unusual, or the vault is still small.

## How it works

| Step | Who proves | Public inputs | The realm checks |
|---|---|---|---|
| Deposit | depositor, in the browser | amount, two output commitments, encrypted notes | coins arrived; proof; queues the outputs |
| Insert | any relayer, automatically | old root, new root, up to 32 queued leaves | proof; appends the leaves |
| Send or withdraw | note owner, in the browser | root, 2 nullifiers, 2 outputs, public amount, hash of recipient, relayer and fee | root is recent; nullifiers unused; proof; pays out |

Each transaction spends up to two notes and creates two (a 2-in, 2-out
join-split), so any amount works. When a payment needs more than two notes,
the app offers to combine your two largest notes first. Recipient, relayer
and fee are bound into the proof, so a copied proof cannot redirect funds.
Details, threat model and measurements: [docs/design.md](docs/design.md).
Every choice and what we turned down: [docs/decisions.md](docs/decisions.md).

## Costs

Measured on a local gnodev chain at 1 ugnot per 1,000 gas. Storage is a
deposit of 100 ugnot per byte. On onyx, a deposit measured 18.4M gas and
2,160 bytes of storage (0.216 GNOT).

| | Gas | Storage | Paid by |
|---|---|---|---|
| Deposit | about 18M (0.02 GNOT) | about 2.9 KB (0.29 GNOT) | depositor |
| Private send or withdrawal | about 17M | about 760 B (0.076 GNOT) | relayer, from its fee |
| Insert, up to 32 notes | about 12M | moves notes into the tree | relayer |

A relayer charges gas × 1.5 plus storage × 1.1, plus 0.25% of a
withdrawal: about 0.11 GNOT per transaction at this price. In the local
demo it nets about 0.013 GNOT per relayed transaction.

**Protocol fee.** The onyx vault charges a fixed 0.25% on value leaving
it (withdrawals and relayer fees), paid to a treasury; deposits pay
nothing. The rate (at most 1%) and the treasury are written into the realm
at deploy (`speakeasy deploy -protocol-fee 0.25 -treasury g1…`) and can
never change, so nobody can raise it later. This pays for maintenance and
future audits. On mainnet the treasury must be a DAO or a multisig, never
one person's key.

## The relayer

`speakeasy relay` sends private transfers and withdrawals for a fee, and
inserts queued notes into the tree.

- **Trust.** A relayer cannot steal, redirect or change the fee: the proof
  pins all three. It sees the recipient and could refuse to send, in which
  case you withdraw with **My wallet** (from an account you never deposited
  from), or use another relayer.
- **How many.** One is enough. The app takes a comma-separated list, uses
  the cheapest, and if it fails, proves again for the next one charging at
  most 10% more. Anyone can run one.
- **Checks.** It verifies every proof and the spent list before sending,
  so bad requests cost it nothing. See [docs/relayer.md](docs/relayer.md).

```sh
SPEAKEASY_MNEMONIC="relayer key" speakeasy relay -listen :8545 -vault gno.land/r/<you>/vault
```

## Run it locally

Needs Go 1.25+, Node 20+ (browser tests only), and `gnodev` and `gnokey`
built from gno v1.8.1, the version onyx and mainnet run. Everything runs on
a throwaway chain. On macOS build with `CGO_ENABLED=0`.

```sh
make keys                # the ceremony's proving keys, checked against keys/ceremony/SHA256SUMS
make web                 # the browser prover (Go compiled to WebAssembly)

# The app on http://127.0.0.1:8090 with a chain, a relayer and the vault.
# FUND gives your Adena address 1000 GNOT; add the network "dev" with RPC
# http://127.0.0.1:26657 in Adena, or let the app add it.
GNOROOT=~/src/gno FUND=g1yourwallet scripts/serve-local.sh
```

`DEV=1` adds a test stand-in for Adena, signed by a local key: for testing
only, and only on a loopback address.

## Develop

```sh
make test GNOROOT=~/src/gno      # Go tests and realm filetests with real proofs
make e2e GNOROOT=~/src/gno       # CLI on gnodev: deposits, sends, withdrawals, exact balances
make e2e-web GNOROOT=~/src/gno   # the app in Chromium: every flow, failover, accessibility
PROTOCOL_BPS=25 GNOROOT=~/src/gno scripts/e2e-web.sh   # the same against a vault with a 0.25% fee
TOR_BROWSER_APP="/Applications/Tor Browser.app" GNOROOT=~/src/gno scripts/e2e-tor.sh
                                 # Tor Browser over onion services only (needs Tor network access)
```

Tests use the ceremony keys (`make keys`). After a circuit change,
`SPEAKEASY_KEYS=keys/dev make setup vectors` makes throwaway single-party
keys and rewrites `vk.gno` and the filetests to match; restore those with
git before deploying, since the deployed realm must hold the ceremony keys.

The Tor test publishes the app, the relayer and the node as onion services
from one local tor, then drives Tor Browser itself: it restores a Secret
Recovery Key (no wallet), sends privately, withdraws through the onion relayer, and fails
if any request goes to anything but a `.onion` address. At its onion address
the app uses the onion endpoints from `config.json` (`speakeasy web
-onion-rpc -onion-vault-relayer-url`). The prover needs JavaScript and
WebAssembly, which Tor Browser's higher security levels can turn off; the
app then says so and suggests the Standard level for this site, instead of
failing silently. We have not checked which levels do this: the automated
Tor Browser did not apply security levels, so the test ran at Standard.

The browser test covers the wrong network, unlocking, deposit, a typo
caught by the checksum, private send, relayed and wallet withdrawals,
receive, viewing key, audit report (owner and auditor), revealing the
Secret Recovery Key and restoring from it, combining notes, and a phone
sized layout, with a relayer that fails on purpose listed first.

## Also in this repo

The app uses the GNOT vault. The CLI and realms also include the pieces
below. They are built and tested, but not in the app yet.

- **Fixed pools** (`realm/r/speakeasy/pool`): Tornado Cash style notes of
  one size, the simplest model.
- **GRC20 tokens**: any token in the registry can have its own vault (or
  pool), with the same circuits, keys and proofs. Relayers can take their
  fee in the token. Covered by realm tests and the CLI end to end test with
  the foo20 demo token.
- **Private swaps** through adapter realms: one relayed transaction takes
  a withdrawal from one vault, trades it on an AMM with a minimum output,
  and deposits the result into the other vault as a new note for the same
  owner. The trade is public; who made it is not. The vault only offers a
  hook (`TransactFor`: a withdrawal only the named adapter can collect,
  doing exactly what the owner's proof committed to), so adapters are
  separate realms that can be deployed later next to an existing vault,
  without changing it. The reference adapter and AMM are test realms
  (`realm/r/speakeasytest/swap`, `amm`); tampering, wrong callers and
  token to GNOT swaps are covered by filetests.
- **Association sets** (Privacy Pools style, off by default): withdrawals
  can prove their deposit is in a set a provider publishes. A depositor the
  provider excludes can always **ragequit**: take that deposit's value back
  publicly to the address it came from (`speakeasy vault ragequit`). They
  give up privacy, never the funds. Covered by realm tests (including
  refusals for anyone but the depositor) and the CLI end to end test.
- **A trusted setup ceremony**: a coordinator, a contribution page for
  browsers, and a terminal app contributors install with one line
  ([docs/ceremony.md](docs/ceremony.md)).
- **Tor** support: the CLI uses Tor by default, and the relayer and app can
  run as onion services.

See `speakeasy -h` and [docs/deploy.md](docs/deploy.md).

## Layout

```
realm/r/speakeasy/vault     the vault realm: verifier, keys; filetests/ with real proofs
realm/r/speakeasy/pool      fixed size pool realm
realm/r/speakeasytest       generated test variants (fee, token, provider) and test realms
internal/circuits           Insert, Withdraw and Transact circuits (gnark)
internal/zk                 setup, proving, key files, Gno code generation
internal/shielded           accounts, addresses, notes, note encryption
internal/vault              scanning, note selection, building transactions
internal/relay              relayer server and client
internal/chain              node queries and transactions
internal/ceremony           setup ceremony: coordinator, contributions, beacon
internal/ceremonytui        terminal screens for contributors and the coordinator
cmd/speakeasy               CLI: vault, relay, web, deploy, ceremony, setup
cmd/speakeasy-ceremony      terminal app for ceremony contributors
cmd/wasm                    the browser prover
web/                        the app and the ceremony pages
docs/                       design, decisions, audit brief, deploy and ceremony guides
scripts/                    end to end tests, release and deploy helpers
tests/web                   browser tests (playwright-core, axe-core)
```

## The deployed vault

What the onyx vault does and does not do, in plain language, is in
[docs/deploy-onyx.md](docs/deploy-onyx.md). In short: no owner or admin
key, funds leave only with a valid proof, a fixed 0.25% protocol fee to a
treasury, no association set provider, and keys from a multi party setup
ceremony held on testnet (still not for real funds: no audit yet). The
realm's own page on gnoweb shows the same "This deployment" summary, written into the realm at deploy so it
cannot drift from the code.

## Who sees your IP address, and how to avoid it

The chain never learns who paid whom, but the network still sees who
connects. The RPC node and the relayer see your IP address, and so does the
host of the hosted app (Cloudflare). Two ways to cut that down:

- **Use Tor.** Open the app in Tor Browser and restore your account from its
  Secret Recovery Key (Adena does not run in Tor Browser; make deposits from your
  usual browser, they are public anyway). The command line tool uses Tor by
  default.
- **Run the app yourself.** Nobody serves you the code, and you can read
  what you run. Your browser still talks to the node and a relayer directly.
  From a clone of this repository:

```sh
make keys web
CGO_ENABLED=0 go run ./cmd/speakeasy web -listen 127.0.0.1:8090 -tor off \
  -vault gno.land/r/g19m3rt0ahcfe9j75jnjyyk5p2uqfkd55n8vqsml/speakeasy/v0 \
  -vault-relayer-url <relayer URL> -remote https://rpc.onyx.testnets.gno.land:443,https://rpc.onyx-1.gno.aviaone.com \
  -chainid onyx-1 -chain-name "Gno.land onyx"
```

The relayer URL is the one in the hosted app's `config.json`, or any
relayer you trust. Then open http://127.0.0.1:8090.

Before mainnet, we are exploring an onion address for the hosted app and
decentralized hosting, so the app does not depend on one host.

### Checking the hosted app

Every live version of the hosted app is built by GitHub Actions from a
version tag, and that tag's release carries `app-SHA256SUMS`, the SHA-256
of each file the site serves. To check that https://usespeakeasy.app serves
exactly that build:

```sh
scripts/verify-app.sh https://usespeakeasy.app app-SHA256SUMS
```

To check the build itself, rebuild it with `scripts/build-pages.sh` (the
same vault and relayer) and compare your `dist/pages/SHA256SUMS`. The
prover is built with `-trimpath`, so it is byte-identical when built with
the Go version recorded in `build.txt` (`app-build.txt` on the release).
The app also checks what it runs: the prover and every proving key file
against their hashes, and the proving keys against the verifying key
digest on chain.

## BN254 and the post-quantum path

On December 6, 2026 the Ethereum Foundation advised treating BN254 as
insecure, even against ordinary computers, and asked Tornado Cash users
to withdraw. It named no attack, and no break has been shown. Speakeasy
checks its proofs with Gno's `crypto/bn254`, the only proof curve Gno
offers today.

- **What a break would allow:** forging a proof, which could drain the
  vault. The vault has no owner and no pause.
- **What it would not:** spending needs your Secret Recovery Key, which
  sits behind hashes, and the proofs reveal nothing about which deposit
  is yours. Note encryption uses Baby Jubjub; a break of that curve, or a
  future quantum computer, could reveal past amounts and payments, but
  could not spend them.
- **What is at risk now:** onyx testnet GNOT only, which has no value.

We are asking the gno core team for two things:

1. **BLS12-381 in Gno's standard library,** mirroring `crypto/bn254`.
   Speakeasy then moves its circuits to that curve and runs a new
   ceremony; the realms, relayer and app stay as they are. We asked for
   it in [gnolang/gno#6572](https://github.com/gnolang/gno/issues/6572#issuecomment-7588148328),
   where the gno team is discussing deprecating `crypto/bn254`. Ethereum,
   Zcash and Filecoin rely on BLS12-381. It is still a curve, so it does
   not answer a quantum computer.
2. **A built in STARK checker, for post-quantum safety.** We built a
   fully post-quantum vault (hash based STARK proofs, ML-KEM note
   encryption) and ran deposit, private send and withdrawal on a local
   stock Gno v1.8.1 chain. It works, but each transaction used about 2.33
   billion gas, 77% of a 3 billion block, and a send took about 19
   minutes to prove on an M4 Mac. Checking these proofs in plain Gno code
   is too slow; a built in checker would fix that. The full research,
   step by step, is in [docs/post-quantum.md](docs/post-quantum.md).

Details: [docs/decisions.md](docs/decisions.md) §13.

## Before real funds

1. A stronger proof curve than BN254 (BLS12-381, see above), with the
   circuits moved to it
2. A mainnet setup ceremony with a wider set of contributors (the testnet
   ceremony had 3), and a new vault deployed with its keys
3. An independent audit of the circuits, verifier and realms
4. Mainnet under a registered namespace, with the treasury held by a DAO
   or multisig, and a deposit cap for a staged rollout
5. A legal review of running the app, relayer and protocol fee

## License

Apache-2.0, except `web/assets/adena.png` and `web/assets/gnot.svg`, which
are unmodified copies from the [Adena wallet](https://github.com/onbloc/adena-wallet)
under GPL-3.0 (see `web/assets/NOTICE`). The app loads nothing from other
servers.
