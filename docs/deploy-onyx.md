# Deploying to onyx (hackathon)

The plan for putting Speakeasy on the onyx testnet for the Gnome Tavern
hackathon. Realms are immutable, so nothing is deployed until the
statement below is approved.

## Deployed

| | |
|---|---|
| Realm | `gno.land/r/g19m3rt0ahcfe9j75jnjyyk5p2uqfkd55n8vqsml/speakeasy/v0` |
| Transaction | `de954d0ac7ffbdbc6c934b036dfce1f1e8e6168575a04eecd84a3ab2a8e31e6c`, block 1,588,222, 2026-12-03 |
| Package approval | passed (gpas.onyx.testnets.gno.land) |
| Checked | all 11 files identical to the planned build, fee 25 bps to the treasury, `VKDigest` of insert and transact equal to the ceremony keys |
| Smoke test | 2026-12-03, `scripts/testnet-smoke.sh`: deposit of 1 GNOT (tx `81485536…7aa6`), relayed withdrawal of 0.5 GNOT (tx `08c52d72…2c94`); the recipient received 0.49875 GNOT, the 0.25% fee taken |

Its page shows the proving keys line as worded at the time ("A testnet
ceremony: a mainnet deployment gets its own."). The source now reads
better; later deployments carry the new wording.

## What the realm does, in plain language

One realm, the **Speakeasy vault**, at `gno.land/r/<deployer address>/speakeasy/v0`
on onyx-1. Code: `realm/r/speakeasy/vault`.

- **It holds testnet GNOT for people.** Anyone can deposit any amount. The
  deposit is public: the chain shows who put how much in.
- **It pays out only against a valid zero knowledge proof.** A payout shows
  that the spender owns unspent notes in the vault, without showing which
  ones. Each note can be spent once.
- **It lets people pay each other inside the vault** with the amount,
  sender and recipient hidden. Only the relayer fee is public.
- **It keeps public records** that wallets need to find their notes: the
  note tree, encrypted notes, spent markers, a deposit log, and a list of
  the last 32 transactions (kind, block, time, public amount; private
  transfers show no amount).
- **A withdrawal can go to another realm on the owner's terms.** An owner
  can address a withdrawal to an adapter realm (for example a private
  swap) together with instructions their proof commits to. Only that realm
  can collect it, and it cannot change the amount or the instructions. At
  the time of this deploy no adapter exists. One can be added later as
  its own realm, with its own statement, and the vault works with it as
  is: no change to the vault and no approval needed.
- **Ragequit, only in vaults with a provider.** In a vault deployed with
  an association-set provider, the address that made a deposit can always
  take that deposit's value back out publicly to itself, even if the
  provider excludes it. This onyx vault has no provider, so the function
  only refuses ("withdraw normally").
- **When the tree is full, it only pays out.** The note tree has room for
  2^20 = 1,048,576 notes, and every deposit, send or withdrawal adds two,
  so about 524,000 transactions in all (the same tree size as Tornado
  Cash). About 33 slots before the end it stops taking deposits and new
  notes and accepts only withdrawals of whole notes, so every note left
  inside can still leave. There is no practical limit on amounts: one
  transaction can move just under 2^62 ugnot.
- **Anyone can update the note tree** by submitting a proof that the update
  is correct. Relayers do this automatically. An update cannot move funds.
- **No one controls it.** There is no admin, owner, pause, upgrade or
  withdrawal key and no association-set provider. Funds can only leave
  through a valid proof.
- **It charges a fixed protocol fee of 0.25%** on value leaving the vault
  (withdrawals, and the relayer's own fee), paid to the project treasury
  set at deploy (address under Settings). Deposits pay nothing. The rate
  and the treasury are constants in the code: nobody can raise, lower or
  redirect them after the deploy. The fee is rounded up to the next ugnot, so no withdrawal is too
  small to pay it. The app shows the fee at review.
- **What it cannot protect.** Deposits are public. Timing, unusual amounts
  and a small number of users can link a deposit to a withdrawal (the app
  warns about each). Nodes and relayers see IP addresses, which Tor
  hides: it is supported and advised. The command line tool uses Tor by
  default, the app works in Tor Browser with a Secret Recovery Key (Adena
  does not run there), and before the first relayed send or withdrawal the app
  says the node and relayer can see the IP address unless Tor is used.
  The app and relayer can also run as onion services (tested end to end
  in Tor Browser).
- **Proving keys of this deployment.** From the multi party setup ceremony
  held on 2026-12-02: 3 contributors, each on their own device, on top of
  the Perpetual Powers of Tau phase 1, sealed with drand quicknet round
  34484578. The keys are sound if any one contributor discarded their
  secret, and anyone can recompute them from the published transcript
  ([ceremony.md](ceremony.md)). The keys are fixed in the realm's code, so
  this stays true for this vault forever. A mainnet deployment gets its own
  ceremony.
- **Status.** A prototype, not audited at the time of deployment (internal
  reviews only). Not for real funds; no mainnet deploy before a ceremony
  and an audit.
- **Its own page says the same.** The realm's page on gnoweb shows its live
  numbers and a fixed "This deployment" section: no owner, the fee and
  treasury, no provider, where the keys came from, the status, and the
  privacy limits. The keys and status lines are set at deploy
  (`-keys-note`, `-notice`) and can never change afterwards.

## Settings

| Setting | Value |
|---|---|
| Path | `gno.land/r/<deployer address>/speakeasy/v0` (onyx accepts address namespaces; versioned like the gno team's realms, so a fixed vault goes to `v1` beside it; the package is named `speakeasy`) |
| Keys | `keys/ceremony` (`make keys`), the ones the committed `vk.gno` was written from |
| Protocol fee, treasury | 0.25% to `g19m3rt0ahcfe9j75jnjyyk5p2uqfkd55n8vqsml` (onyx: an owner address; mainnet: a DAO or multisig, see below) |
| Association-set provider | none |
| Pool realm | not deployed; the relayer runs with `-no-pool` |

## Costs (onyx gas price: 1 ugnot per 1,000 gas, the same as local)

| | Measured locally |
|---|---|
| Deploy | 109M gas and 296 KB of storage: **about 29.8 GNOT** |
| A deposit | about 0.31 GNOT in fees (mostly storage), paid by the depositor |
| A relayed send or withdrawal | about 0.113 GNOT fee, of which the relayer nets about 0.013 |
| Inserting deposits | about 0.012 GNOT per batch, paid by the relayer |

Fund the deployer with at least **35 GNOT** and the relayer with **about
20 GNOT** (it reports not ready below 5 GNOT). The relayer key should be a
fresh key used for nothing else.

## Steps

Each step that sends a transaction needs its own approval. Deploy early:
onyx may keep a new package inert until its approver enables it (status
at gpas.onyx.testnets.gno.land), and the deadline is 2026-12-18 01:00 UTC.

1. **Keys.** Confirm `keys/ceremony` matches `keys/ceremony/SHA256SUMS`
   (`make keys`) and `realm/r/speakeasy/vault/vk.gno` (`make test-realm`
   passes only if it does). The relayer and the app serve these exact
   files, and a vault can never use other keys.
2. **Deploy** (deployer key, provided by the owner):
   ```sh
   SPEAKEASY_MNEMONIC=… speakeasy deploy -src realm/r/speakeasy/vault \
     -pool gno.land/r/<deployer address>/speakeasy/v0 \
     -protocol-fee 0.25 -treasury g19m3rt0ahcfe9j75jnjyyk5p2uqfkd55n8vqsml \
     -remote https://rpc.onyx.testnets.gno.land:443 -chainid onyx-1 -tor off
   ```
3. **Check** the deployed code: open the realm on
   `https://onyx.testnets.gno.land/r/<deployer address>/speakeasy/v0`, and
   compare `VKDigest("transact")` and `VKDigest("insert")` with the local
   keys (the relayer refuses to start if they differ).
4. **Smoke test** (deposits 1 GNOT, relayed withdrawal of 0.5 GNOT):
   ```sh
   VAULT=gno.land/r/<deployer address>/speakeasy/v0 USER_MNEMONIC=… RELAYER_MNEMONIC=… scripts/testnet-smoke.sh
   ```
5. **Host the app on Cloudflare Pages** (free, HTTPS, no domain needed:
   it gets `https://<project>.pages.dev`). The prover and the larger proving
   keys are split into parts under Pages' 25 MiB file limit and
   reassembled, hash-checked, in the browser. The build writes
   `dist/pages/SHA256SUMS`: attach it to the release and check the live
   site with `scripts/verify-app.sh https://<app> dist/pages/SHA256SUMS`:
   ```sh
   VAULT=gno.land/r/<deployer address>/speakeasy/v0 RELAYER_URL=https://<relayer host> scripts/build-pages.sh
   npx wrangler login          # the owner signs in to Cloudflare in the browser
   npx wrangler pages deploy dist/pages --project-name speakeasy
   ```
   Or upload the `dist/pages` folder in the Cloudflare dashboard (Workers
   and Pages, Create, Pages, Upload assets). The relayer still needs a
   server with HTTPS (below).

   Once the repository is on GitHub, `.github/workflows/pages.yml` does
   this on its own: every push gets a preview link, and a version tag
   (`v1.0.0`) goes live and attaches the build's hashes to that tag's
   release as `app-SHA256SUMS`. It needs the repository secrets
   `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID`, and the Pages
   project's production branch set to `production`.
6. **Or host the relayer and the app together** behind HTTPS:
   ```sh
   VAULT=gno.land/r/<deployer address>/speakeasy/v0 RELAYER_URL=https://<relayer host> scripts/serve-onyx.sh
   ```
   The app is static files plus `config.json` and the proving keys
   (`speakeasy web` serves all three). The relayer needs a long-running
   process. Where to host both is the owner's choice.
7. **Browser check** in Chrome with Adena on onyx: connect, unlock,
   deposit, send, withdraw through the relayer, audit report.
8. **Links.** Put the app, realm and repo links into the README and the
   hackathon submission.

## Treasury on mainnet

On onyx the treasury is an ordinary address owned by the project owner.
On mainnet it must be a DAO or a multisig, never a single person's key:
the address can never be changed after the deploy, so a lost or stolen
single key would lose or misdirect the fee forever, and one person would
control the protocol's income.

## If something is wrong after the deploy

The realm cannot be changed. Deploy a fixed version at the next path
(`speakeasy/v1`) and point the app and relayer at it. Funds in the old vault stay withdrawable with a
proof, because nothing in it depends on an operator.
