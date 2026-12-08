# Design notes

## Goal

Private GNOT transfers on Gno.land mainnet with no protocol change. Every
component is a realm, a wallet-side program, or a relayer anyone can run.

## Constraints measured on the mainnet stdlib (gno test, `// Gas:`)

| Operation | Gas |
|---|---|
| Groth16 verify, 5 public inputs (5 G1Mul + 5 G1Add + 4 pair pairing) | 2.36M |
| Emit a ~270 character event | 64k |
| One `modexp` x^7 mod r | 78k |
| Poseidon2-7 (91 rounds) in pure Gno | 28.7M |
| 20 level Poseidon2 Merkle path in pure Gno | 1.29B |
| Hex decode 768 bytes in Gno | 10.4M |

Block limit: 3B gas (protocol default). Consequences: never hash in the
realm; pass proofs as `[]byte` (base64 in MsgCall, decoded natively by the
keeper); embed verifying keys as byte literals.

## Measured on a live chain (gnodev)

Gas per transaction on gno.land is dominated by stored objects, not
compute: every object a transaction reads costs ~59k gas, every write ~24k,
and every byte added costs 100 ugnot of storage deposit.

| Probe | Gas |
|---|---|
| Trivial realm call (baseline) | 1.3 to 1.8M |
| Groth16 verify (5 inputs) | ~2.4M |
| One avl.Tree insert | ~2.2M |
| Deposit (final layout) | ~8.2M |
| Withdraw (final layout) | ~10.6M |

The realm's storage layout follows from this:

- Verifying keys and constants are string **constants**, compiled into the
  package, so loading them touches no stored object.
- Byte strings are held as `string`, not `[]byte`: a string is stored inline
  in its parent object, a `[]byte` is an object of its own.
- Recent roots are one `[64]string` array, scanned linearly.
- Nullifiers are stored hex-encoded (64 chars each) in 256 pre-allocated
  string shards selected by the hash's last byte, each kept sorted for
  binary search. A linear scan would cost ~5k gas per entry and could be
  inflated by an attacker grinding nullifiers into one shard; with binary
  search only the bytes read and rewritten grow (~37 gas/byte). Every
  spent nullifier is also appended to a public log (`Nullifiers(start)`);
  wallets download the whole log incrementally and check locally, so no
  query depends on which notes a wallet holds. Relayers use the direct
  `IsSpent` query.
- `VKDigest(circuit)` exposes a hash of the compiled verifying keys; every
  client compares its local keys against it at startup.
- Commitments append to one open chunk; every 256 deposits the chunk moves
  into an avl tree, so the avl cost is amortized.
- MsgCall rejects a send the callee never reads, so `Deposit` reads
  `unsafe.OriginSend()`; the balance check, not that value, authorizes it.

Storage for two deposits and one withdrawal went from 8.6 KB (the first version,
built on avl trees) to 309 B, and the relayer's per-withdrawal cost from ~105k to
~20k ugnot.

## Verification

Groth16 over BN254. The prover sends `-A | B | C` (256 bytes); negating A
off-chain removes all field arithmetic from the realm. The realm checks

    e(-A,B) · e(α,β) · e(L,γ) · e(C,δ) == 1,   L = K₀ + Σ xᵢ·Kᵢ

Every public input must be a canonical scalar (< r). `G1Mul` reduces mod r,
so without this check a nullifier hash n and n + r would both verify and the
same note could be spent twice.

Circuits must not use gnark commitments (for example range checks built on
lookups):
the Gno verifier does not implement the extra Pedersen check. `zk.Setup`
refuses keys that have any.

Public inputs that appear in no constraint get a zero verifying-key point and
are not bound by the proof. Recipient, relayer and fee are each squared inside
the Withdraw circuit; `internal/zk/zk_test.go` checks that altering any public
input breaks verification.

## Wallet sync

`Commitments(start, count)` returns stored leaves as hex over `vm/qeval`, so
wallets rebuild the tree without an event indexer. Queries cost the user
nothing.

## Tree updates

Deposits do not touch the tree. `Deposit` checks the coins and appends the
commitment to a pending queue (bounded at 512). `Insert`, callable by
anyone, takes the oldest queued commitments (up to 32) and verifies one
proof (`Insert` circuit, 279,869 constraints for 32 leaves) that they were
appended at `nextIndex` onward, moving the root from the current root to the new one.
Unused slots are zero in the proof: inserting 0 into an empty slot leaves
the root unchanged, and the circuit requires zeros to be trailing so the
realm's count of real leaves is exact. The realm builds the public inputs
from its own state, so the prover chooses nothing.

This removes the deposit collision of the first design (every deposit
proof was tied to the current root). Two inserters racing only waste the
loser's gas. Relayers run an inserter loop; users can also `speakeasy insert`.
Deposits need no proof at all, so the web app never downloads the insert
key (90 MB) and a deposit costs ~4.5M gas instead of ~8.2M.

