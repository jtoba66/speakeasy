# Trusted setup ceremony

Groth16 needs keys for each circuit, generated from secret randomness.
Whoever knows that randomness can forge proofs and drain the pool.
`speakeasy setup` uses one party's randomness and is for development only. Mainnet keys must
come from a multi party ceremony: they are sound as long as **at least one**
contributor in each phase discarded their randomness.

The ceremony uses gnark's `mpcsetup` (BN254). The transcript is a plain
directory that contributors pass along by any channel.

## Steps

### Phase 1: use the Perpetual Powers of Tau (recommended)

Phase 1 is universal, so there is no need to run one. The
[Perpetual Powers of Tau](https://github.com/privacy-scaling-explorations/perpetualpowersoftau)
for BN254 has many independent contributors and publishes snarkjs `.ptau`
files. Download one with at least 2^19 powers (the Insert circuit has
279,872 constraints, more than 2^18 = 262,144; Transact has 41,170 and
Withdraw 9,206), check its hash against the published list, and import it:

```sh
speakeasy ceremony import-ptau -dir ceremony -ptau ppot_0080_19.ptau
```

The importer checks the file's format and curve, that every point is valid,
and with randomized pairing checks that it is one consistent powers-of-tau
sequence (τ, α, β agree across all vectors and both groups). It keeps the
prefix the circuits need and writes `srs.bin`. Who contributed is attested by
the public ceremony's own transcript, not by this check. The decoder is
tested against a file made by snarkjs itself
(`internal/ceremony/testdata/snarkjs_pot4.ptau`), and phase 2 on top of it
produces working keys.

Tornado Cash did the same: a public phase 1, then its own phase 2 with over
a thousand contributors. Only phase 2 below needs this project's contributors.

### Phase 1: run your own (alternative)

```sh
# Universal powers of tau, sized to the largest circuit (Insert).
speakeasy ceremony contribute1 -dir ceremony      # contributor 1
speakeasy ceremony contribute1 -dir ceremony      # contributor 2, on the dir from 1
# ...
speakeasy ceremony seal1 -dir ceremony -beacon "<drand round N randomness>"
```

### Phase 2: per circuit (insert, withdraw and transact)

Anyone can contribute; one honest contributor is enough. Each one needs a
few minutes and a few GB of RAM for the Insert circuit.

```sh
speakeasy ceremony contribute2 -dir ceremony      # contributor 1
speakeasy ceremony contribute2 -dir ceremony      # contributor 2
# ...
speakeasy ceremony seal2 -dir ceremony -beacon "<drand round M randomness>" \
  -keys keys/ceremony -gno realm/r/speakeasy/pool/vk.gno   # also writes the vault vk.gno

speakeasy testvectors -keys keys/ceremony         # regenerate realm tests
```

Each contribute step prints the SHA-256 of the file it wrote; contributors
publish it so the chain of custody is public. Seal steps re-verify every
contribution from the files alone, so anyone can audit the result by
running them on the published transcript.

## Running it with the coordinator (recommended)

`speakeasy ceremony serve` runs the whole phase 2 for you: a queue, a
contribution web page, verification of every upload, and a public
transcript. It needs the built web app (`make web`) and phase 1 (above).

```sh
SPEAKEASY_CEREMONY_ADMIN=<secret> speakeasy ceremony serve -dir ceremony -listen :8090 \
  -closes-at 2026-12-12T18:00:00Z -min-contributions 3 -beacon-delay 1h
# put it behind TLS, then share https://ceremony.example/ceremony.html
```

**The plan.** On its first start with `-closes-at`, the coordinator writes
`plan.json` and serves it at `/transcript/plan.json`. It fixes, before
anyone contributes:

- when the ceremony closes (it then stops by itself; the admin can still
  close early),
- how many contributions it needs before it can be sealed,
- which future [drand](https://drand.love) quicknet round seals it (the
  first round due `-beacon-delay` after the close),
- the SHA-256 of `srs.bin` and of each circuit's starting state.

The plan cannot change: a restart with different values is refused, and a
restart without the flags reads it back. **Publish plan.json somewhere the
coordinator does not control** (a commit in the public repo, a post) before
the first contribution, so nobody can quietly swap the starting state or
pick a beacon after the fact. The page and the terminal app show the
closing time with a countdown, the minimum, the beacon round with a link to
check it, and the starting hashes. The close is recorded in `closed.json`
and survives restarts; nobody can join after it.

- **Contributors** open the page, enter a name, and wait. When their turn
  comes the page downloads the current state of each circuit, adds their
  randomness in the browser (gnark's own phase 2 code compiled to
  WebAssembly; randomness from `crypto.getRandomValues`, never stored or
  sent), and uploads the result. Expect about 10 minutes in a browser,
  mostly for the Insert circuit. They get an attestation (their hashes)
  to publish. The terminal app (below) does the same in seconds.
- **Running it.** In a terminal, `serve` shows a live operator screen:
  the plan, the current turn with each circuit's progress and time left,
  the line, and the latest activity (joins, verified uploads, accepted and
  rejected contributions, timeouts). Its log goes to
  `<dir>/coordinator.log`; `-plain` prints log lines instead (for
  services). Ctrl-C stops it; everything is on disk and a restart picks up
  where it left off (people in line rejoin by themselves).
- **The admin page** at `/admin.html` shows the same view in a browser,
  live, after signing in with the admin token, with buttons to end the
  current turn (a stuck contributor), remove someone from the line, and
  close the ceremony. The same from a terminal, anywhere:
  `SPEAKEASY_CEREMONY_ADMIN=<secret> speakeasy ceremony admin -coordinator
  URL status | skip | remove ID | close`. Someone removed, or whose turn
  is ended, is told so and is not put back in line automatically.
- **The coordinator** gives each person one turn (`-slot`, default 30 min),
  verifies every upload against the chain before accepting it (a broken or
  malicious contribution is refused on arrival), writes accepted ones as
  `<circuit>/NNNN.ph2`, and keeps the public log at `/transcript/log.json`.
  The transcript files are downloadable under `/transcript/`.
- **To finish**, wait for the closing time (or close early with `curl -X
  POST -H "X-Admin-Token: <secret>" https://ceremony.example/api/close`),
  then after the announced drand round is out run `speakeasy ceremony seal2
  -dir ceremony`. It refuses while the ceremony is open or below the
  minimum, fetches the announced round from the public drand relays, checks
  its BLS signature against drand's quicknet key (built in, so no relay is
  trusted), saves it as `beacon.json`, and seals with its randomness.
  `-beacon` is refused for a ceremony with a plan. Sealing also refuses
  keys whose delta equals gamma or the generator, the mistake behind real
  exploits of setups that skipped phase 2.
- **Contributors check what they build on.** The terminal app and the page
  compare each downloaded state with the public log (the last logged hash,
  or the announced starting hash) and refuse to contribute to anything
  else.
- **Anyone can re-verify** a downloaded transcript:
  `go run ./cmd/verify-transcript ceremony insert withdraw transact`.
  It checks every file against `log.json`, `srs.bin` against the plan,
  every contribution, and `beacon.json` against the plan and drand's key,
  then prints each circuit's verifying-key digest, which must equal the
  deployed realm's `VKDigest`. It also recomputes the announced starting
  states (slow). It prints `TRANSCRIPT OK` and exits 0 only for a finished
  ceremony: a plan, the announced beacon, at least the announced number of
  contributions, and the right starting states. `-partial` checks an
  unfinished one and lists what is missing instead of failing.

### The terminal app for contributors

`speakeasy-ceremony` is a small program (about 12 MB, nothing else to
install) for people who would rather not use a browser, or want the
fastest turn. Build it for every platform with the coordinator's address
built in:

```sh
COORDINATOR=https://ceremony.example VERSION=v1 \
  BASE_URL=https://ceremony.example/app scripts/ceremony-release.sh
```

This writes `dist/ceremony-v1/`: binaries for macOS, Linux and Windows
(Intel and ARM), `SHA256SUMS`, and two installers. Put the folder at
`BASE_URL` and give contributors one line:

```sh
curl -fsSL https://ceremony.example/app/install.sh | sh     # macOS, Linux
irm https://ceremony.example/app/install.ps1 | iex          # Windows PowerShell
```

The installer picks the right binary, checks it against `SHA256SUMS`, and
starts it. The builds are reproducible: anyone with the same Go version can
run the script and get the same hashes. The CLI has the same app built in
(`speakeasy ceremony contribute2 -coordinator URL`).

What the contributor sees:

1. How many have contributed and how many are waiting, and what will
   happen, in plain words.
2. A prompt for their name or handle (or `-name`), then confirmation.
3. A live screen: their place in line, then on their turn a countdown and
   each circuit's progress (download, adding randomness, upload, the
   coordinator's check).
4. A receipt with their hashes, saved as `speakeasy-ceremony-<N>.txt`, to
   post publicly.