Withdrawals may use any of the last 64 roots, so insertions landing between
proof generation and submission do not invalidate them.

## Deposits

The pool tracks `accounted`, the ugnot it owes to unspent notes. A deposit
succeeds when `balance - accounted >= Denomination`. Rationale: the
`OriginSend` + `IsUserCall` pattern only works for direct `maketx call`,
which would block deposits from `maketx run` scripts and other realms, the
basis for private use of existing apps. Coins sent to the pool without a
deposit can be claimed by the next depositor; only the sender loses.

## Notes derived from the account key

Pool notes are derived from the shielded account's spending key:
`base = H(H(sk, PoolTag), poolField(chain, pool))`, note `i` is
`(H(base, 2i), H(base, 2i+1))` (`internal/note/derive.go`). Wallets (CLI
`speakeasy deposit`, the web app) derive the next unused counter, skipping any
commitment already inserted or queued, and recover with `note.Scan`: derive
from 0, keep notes whose commitment the pool holds, stop after 20 misses in
a row. `speakeasy notes -recover` and the web app's refresh do this, so the
account's Secret Recovery Key alone restores pool notes.
`speakeasy deposit -random` keeps independent random notes; imported notes
are random too.

## Inserter reward

`DepositFee` (set at deploy, default 0) is paid with each deposit on top of
the note and sent to the caller of the `Insert` that includes it. Inserting
then pays for itself (at 1 ugnot / 1000 gas a full batch of 32 deposits costs
~0.011 GNOT, so a fee of ~0.001 GNOT per deposit covers it), and filling the
tree costs an attacker the fee on every slot. The realm tracks collected
but unpaid fees (`rewards`) so the pool always holds notes + rewards.

## Note sizes

Each pool has one fixed note size (`Denomination`, set at deploy time and
exposed as `NoteSize()`); circuits never see it, so 1, 10 and 100 GNOT pools
share keys. Clients read the size from the chain. `speakeasy deposit -amount`
splits an amount greedily across pools. Each size has its own anonymity
set, and deposits split at the same moment can be linked by timing and
total, so the CLI warns users to spread them out.

## Association sets (Privacy Pools)

The Withdraw circuit proves the note's commitment is in two trees: the
pool tree (`root`) and an association set (`assocRoot`), both public
inputs. A pool deployed without a provider (`ASP = ""`, the default)
requires `assocRoot == root`, so the second path repeats the first and
nothing changes for users. A pool deployed with `-asp g1…` accepts any of
the provider's latest published root or the one before it (so a deposit
the provider drops stops working after its next publish, while proofs in
flight survive one publish). The provider builds a tree of deposits it
vouches for (`speakeasy asp build`), publishes the root and a
download URI on chain (`speakeasy asp publish`), and hosts the leaves; clients
rebuild the tree, check the root against the chain, and prove membership.
An excluded deposit cannot be withdrawn privately while the provider
keeps excluding it. In the vault its depositor can still **ragequit**: a
public withdrawal of that deposit's notes back to the address that made it,
proved against a tree holding only its label (an Insert proof by the
depositor) instead of the provider's set (decisions §5.3). The fixed pool
has no ragequit. The provider cannot move funds; the cost is a second
Merkle path (9,206 constraints in total).

Liveness: deposits open only after the provider's first published set,
and if the provider then publishes nothing for ~120k blocks (about a week)
the pool falls back to no provider (`AssociationActive()` turns false and
withdrawals prove against the pool tree). A lost provider key therefore
cannot lock funds in permanently.

Privacy caveats: the association root is public, so a provider that
publishes a deliberately small set shrinks the anonymity set of whoever
withdraws against it (clients count how many set leaves are real deposits
and warn below 20). Fetching the set right before withdrawing shows the
provider an IP and a time; the web app prefetches and caches sets, and the
CLI accepts a set downloaded earlier (`-asp-set`). A URI read from the
chain is only fetched over HTTP(S).

The vault uses labels instead, since its notes descend from several
deposits (see Labels below).

## Vault (variable amounts, private transfers)

The vault is a second realm built on the same rules (the realm never
hashes; every tree change and spend is a proof; the realm builds every
public input it can from its own state).

**Notes and keys.** A note is `(amount, pubkey, blinding, label)`. An
account's spending key `sk` gives `ak = H(sk, AkTag)`, the nullifier key
`nk = H(sk, NkTag)`, the decryption scalar `e = H(sk, EncTag)` with key
`E = e·G` on Baby Jubjub, and the owner key
`pubkey = H(H(ak, nk), H(E.x, E.y))`. The commitment is
`H(H(amount, pubkey), H(blinding, label))` and the nullifier
`H(H(cm, index), nk)`, so only the owner can spend and each leaf has one
nullifier. The address `speakeasy1<H(ak, nk)><compressed E>` carries what
a payer needs. Everything derives from `sk`, so one Secret Recovery Key
restores everything.