How it handles trouble:

- **Network drops** are retried with growing waits (2 s up to 30 s), while
  waiting and during the turn. A circuit interrupted midway is redone from
  a fresh download with fresh randomness.
- **A lost place** (the coordinator restarted, or the turn passed while the
  computer was asleep or offline) is taken again at the back of the line
  automatically, up to 5 times, with a notice on screen.
- **Ctrl-C** gives the place or the turn back to the coordinator right
  away, so nobody waits for a slot that will not be used.
- **A closed ceremony** is reported plainly; nothing is sent.
- On a Mac it keeps the computer awake while it runs. `-plain` prints log
  lines instead of the live screen (also used automatically when the output
  is not a terminal), and `NO_COLOR` turns off colors.

`scripts/ceremony-web.sh` is a dry run of all of this on the two smaller
circuits: a small phase 1, the coordinator, two browser contributors, a
CLI contributor, and an independent re-verification (about 6 minutes).

## Measured at full size

`scripts/ceremony-rehearsal.sh` ran the whole thing at the current full
size, 2^19, on 2026-12-02: a 10-core Apple M4 with 16 GB, one machine
playing every contributor (a test of the process, not of security). Other
test suites ran on the same machine during the coordinator start and the
final verification, so treat those times as upper bounds. It passed: the
transcript re-verified and the sealed keys proved all three circuits.

| Step | Time | Notes |
|---|---|---|
| Phase 1, per contribution (only if not importing the PPoT file) | ~4.6 min | 96 MB per file |
| Phase 1 seal and verification | ~6.5 min | srs.bin 96 MB |
| Coordinator first start (initial phase 2 states) | ~31 min | one time; a restart on the cached states took ~10 min |
| Browser contribution, all three circuits | **~8.3 min** | Chrome, incl. download and upload |
| CLI contribution, all three circuits | **~24 s** | |
| Verify the whole transcript, seal, prove | ~18.5 min | anyone can repeat it |

Phase 2 files per contribution: Insert 25 MB, Transact 17 MB, Withdraw
16 MB (the smaller circuits carry the same domain). A turn of 30 minutes
leaves browser contributors ample margin; with one contributor every ~10
minutes, 100 contributors take under a day of queue time.

The earlier rehearsal at 2^18 (before Insert gained the submitter's address,
decisions §10) took ~11 min per browser contribution and ~19 min to verify;
the larger size did not slow contributions on this machine.

`scripts/ceremony-crowd.sh` then queued a crowd on the same transcript: 3
browser and 3 CLI contributors at once, one who gave up their turn, and one
who re-uploaded the current state unchanged. The quitter's turn passed on,
the empty upload was refused ("the challenge does not match the previous
contribution's hash"), the six real contributions were accepted in queue
order (browsers ~10.5 min each, CLI ~30 s each), and the 8-contribution
transcript verified and proved for all three circuits.

## The 2026-12-02 testnet ceremony

The keys in `keys/ceremony` and the committed `vk.gno` files come from this
ceremony. It is for testnet; a mainnet deployment gets its own, with a
wider call for contributors.

- **Phase 1:** the Perpetual Powers of Tau, `ppot_0080_19.ptau` (2^19),
  blake2b `72840fbae3c073a63b4914fade8b71ccfdadd5c7c708d6adabdb312b6c744cfeb04a1c233f9d5645d4d7557fa8a3d2569c26c9af12d9c4c7dbef3f9305180176`
  (the hash PPoT publishes), sha256
  `d0cadfb7d5bad6c5e0b012fb1c4bbaa3cc98fe249988f9f99d1818175e4c2015`.
  Imported to `srs.bin`, sha256
  `ccd1765e5d9c44529af91d1e4eb046ffa022ba7b0763dfdafb3ef9df2b8c6073`.
- **Plan:** announced 2026-12-02 23:43:18 UTC, closing 30 minutes later,
  at least 3 contributions, sealed with drand quicknet round 34484578.
  `plan.json` is in the transcript and in this repo's history; it was not
  posted anywhere else before the first contribution.
- **Phase 2:** 3 contributors, each on their own device (two with the
  terminal app, one in a browser), accepted between 23:47 and 23:57 UTC.
  The coordinator ran on the organizer's machine on a local network.
- **Closed** at 2026-12-03 00:13:18 UTC with 3 contributions. **Beacon:**
  round 34484578, randomness
  `1562d2528157c2f213fe672282b6322fb07e39b17dc4a4b5488445d75e40b049`,
  signature checked against drand's quicknet key.
- **Verifying-key digests** (each realm's `VKDigest` must match):

  | Circuit | Digest | Used by |
  |---|---|---|
  | insert | `714c74b85a31ccc7e235118c2d819bcd030b3c66e87596e9b126728d8531a042` | vault, pool |
  | transact | `9558acce731dbea329daa25eaedbdcc81724b4894b18dc7bfa99801695fac971` | vault |
  | withdraw | `e0b4d9c51df417e99d7cea0b3edf02b821e0211560542ab3d5c3bfd4c69045f5` | pool |

- **The pool's Withdraw keys will be replaced.** A review found that a
  Withdraw proof is not bound to one pool or chain. The fix changes the
  circuit, so it needs a new phase 2 for Withdraw before any pool is
  deployed. The
  vault does not use Withdraw.

### Getting the keys and checking them

The verifying keys are small and committed. The proving keys (about 230 MB)
and the transcript are assets of the GitHub release `ceremony-2026-12-02`,
the way Zcash, Tornado Cash and Semaphore ship theirs. Their hashes are in
`keys/ceremony/SHA256SUMS`.

```sh
make keys     # downloads the proving keys and checks every file against SHA256SUMS
```

To check the keys came from the ceremony, download
`ceremony-transcript.tar.gz` from the same release and run:

```sh
tar -xzf ceremony-transcript.tar.gz
go run ./cmd/verify-transcript -prove ceremony insert withdraw transact
```

It recomputes everything from `srs.bin`, every contribution and the beacon,
and prints the digests above. Clients also refuse proving keys that do not
match the verifying key on chain, so a wrong download cannot make a proof.
Maintainers prepare the release with `scripts/release-keys.sh <ceremony
directory>`, which writes `SHA256SUMS` and prints the `gh release` command.

## Choosing the beacon

The coordinator picks it for you (above): a drand quicknet round due after
the close, announced in `plan.json` before the first contribution. drand is
run by the League of Entropy, a group of independent organizations; each
round is a threshold BLS signature nobody can compute early. Because the
round is fixed in advance and its value comes out only after the close,
neither the last contributor nor the organizers can steer the final keys.

## Checked against how others run ceremonies

We compared this setup with published guidance and recent ceremonies (NCC
Group's review of zk-SNARK ceremonies, zkSecurity's 2026 write-up of setups
drained because phase 2 was skipped, the Privacy Pools v2 ceremony, PSE's
p0tion and the Ethereum KZG ceremony).

Covered:

- A public, multi party phase 1 (Perpetual Powers of Tau) and a phase 2
  per circuit.
- Every upload verified on arrival; the whole chain re-verifiable from the
  files by anyone.
- Closing time, minimum and beacon round announced before the first
  contribution, and unchangeable.
- A beacon nobody can predict, verified against the network's key.
- Contributors refuse a state that is not the published one.
- A check against keys a skipped phase 2 leaves behind (delta equals
  gamma).
- Contributor hashes published; a receipt for each contributor.
- Reproducible contributor builds, checked against `SHA256SUMS`.

Limits to know about (stated plainly so nobody overstates the result):

- **Who contributed is not proven.** Names are whatever people type; one
  person could join under several names (at most 3 places per IP address at
  once). Some ceremonies require a GitHub login to slow this down. It does
  not affect safety, which needs only one honest contributor, but a count
  of names is not a count of independent people. Public attestations prove
  a hash is in the log, not that its author was honest.
- **Forgetting the randomness is best effort.** It lives only in memory and
  is never written to disk, but Go and browsers cannot guarantee memory is
  wiped. Contributors who want more can use a machine they then switch
  off, or several.
- **One implementation.** Contributions, verification and the independent
  checker all use gnark's `mpcsetup`. A bug there would affect all of them;
  no second implementation exists for this format.
- **Name the roles.** Before starting, say publicly who runs the
  coordinator and who holds the admin token, and publish `plan.json`.

## Cost

On a laptop CPU each phase 1 contribution and verification takes tens of
seconds; the full test with two parties (`SPEAKEASY_CEREMONY_TEST=1 go test
./internal/ceremony`) runs in about five minutes.

## Notes

- Phase 1 can reuse the Perpetual Powers of Tau (`ceremony import-ptau`,
  above), which brings many more contributors than running our own.
- Changing a circuit invalidates its phase 2 and requires a new phase 2
  ceremony (phase 1 can be reused if the domain size still fits).