**Viewing keys (selective disclosure).** A viewing key is `ak`, `nk` and
the decryption scalar `e` (`speakeasy vault viewkey`, or "Export viewing
key" in the web app). It finds every incoming note, reads amounts and
computes nullifiers, so it sees the full history and balance. It cannot
spend, because spending proves knowledge of `sk`. The owner key is
recomputed from the viewing key and checked against the address, so an
owner cannot hand an auditor a fake `nk` that hides spends, and because the
circuit proves every output is encrypted to the key its owner key commits
to, the viewing key sees every note the account can spend.
`speakeasy vault audit -view KEY [-json]` produces the report an auditor,
accountant or bank needs. This matches Zcash's full viewing keys.

**Labels and association sets (Privacy Pools for the vault).** Every
deposit sends a fresh nonce and the realm labels it `sha256(depositor ‖
nonce)` (top byte cleared), so a label is bound to its depositor and cannot
be claimed or front-run by anyone else; the realm refuses a reused label
and logs `(label, amount, depositor)` publicly (`Deposits()`). Notes carry
their deposit's label. In a vault deployed with a provider (`-asp`, label mode),
the circuit enforces that a deposit labels its outputs with the deposit's
label and spends nothing, that a transaction only combines inputs of one
label and its outputs with value inherit it, and that a withdrawal while
the provider is active proves its label is in the provider's published
label tree. Value leaving through a relayer fee counts as a withdrawal
too: any transaction with a fee proves its label while the provider is
active. Value from an excluded deposit can therefore never leave
through the provider's path, however it was moved around inside. Without a
provider (the default) labels are carried but not enforced, and notes from
any deposits combine freely. In label mode a payment's recipient learns its
label, and so which public deposit funded it; the web app says so.

**Transact circuit** (2 inputs, 2 outputs, 41,170 constraints).
Proves each input is owned and in the tree under the public root (inputs
with amount 0 skip the Merkle check: `(root - Root) · amount = 0`), the
nullifiers are correct and distinct, the outputs are well formed, every
amount is in [0, 2^64), and `in0 + in1 + publicAmount = out0 + out1`. The
realm computes `publicAmount = extAmount - fee (mod r)` itself, so the
prover cannot choose it, and sums stay far below `r` so nothing wraps.
It also proves each output's encryption (below) and that each input's
owner key holds the owner's canonical encryption key.

**External data.** `extDataHash = sha256(recipient | 0 | relayer | 0 |
be64(extAmount) | be64(fee) | enc0 | enc1)` with the top byte cleared is a
public input the realm recomputes. A relayer or front-runner therefore
cannot change the recipient, the fee or the encrypted outputs.

**Flows.** Deposit: `extAmount > 0`, fee 0, coins sent with the call (for a
direct call they must equal `extAmount` exactly). Private send:
`extAmount = 0`, a relayer fee. Withdrawal: `extAmount < 0` paid to the
recipient, fee to the relayer. Every transaction creates two outputs (the
payment and change, or a padding note of value zero).

**Finding notes without an indexer.** Each output's commitment and its
160-byte encrypted note (`R = r·G`, then amount, blinding and label each
masked with `H(k, i)`, `k = H(S.x, S.y)`, `S = r·E`; five field elements
the circuit proves and the realm takes as public inputs) go into an
append-only outputs log. Wallets page through it and trial-decrypt; the
recomputed commitment authenticates the plaintext, so no MAC is needed.
Outputs are queued and inserted in log order, so output *i* is leaf *i*;
wallets match by position, never by commitment.

**Spent status without leaking ownership.** Every spent nullifier is also
appended to a public nullifier log. Wallets download the whole log
incrementally and check locally, so no query depends on which notes a
wallet owns. (Asking about one's own notes, even by shard, lets the node
match a wallet's queries to the relayed transaction seconds later.)

**Capacity.** The tree holds 2^20 leaves, but the Insert circuit
range-checks all 32 slots of a batch, so queueing stops 31 slots early.
Once full, the vault drains: a withdrawal is still accepted if both its
outputs are the public zero note (amount, key and blinding all zero; the
realm compares the commitment), which proves no value is left in outputs it
drops. Clients see `IsFull()` and withdraw whole notes (`vault.Drain`), so
funds can never be locked in.

**Accounting.** `accounted` is what notes are owed. Deposits add, withdrawals
and fees subtract; `vault status` shows it next to the bank balance (they
match unless someone sends coins outside a deposit). The vault refuses
itself as recipient or relayer.

## Threat model and known limits

- **The proof curve:** proofs are Groth16 on BN254, checked with Gno's
  `crypto/bn254`. On 2026-12-06 the Ethereum Foundation advised treating
  BN254 as insecure, naming no attack. A break would allow forged proofs
  (draining the vault), not spending without `sk` or learning which
  deposit a proof spends. A break of Baby Jubjub, or a quantum computer,
  would expose note contents through `E`, not `sk`. Mainnet waits for
  BLS12-381 in Gno (decisions §13).
- **Trusted setup:** the keys come from a multi party phase 2 on top of the
  Perpetual Powers of Tau, sound if one contributor was honest. The testnet
  ceremony had 3 contributors; mainnet gets its own, wider one.
- **Fixed note sizes:** amounts cannot leak within a pool, but large or odd
  amounts need several notes across pools. The vault handles arbitrary
  amounts, at the cost of amounts becoming a linking signal at the edges
  (deposits and withdrawals are public; private sends are not).
- **Timing and linkage:** a deposit followed at once by a withdrawal of the
  same number of notes (or, in the vault, the same amount) is linkable.
  Users should wait, and the size of the anonymity set matters. The CLI and web app warn about
  amount matches, recent deposits, reused deposit addresses, unusual
  amounts and small sets.
- **Vault junk:** transactions of value zero are valid and use two tree slots
  each. Filling the tree costs ~0.065 GNOT per transaction (gas plus
  storage), roughly 34k GNOT in total; the drain mode keeps funds
  withdrawable and a new vault can be deployed. A flood can also fill the
  512-entry queue until someone inserts, or expire roots (64 kept), which
  makes proofs in flight fail and be retried.
- **Relayer:** sees the recipient and could censor, but cannot redirect
  funds or change the fee. Users can always self-relay from a fresh funded
  address. Relayers verify proofs off chain before any chain call and
  rate limit per client IP. A batch is all or nothing, so a requester who
  spends their own note between the relayer's simulation and the batch can
  make it fail at the relayer's cost (griefing, not theft).
- **Web app:** a new account is a random key made in the browser, its
  Secret Recovery Key. As in MetaMask, the user may first set a device
  password, then reveals the key and types its last 6 characters back
  before the account opens. With a device password the key is kept on the
  device encrypted (PBKDF2-SHA256, 600,000 rounds, AES-GCM); the password
  only unlocks that browser and cannot be reset. The unlocked key is kept
  in memory only. Unlocking from an Adena signature over a fixed message is
  still offered, behind a warning: anyone who obtains that signature can
  spend the account, and today any site can ask for it. The activity
  history is stored encrypted (AES-GCM) under a key derived from the
  account key. Clearing site data loses only that history; the balance
  comes back from the chain. The page loads no third-party resources, and
  refuses proving keys whose digest differs from the one on chain. The
  prover code itself is checked only against a hash from the same site, so
  it is as trustworthy as the host serving it; the CLI avoids that.
- **Timing:** relayers can run with `-mix-every 60s`: requests wait for the
  next round and each round is submitted in a random order, so a
  transaction cannot be matched to its request by timing.
- **Dev signer:** `speakeasy web -dev-signer` signs deposits on the server
  with a local key. It is for automated tests and listens on localhost by default.
- **Secrets on disk:** the CLI wallet (`~/.speakeasy/wallet.json`, mode 0600)
  holds pool notes and vault spending keys in plain text, and signing keys
  come from the `SPEAKEASY_MNEMONIC` / `SPEAKEASY_KEY_PASSWORD` environment,
  which other processes of the same user can read. Use a dedicated user or
  machine for a hot relayer key.
- **Labels before a provider:** notes created while a vault has no provider
  carry labels nothing enforced; if a provider is added later they can
  leave only if it lists their labels (its timeout preserves liveness).
- **Metadata (IP addresses):** nodes and relayers see the IP address of
  each request. The CLI routes through Tor by default whenever an endpoint
  is outside this machine and local network (`-tor auto`): an explicit
  `-proxy`, else a running Tor (9050, Tor Browser's 9150, or
  `SPEAKEASY_TOR_SOCKS`), else it starts `tor`. Without Tor, spending
  commands refuse unless `-tor off`. Relayers and the web app can publish onion
  services (`-onion`); the web app, opened at its onion address, uses onion
  endpoints only, and elsewhere shows a one-time notice before the first
  relayed transaction. Remaining limits: a clearnet visitor who dismisses
  the notice is visible to the relayer; Tor itself can be defeated by an
  adversary watching both ends; and a deposit made with Adena reveals the
  depositor's IP to Adena's node (the deposit address is public anyway).
- **Gas pricing:** mainnet BN254 gas rows are marked "draft"; a recalibration
  could change costs but not correctness.
- **Compliance:** fixed pools and the vault both support an optional
  association-set provider, and vault accounts can disclose their history
  with a viewing key.
