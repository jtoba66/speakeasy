# Decision log

Every significant choice in Speakeasy, the alternatives we turned down,
and the work each idea came from. It is the source for the whitepaper's
design and credits sections, so it records reasons, not just outcomes.
Measurements are from the local gnodev chain unless noted; costs are in
GNOT at 1 ugnot per 1,000 gas.

Each entry: **Decision**, then *Why*, *Rejected* (alternatives and why
not), and *Credit* (where the idea comes from).

---

## 1. Ground rules

### 1.1 No chain change, no wallet change
Everything is a realm (Gno smart contract), a client program, or a service
anyone can run. Users deposit with the Adena wallet they already have.

- *Why:* a privacy layer that needs a hard fork or a custom wallet waits on
  other people's roadmaps. Gno.land already ships BN254 pairing functions,
  which is all a Groth16 verifier needs.
- *Rejected:* a protocol-level shielded pool (as in Zcash or Penumbra):
  stronger integration, but a chain change. A custom wallet: friction for
  every user, and one more thing to audit.
- *Credit:* the "contract on an existing chain" model is Tornado Cash's.

### 1.2 Testnet only until the audit
Development and testing run on a local gnodev chain. For the Gnome Tavern
hackathon (December 2026) the vault goes on the onyx testnet, labeled a
prototype, with keys from a testnet ceremony. No mainnet deploy before a
mainnet ceremony, an independent audit and legal review.

- *Why:* privacy tools draw scrutiny the moment they are visible. Testnet
  GNOT has no value, so a public testnet demo puts nobody's funds at risk;
  mainnet would.
- *Changed:* until December 2026 nothing was deployed or hosted at all.
  The hackathon needs a working testnet deployment, and the realms are
  immutable, so the deployment statement is written and approved first.

### 1.3 One language: Go everywhere
Realms in Gno (Go for the chain), circuits in Go (gnark), CLI, relayer and
ceremony tooling in Go, and the browser prover is the same Go code compiled
to WebAssembly.

- *Why:* exactly one implementation of every cryptographic step, shared by
  the terminal, the relayer and the browser. Two implementations (say Go
  and JavaScript) would have to agree bit for bit forever, and would double
  the audit.
- *Rejected:* circom + snarkjs (the Ethereum standard): mature, but
  JavaScript/Rust tooling beside a Go chain, and a second codebase for the
  browser.
- *Credit:* gnark (Consensys) for circuits and proving.

---

## 2. Cryptography

### 2.1 Groth16 over BN254
- *Why:* the chain has BN254 pairing functions (EIP-197 layout). A Groth16
  proof is 256 bytes and verifies in about 2.4M gas, the cheapest
  verification there is.
- *Rejected:* PLONK or Halo2 (universal or no setup): larger proofs and
  costlier verifiers with no native support on Gno.land. STARKs: no trusted
  setup, but proofs of about 220 to 290 KB, and our own STARK verifiers in
  Gno used half to three quarters of a block (§13.3).
- *Cost accepted:* Groth16 needs a trusted setup per circuit, hence the
  ceremony (§7).
- *Revisited:* the Ethereum Foundation's December 2026 warning on BN254
  (§13).
- *Credit:* Groth (2016); EIP-196/197 for the curve interface.

### 2.2 The realm never hashes
All tree updates and spends are proved off-chain; the realm only verifies
proofs and builds public inputs from its own state.

- *Why:* measured on the mainnet stdlib, one Poseidon2 hash in pure Gno
  costs ~28.7M gas and a 20-level Merkle path ~1.29B, against a 3B block
  limit. On-chain hashing is impossible at any sane cost.
- *Rejected:* on-chain Merkle updates (Tornado Cash's design on Ethereum,
  where MiMC/Poseidon run as precompile-like contracts).
- *Credit:* proving tree insertions instead of computing them follows
  batched-insertion designs such as Semaphore/Tornado Nova's tree updates.

### 2.3 Poseidon2 (width 2, 8 full + 56 partial rounds)
- *Why:* a SNARK-friendly hash keeps circuits small (the Withdraw circuit
  is 9,206 constraints). We use the parameters the Poseidon2 paper gives
  for BN254 at 128-bit security, as implemented in gnark-crypto, instead of
  our own choice.
- *Rejected:* SHA-256 in-circuit (tens of thousands of constraints per
  hash), MiMC (older, more rounds), original Poseidon (slower than
  Poseidon2). An earlier wider Poseidon2 instance was replaced during the
  audit to stay on analyzed parameters.
- *Credit:* Grassi, Khovratovich, Rechberger, Roy, Schofnegger (Poseidon,
  2021); Grassi, Khovratovich, Schofnegger (Poseidon2, 2023).

### 2.4 Canonical public inputs, no gnark commitments
Every public input must be below the field modulus; circuits may not use
gnark's commitment extension.

- *Why:* the curve multiplication reduces modulo r, so a nullifier n and
  n + r would both verify and a note could be spent twice. gnark
  commitments add a Pedersen check the Gno verifier does not implement.
- *Credit:* the double-spend-by-non-canonical-input bug class is
  well known from Ethereum mixers.

---

## 3. Fixed pools (Tornado Cash model)

### 3.1 Fixed note sizes, one pool per size
1, 10 and 100 GNOT pools share keys; the size is a constant set at deploy.

- *Why:* identical notes give the largest, cleanest anonymity sets: every
  withdrawal could be any deposit of that size.
- *Rejected:* one pool with variable amounts (that is the vault, §4).
- *Credit:* Tornado Cash.

### 3.2 Deposits queue; anyone inserts in batches of 32 with one proof
- *Why:* if each deposit had to prove its own tree update, two deposits in
  one block would collide on the same root. Queuing removes the race, makes
  deposits proof-free (~4.5M gas instead of ~8.2M), and spares the browser
  the 90 MB insert key. Inserters may earn an optional per-deposit reward.
- *Rejected:* per-deposit tree proofs (the first version; collisions).
- *Credit:* batched insertion as in Tornado Nova and Semaphore-style
  incremental trees.

### 3.3 Pool notes derived from the account key (one backup)
A pool note is `(H(base, 2i), H(base, 2i+1))` with `base = H(H(sk,
PoolTag), H(chain, pool))` and a counter `i`. The account's Secret Recovery
Key therefore restores every pool note: wallets derive notes from counter 0
and check them against the pool's deposits, stopping after 20 unused
counters in a row.

- *Why:* a random note is a bearer secret with no recovery; losing one
  loses that GNOT, and a user with ten deposits has ten secrets to keep.
  Deriving them makes the account's one key the only thing to back up, for
  pool notes and the private wallet alike.
- *No protocol change:* a derived note is an ordinary (nullifier, secret)
  pair; circuits, realm and note format are unchanged, and random notes
  (imported, or deposits without an account) still work.
- *Separation:* the pool seed `H(sk, PoolTag)` is one-way, and chain and
  pool are hashed in, so notes never repeat across pools or chains and
  reveal nothing about the account's vault keys.
- *Residual risk:* two devices restored from one key that deposit at the
  same moment could pick the same counter and deposit one note twice (the
  second deposit would be unspendable). Wallets skip counters already in
  the pool or its queue before depositing; deposit from one device at a
  time.
- *Credit:* BIP-32/BIP-44 hierarchical wallets and their gap limit.

### 3.4 64 recent roots accepted
- *Why:* insertions landing between proving and submission must not
  invalidate a withdrawal.
- *Credit:* Tornado Cash's root history.

### 3.5 Deposits authorized by balance, not by the call's coins
The pool tracks what it owes (`accounted`); a deposit succeeds if the
balance covers it.

- *Why:* the usual "coins sent with this call" check only works for direct
  calls, which would block deposits from scripts and other realms, the basis
  for private use of other apps.
- *Cost accepted:* coins sent without a deposit go to the next depositor.

### 3.6 Storage layout chosen by measured gas
Constants for keys, strings instead of byte slices, one array of roots,
nullifiers hex-encoded in 256 sorted shards, commitments in chunks moved to
an avl tree every 256 deposits.

- *Why:* on Gno.land gas is dominated by stored objects (~59k gas per read,
  ~24k per write, 100 ugnot per byte of storage). This layout cut storage
  for two deposits and a withdrawal from 8.6 KB to 309 B.

---

## 4. Private wallet ("vault", Zcash / Tornado Nova model)

### 4.1 Two inputs, two outputs, any amount
- *Why:* variable amounts and private payments between users need a UTXO
  model; two inputs and two outputs cover payment plus change and stay
  small (41,170 constraints, with the encryption proof of §4.3). Larger
  payments merge notes first (the app offers it).
- *Rejected:* more inputs per transaction (bigger circuit for every user),
  account-based encrypted balances (needs homomorphic encryption and chain
  support).
- *Credit:* Tornado Nova (two in, two out on Ethereum); Zcash Sapling's note
  model.

### 4.2 Zcash-style keys: spend, nullifier and viewing keys
`ak = H(sk, AkTag)`, `nk = H(sk, NkTag)`, owner key
`pk = H(H(ak, nk), H(E.x, E.y))` with the encryption key `E` of §4.3.

- *Why:* lets an owner hand out a viewing key that sees full history but
  cannot spend, and makes that key checkable: since `pk` commits to
  `H(ak, nk)`, an owner cannot give an auditor a fake `nk` that hides
  spends (an audit finding we fixed).
- *Rejected:* a single key (no safe disclosure), any operator-held
  "compliance key" (a backdoor; never).
- *Credit:* Zcash Sapling key hierarchy and full viewing keys.

**Audit report.** `speakeasy vault audit [-view KEY] [-csv FILE]` and the
app's *Audit report* (Settings, or "Auditor? Open a report from a viewing
key" with no account) turn a viewing key into a transaction list: type,
received, spent, net, the depositor behind each deposit, balance and
totals, as a table, CSV or a printed PDF. It is computed in the browser or
CLI from the public logs; the key never leaves the device.

- *How:* every vault transaction appends two nullifiers and (unless the
  tree is full) two outputs, so transaction t owns nullifier pair t and
  output pair t; drains only happen once the tree is full, so they never
  shift earlier pairs. The report books a note's spend on the transaction
  whose nullifier pair holds it. Types follow from what the key can
  decrypt: both outputs and no spends is a deposit, one output and no
  spends is a receipt, a spend with one output back is a send, a spend
  with both outputs back is a withdrawal or a merge.
- *Limits, stated in the report:* a viewing key cannot see the other side
  of a payment, nor tell a withdrawal from a merge, and the chain stores
  no times. Within those limits it is complete, and provably so: every
  output is encrypted inside the proof (§4.3) to the key the recipient's
  owner key commits to, and spending a note proves its owner key holds the
  owner's canonical encryption key. So every note the account can ever
  spend is readable with its viewing key; an owner cannot hide notes from
  their own auditor (a note under any other key is unspendable). The
  owner's own report fills in exact kinds, times, hashes and recipients
  from the browser's history.
- *Rejected:* an indexer service that knows every account's history.

### 4.3 Encrypted notes on chain, found by trial decryption
Each output carries a 160-byte encrypted note in a public log; wallets
download the log and try to open each one. The encryption is proved in the
Transact circuit (verifiable encryption):

- *How:* the account's decryption scalar is `e = H(sk, EncTag)` and its
  key `E = e·G` on Baby Jubjub (the twisted Edwards curve over BN254's
  scalar field, so the circuit works on it natively). The owner key is
  `H(H(ak, nk), H(E.x, E.y))`, and the address carries `H(ak, nk)` and
  `E`. For each output the prover picks `r`: `R = r·G`, `S = r·E`,
  `k = H(S.x, S.y)`, and amount, blinding and label are each masked with
  `H(k, i)`. The five field elements (`R` and the three masked values)
  are public inputs; the circuit recomputes them from the note it
  commits to. Spending recomputes `E` from `sk`, so a note under any
  other key cannot be spent.
- *Cost:* the circuit grows from 22,578 to 41,170 constraints (scalar
  multiplications by plain double-and-add: gnark's built-in one needs a
  Groth16 commitment the Gno verifier does not support). Proving takes
  ~0.43 s on 4 cores and ~1.46 s on one (was ~0.29 s and ~0.93 s); the
  proving key grows from 8.9 to 15.2 MB. On-chain verification gains 10
  public inputs.
- *Why:* no indexer or server that learns who receives what, and viewing
  keys that are verifiably complete, which most deployed systems (Zcash,
  Monero, Tornado Nova) do not offer. The commitment authenticates the
  plaintext, so no separate MAC is needed.
- *Rejected:* an off-chain mailbox server (learns recipients' IPs and
  timing), an event indexer (an extra service to trust and run).
- *Credit:* MACI (Baby Jubjub key exchange and Poseidon encryption,
  proved in circuit); Aztec's constrained note delivery; Zcash's in-band
  encrypted notes; Tornado Nova's encrypted outputs.

### 4.4 Spent status from a full public nullifier log
Wallets download every spent nullifier and check locally (pools and vault).

- *Why:* asking the node "is my note spent?", even by shard, lets it match a
  wallet's queries to a relayed transaction seconds later. Found and fixed
  in the full audit.

### 4.5 External data bound into the proof
Recipient, relayer, amounts, fee and the sealed notes are hashed into a
public input the realm recomputes.

- *Why:* a relayer or front-runner cannot change where money goes, the fee,
  or the recipient's sealed notes.
- *Credit:* Tornado Nova's extDataHash.

### 4.6 Drain mode when the tree is full
- *Why:* a full tree must never lock funds in. Once full, a withdrawal whose
  outputs are both the public zero note is still accepted.

### 4.7 Token notes: any GRC20, same circuits, one swapped file
Pools and vaults can hold a GRC20 token instead of GNOT. Every place that
moves value goes through three functions in `asset.gno`
(`receiveAsset`, `sendAsset`, `Held`); `speakeasy deploy -token KEY` installs
`realm/assets/grc20.gno` in their place, using the registry
(`gno.land/r/nt/grc20reg`). Circuits, keys, proofs and clients are
unchanged: a note's amount is just a number of base units.

- *Deposits:* the user approves the realm on the token realm and deposits,
  in one transaction (two messages; all or nothing). A direct user call
  always pays through the allowance; a script or another realm may instead
  transfer first and then call, and tokens above what notes are owed count
  (as with GNOT coins). Coins sent to a token realm are refused, so they
  cannot be stranded.
- *Relayer fees in the token:* the proof binds a fee in the realm's asset.
  Relayers set a fixed token fee or a token rate; clients cap token fees at
  5% of the amount (GNOT keeps its fixed caps).
- *Why one file, not a generic realm:* gno has no generics over assets and
  a deployed realm cannot change what it holds. Swapping one small,
  separately reviewed file keeps a single audited codebase, and each token
  gets its own anonymity set, which is unavoidable: a FOO note and a GNOT
  note can never share a pool.
- *Rejected:* wrapping tokens into GNOT-like coins first (extra trust and a
  public wrap/unwrap step); one multi-asset pool (asset type would have to
  be hidden in the circuit, a new circuit and ceremony).
- *Tested:* generated filetest realms (`realm/r/speakeasytest/pooltoken`,
  `vaulttoken`) with foo20, and the CLI e2e on gnodev.
- *One account, several vaults; gas along with tokens:* a shielded key
  works in any vault, so the CLI uses one account everywhere (the web app
  shows the GNOT vault only). A token withdrawal can bring GNOT for gas to the
  same fresh address, as a second withdrawal from the GNOT vault, made
  first so a failure leaves the tokens untouched. The two withdrawals
  are visibly linked by their shared recipient, which is the point.

---

## 5. Compliance without a backdoor

### 5.1 Association sets: optional, off by default
A pool or vault may be deployed with an association-set provider that
publishes the set of deposits it vouches for; withdrawals prove membership
without revealing which deposit.

- *Why:* lets honest users show their funds did not come from a listed
  hack, while no one, including the provider, can move or freeze funds
  beyond refusing its own path. Off by default keeps the base protocol
  neutral.
- *Liveness:* deposits open only after the provider's first publish; if it
  goes silent for ~120k blocks (about a week) the pool falls back to no
  provider. A lost provider key cannot lock funds.
- *Rejected:* mandatory screening at deposit (a gatekeeper, and it fails
  open once funds are in), operator-held keys (a backdoor).
- *Excluded deposits:* see §5.3 (ragequit); before it, an excluded deposit
  was stuck while the provider kept excluding it.
- *Credit:* Buterin, Illum, Nadler, Schär, Soleimani, "Blockchain Privacy
  and Regulatory Compliance: Towards a Practical Equilibrium" (2023), and
  0xbow's Privacy Pools.

### 5.2 Labels in the vault, bound to the depositor
Every deposit's label is `sha256(depositor ‖ nonce)`; notes inherit it; a
transaction combines inputs of one label; any exit (withdrawal or relayer
fee) proves its label is approved while a provider is active.

- *Why:* value moved around inside the vault still cannot leave through the
  provider's path if its origin was excluded. Binding the label to the
  depositor stops front-running a deposit's label (an audit finding). Fees
  count as exits so value cannot leak out through the fee field (an audit
  finding).
- *Cost accepted:* in label mode a payee learns which public deposit funded
  the payment; the app says so.
- *Credit:* 0xbow's label design for Privacy Pools.

### 5.3 Ragequit: an excluded depositor can always take their deposit back
In a vault with a provider, `Ragequit` lets the address that made a deposit
withdraw that deposit's value publicly to itself, approved or not.

- *Why:* a provider can exclude a deposit by mistake, or stop serving; the
  depositor should lose privacy, never funds. With it, the provider's only
  power is to make an exit public.
- *How, with no new circuit:* the caller proves (1) with the Insert circuit
  that a root belongs to a tree holding only their deposit's label (slot 0
  of the empty tree, submitted by them), and (2) a withdrawal whose
  association root is that root, so every note it spends carries the label.
  The realm checks the caller made that deposit (the deposit index now keeps
  the depositor per label) and pays only the caller, with no relayer.
  Keys, circuits and the ceremony are unchanged.
- *Cost accepted:* two proof checks in one call (measured 23.8M gas on
  gnodev, against about 17M for a relayed withdrawal), and an Insert proof
  on the client (heavier than a Transact proof). The protocol fee applies
  as on any exit.
- *Not yet:* the web app has no ragequit button (the onyx vault has no
  provider); the CLI has `speakeasy vault ragequit`.
- *Credit:* 0xbow's Privacy Pools ragequit.

---

## 6. Relayers and timing

### 6.1 Relayers submit withdrawals and private sends
- *Why:* a fresh address has no GNOT for gas; paying gas from a known
  address would link it. The relayer pays and takes a fee bound in the
  proof.
- *Rules:* proofs are verified off-chain before anything touches the chain;
  the client never proves a higher fee than it was shown; one note cannot be
  queued twice; per-IP rate limits.
- *Credit:* Tornado Cash relayers.

### 6.2 Fees: gas × 1.5 + storage × 1.1
- *Why:* gas prices move between quote and submission; storage is exact.
  Measured: pool withdrawal ~0.048 GNOT, vault send/withdrawal ~0.095 GNOT.

### 6.3 Batched withdrawals, and mixing rounds that share a transaction
Several withdrawals go out as one transaction with one `Withdraw` call
each (`POST /v1/withdraw/batch`, up to 8; `speakeasy withdraw -n 3`). The web
app does not batch withdrawals. With mixing on, a round puts different
users' withdrawals from the same pool into one transaction, and falls back
to one transaction each if the combined one fails.

- *Why:* a transaction's fixed overhead (signature, account, loading the
  realm) is ~7.8M of a lone withdrawal's ~11.9M gas; a batch of three used
  ~20.3M (~6.8M per note). The batch fee (priced for the worst case, two
  notes) is ~17% lower per note. Sharing a transaction with strangers also
  hides which withdrawals belong together better than sharing a round.
- *Atomic:* a transaction lands whole or not at all, so a batch is never
  half done.
- *Rejected:* one proof for N withdrawals (a new circuit and ceremony to
  save ~2.4M of verification gas each, when overhead and storage dominate).
- *Privacy note:* notes withdrawn together to one address show they belong
  together; the app and CLI warn and offer one fresh address per note.

### 6.4 Several relayers, automatic failover
The CLI (`-relayer a,b,c`) and the app (a comma separated list in Relayers
or Settings, or `speakeasy web -relayer-url a,b`) ask every relayer for a
quote in parallel and use the cheapest acceptable one, ties going to list
order. If a submission fails for a reason that is not the request's fault
(unreachable, 408/422/425/429, or 5xx), the next relayer is tried.

- *Why:* one relayer is a single point of failure. When it is down, users
  with fresh addresses cannot withdraw at all (they have no gas).
- *Re-proved per attempt:* the proof binds the relayer's address and fee,
  so each attempt is proved afresh for the relayer that will submit it.
  This costs a few seconds of proving per failover, never money.
- *Fee guard:* failover only goes to relayers charging at most 10% more
  than the fee the user agreed to (`WithinFailover`); a standby whose fee
  went up since its quote is skipped. Anything more expensive needs a new
  quote and the user's OK.
- *Not retried:* 400 (bad proof, spent note) and 409 (note already in
  flight at that relayer), where a second relayer would only fail or race
  the first. A relayer that broadcast and then failed to answer is safe to
  retry: the nullifier stops a second spend, and the next relayer's
  off-chain check rejects it before any gas.
- *Privacy:* asking several relayers for quotes reveals only that someone
  is about to withdraw, which each relayer learns anyway at submission.
  Proofs go only to the relayer that submits (or, on failure, the next).
- *Credit:* Tornado Cash's relayer registry and client-side relayer
  selection; Railgun's broadcaster fallback.

### 6.5 Fees: at most 1% of a withdrawal in total, nothing on the way in
Deposits pay no fee to anyone (besides network gas), and private
transfers pay the protocol fee only on their relayer fee (see below).
A withdrawal pays:

| To | Rate on the onyx testnet vault | Set by | Cap |
|---|---|---|---|
| The project's treasury (protocol fee) | 0.25% | `speakeasy deploy -protocol-fee 0.25 -treasury g1…` (default 0) | 1%, in the realm code |
| The relayer | gas cost + 0.25% | `speakeasy relay -fee-percent 0.25` (the default) | clients refuse more than 1% plus a gas allowance |

On the testnet vault a withdrawal costs about 0.5% plus gas. The treasury
rate is fixed in each deployment and can never change there; a later
version (a new deployment) may set a higher treasury rate, up to the 1%
cap in the realm code.

- *Why on the way out only:* deposits grow the crowd everyone hides in, and
  private transfers are what make the vault worth holding, so neither is
  taxed. Users pay once, when value leaves.
- *Why at most 1% in total:* in line with what wallets charge just for a
  swap (for example 0.875%), and roughly twice RAILGUN's 0.5% round trip.
  There is no competing privacy tool on Gno. A cheaper deployment can always come
  later; a deployment's rate can never rise.
- *Why the relayer also takes a percentage:* at current GNOT prices a
  gas-based margin is a fraction of a cent per withdrawal. Nobody would run
  a relayer for that, and failover needs several. A private transfer's
  amount is hidden, so it pays the relayer gas only.
- *How:* no circuit change. The withdrawal amount is public and the proof
  fixes what leaves the realm. The realm splits it: the recipient gets the
  rest, the treasury its share (`fees.gno`, `protocolFee`). The relayer's
  share is part of the fee the proof already binds. Its gas part may lag
  the current price by up to a sixth (quotes drift), but the share is
  required on top.
- *Relayer fees pay it too (vault):* the audit found that a private
  transfer with a large relayer fee paid to one's own address would be a
  fee-free exit. The vault therefore takes the protocol fee from every
  relayer fee as well, and vault relayers quote fees grossed up so they
  still net their price. On a private transfer that is 0.25% of a ~0.1
  GNOT gas fee: under a thousandth of a GNOT. The fixed pool already caps
  the relayer fee inside the note.
- *Shown before confirming:* the app and CLI list relayer fee, protocol fee
  and what the recipient receives.
- *Legal note:* collecting fees from a privacy tool can make the collector
  look like its operator. The fee defaults to 0. On the onyx testnet the
  treasury is the owner's address; on mainnet it should be a multisig or
  an entity, set only after legal advice.

### 6.6 Optional timing mixing
`-mix-every 60s` holds requests and submits each round in random order
(at most 10 per round, at most 90 s).

- *Why:* the relayer's submission time otherwise matches the request time.
- *Credit:* mix-network batching (Chaum, 1981).

### 6.7 Private swaps through adapter realms
A user swaps between the GNOT vault and a token vault in one relayed
transaction: the vault pays an adapter realm, the adapter trades on an AMM
with a minimum output, and deposits exactly that minimum into the other
vault as a new note for the user.

- *Why an adapter realm, and not one transaction that withdraws, swaps
  and deposits:* that "unshield, act, reshield" pattern needs several
  realm calls chained by code, so that each step receives what the step
  before produced. On Gno only MsgRun (a script sent with the
  transaction) can do that, and MsgRun is limited to allowlisted
  addresses on onyx and on mainnet, so an ordinary user's transaction
  cannot contain one. The alternative, a transaction of separate MsgCall
  messages, cannot pass a result from one call to the next, and every
  call spends from the address that signed the transaction. In a relayed
  transaction that is the relayer, so the withdrawn coins would first
  have to land at a public address, which would then have to sign the
  swap and the deposit: the link the vault exists to hide. An adapter
  realm runs all three steps inside one MsgCall, with the terms fixed by
  the proof, and needs no MsgRun.
- *Binding:* the withdrawal's external data gains an optional `Call`
  field; the vault appends `sha256(call)` to the hash the proof commits
  to, only when it is set, so transactions without it hash as before. The circuit
  takes that hash as a public input: **no new circuit, no ceremony**.
- *Who can collect:* `TransactFor` is a withdrawal whose recipient must be
  the calling realm and whose call must be non-empty. The adapter re-checks
  that the call it received is the one it is executing. A relayer that
  changes the minimum, the direction, the re-shield or the surplus address
  breaks the proof (`z2_swap_tampered_min`); anyone else calling
  `TransactFor` with the proof is refused (`z3_swap_not_adapter`).
- *Re-shielding an unknown amount:* the user pre-proves a deposit of the
  minimum, with the label bound to the adapter (the depositor). Output
  above it goes to `surplusTo`, by default the relayer as a tip; the
  adapter keeps nothing. Rejected for now: a relayer-proved remainder note
  (more moving parts for a slippage-sized amount) and a "shield-in"
  circuit with the amount as a public input (needs a ceremony; the right
  answer later).
- *Fees:* the vault's protocol fee applies to the withdrawal as usual; the
  relayer charges `swap_fee` (gas for ~39M) plus its share. The user
  receives exactly the minimum, and the slippage margin above it (0.5% by
  default) goes to the relayer if the price holds. The app and CLI show it
  as a tip next to the fee, and check at submit that the minimum is not
  below the one the user saw. Measured on gnodev: 2 GNOT → 83.12 FOO quoted, 82.29 FOO re-shielded at 1% slippage,
  0.22 GNOT relayer fee, ~39 to 43M gas.
- *Privacy:* the anonymity set is the source vault. The re-shield deposit
  is labeled by the adapter, so in a vault with an association-set
  provider its label says "adapter output", not the user; whether a
  provider approves adapter outputs is policy.
- *Gno constraints:* no dynamic dispatch, so each adapter imports its
  vaults and AMM statically; the reference adapter and AMM are test realms
  (GNOT and foo20).

## 7. Trusted setup

### 7.1 Phase 1 from Perpetual Powers of Tau; phase 2 multi party
- *Why:* phase 1 reuses the public ceremony with hundreds of contributors
  (2^19 for our largest circuit, Insert). Phase 2 is per circuit; as long
  as one contributor discards their randomness, no one can forge proofs.
  Contributions are checked by the coordinator and anyone can re-verify the
  transcript. A future drand round, announced in advance, seals it.
- *Rejected:* a single party setup (the dev keys; whoever ran it could forge
  proofs).
- *Credit:* Bowe, Gabizon, Miers (2017) MPC; Perpetual Powers of Tau
  (Ethereum community); drand (League of Entropy); Zcash's Sapling MPC.

### 7.2 Contribute from a browser or the command line
- *Why:* more independent contributors means more confidence; a browser
  page lowers the bar (about 8 minutes per contribution at full size), the
  CLI is faster (about 24 s) and can run offline.

### 7.3 A testnet ceremony now; the real ceremony after the audit
For the onyx testnet vault (Gnome Tavern, December 2026) a multi party
ceremony was held on 2026-12-02: 3 contributors, each on their own
device, built on the Perpetual Powers of Tau phase 1 and sealed with
drand quicknet round 34484578. The keys are sound if any one contributor
discarded their secret. The transcript and keys are attached to the
`ceremony-2026-12-02` release and checked with `verify-transcript`.

- *Why a testnet ceremony at all:* the dev keys come from a single party
  setup (§7.1), so whoever made them could forge proofs. A public demo
  should run on keys nobody alone controls, even on testnet.
- *Why the real one waits:* any circuit change after a ceremony voids it,
  and the audit may change the circuits. Mainnet gets a new ceremony with
  a wider set of contributors after the audit.

---

## 8. Browser app

### 8.1 The account key comes from one Adena signature (no longer the default, see 8.1b)
Unlocking asks Adena to sign a fixed message naming the app, the vault and
the chain. The account key is SHA-512("speakeasy/v1/account" || signature)
reduced into the field (`shielded.AccountFromSignature`). The key is kept
in memory only, never in browser storage, so a reload or a new visit asks
to unlock again (Dec 2026: it used to sit in sessionStorage, where any
script on the page could read it).

- *Why:* nothing to back up and no password to forget. Connect the same
  Adena account anywhere and the balance comes back from the chain.
- *Guard:* Adena signs deterministically, but if a wallet ever returned a
  different signature, the user would see an empty balance and think the
  funds were gone. The app stores a short fingerprint of the key per
  address and refuses a key that does not match.
- *Network:* the signed message includes the chain id, so the key depends
  on the network. The app blocks unlocking while Adena is on another
  network and offers to add and switch to the right one.
- *Rejected:* a random key encrypted with a password (the first version,
  PBKDF2 with 600k iterations and AES-GCM): users had a backup to keep and
  a password to remember, and a lost backup meant lost funds.

### 8.2 Recovery key optional, for use without Adena (superseded by 8.1b)
The account menu shows the account's Secret Recovery Key on request. It
opens the same balance without Adena, for example in Tor Browser (§9.4),
where the relayer pays the gas.

- *Why:* the signature already recovers the account, so a forced backup
  step would only add friction. The key is a bearer secret, so the app says
  so wherever it shows it.

### 8.1b A random key is the default again (Dec 2026)
A new account is a random key made in the browser (`vaultAccount("")`).
The app shows its Secret Recovery Key (then called the backup key, see
8.1c) and opens the balance only after the user confirms they saved it. A
password is optional: with one, the key is kept on the device encrypted
(PBKDF2-SHA256, 600,000 rounds, AES-GCM bound to the vault and chain);
without one, the user pastes the key on each visit. The Adena signature unlock (8.1) stays as an option behind a warning.

- *Why:* the pre-deploy review found the signed message binds only public
  data (vault, chain, address), so any website can ask a user to sign the
  same text and derive their key. Wallets do not yet bind a signature to
  the site that requested it (proposed in gnolang/gno#6322). Railgun and
  the 0xbow Privacy Pools app give each account its own recovery secret
  for the same reason.
- *What 8.1 gave up is paid back in part:* the password is optional and
  the Secret Recovery Key is the only thing to keep, as with any wallet.
- *Revisit:* once Adena signs origin-bound data, the signature unlock can
  bind the site and be offered as the easy path again.

### 8.1c "Secret Recovery Key" and the MetaMask order (Dec 2026)
The key a user keeps is called the **Secret Recovery Key**, and the
password the **device password**. A new account follows MetaMask's order:
create a device password (or skip it and paste the key on each visit),
reveal the key from behind a blur, then type its last 6 characters back.
The unlock screen offers "Forgot password? Use your Secret Recovery Key",
and the account menu's "Reveal Secret Recovery Key" asks for the device
password first when one is saved.

- *Why:* "backup key" read like a spare copy, and the password step felt
  like the real safeguard, when the password only unlocks one browser and
  cannot be reset. MetaMask's names and order are what most users already
  know: the password is set up first, the recovery secret is the last and
  most important step, and the user proves they saved it.
- *Not changed:* the key format stays `speakeasy-key-v1-` hex, so it is a
  key, not a phrase of words. A word encoding may come later.

### 8.2a Activity history encrypted with the account key
This browser's own activity list (times, transaction hashes, recipients)
links deposits to withdrawals, so it is stored encrypted with AES-GCM under
a key derived from the account key. Without the account key it is
ciphertext.

### 8.3 Verifying-key digest checked before loading keys
- *Why:* a tampered key file would produce proofs the chain rejects, or
  worse, keys from another circuit. The realm publishes a digest; the app
  refuses mismatched keys.

### 8.4 Visual design: one card, like a swap
The app is one card with three tabs (Deposit, Send, Withdraw), the layout
people already know from swap interfaces, in a dark green and brass
"speakeasy" style. Every action opens a review with the fees and privacy
warnings, then a step list while the proof is made. A live vault feed
shows deposits, withdrawals and private transfers (amount hidden), and each
activity row opens "what the chain saw".

- *Why:* judges and users should understand it in seconds; the swap card
  is the most familiar shape in crypto, and the review step is where the
  privacy warnings get read.
- *Rejected:* the banking dashboard with a sidebar (the previous version):
  more screens to learn. The violet "glass" redesign (tried, dropped).

### 8.5 No third-party resources
- *Why:* every external script or font is a party that learns who uses the
  app, and can change the code.

### 8.6 Accessibility and phones
Every main screen and dialog passes axe-core's WCAG 2.1 A/AA and
best-practice rules (`tests/web/a11y.mjs`, part of the browser e2e).
Notifications are announced, fields are labeled, and the layout is
checked at phone width. Printed audit reports use a plain light layout.

- *Dropped with the redesign:* the light theme, the service worker and the
  install manifest. One theme is less to test; offline use does not help
  an app that needs the chain for everything.

### 8.7 Checksums on addresses and keys
`speakeasy1` addresses, Secret Recovery Keys (`speakeasy-key-v1-`) and
viewing keys (`speakeasy-view-v1-`) end in 4 bytes of SHA-256 over a tag,
the prefix and the content. Parsing refuses a mismatch with "this address has a typo".

- *Why:* a private send cannot be undone, and these strings are long hex.
  The app checks the address as you type and shows where it ends.
- *Rejected:* bech32 like `g1` addresses: the payloads are longer than
  bech32's error detection is designed for, and the strings are not meant
  to be read aloud.

### 8.8 A public activity ring in the vault
The vault keeps its last 32 transactions as "kind, height, time, amount"
(`Recent()`): deposits and withdrawals with their public amounts, private
transfers with none.

- *Why:* a live feed shows visitors the vault is in use, and tells them how
  big the crowd is, without any indexer. It only repeats what the chain
  already shows publicly.

### 8.9 Combine the two largest notes when a payment needs more
A transaction spends at most two notes. When the two largest cannot cover a
payment, the review offers to combine them first (`vault.MergeLargest`),
before any proof is made.

- *Why:* combining the two smallest (the original merge) tidies dust but can
  take many rounds for a large payment, each with a relayer fee. Combining
  the largest pair lets one more note count each time: the fewest steps.

### 8.10 The app refuses a node on the wrong chain
At start the app asks the node which chain it serves and stops if it is not
the configured one. Unlocking and signing are blocked while Adena is on
another network.

- *Why:* a key derived on the wrong network shows an empty balance, and a
  transaction for the wrong chain fails after the user has waited for a
  proof.

## 9. Network privacy (Tor)

### 9.1 Why it matters
Zero-knowledge proofs hide links on the chain, not on the internet. The
relayer sees the IP address that sends a withdrawal and its recipient; the
node sees the IP that syncs and queries. Tor hides the IP.

### 9.2 CLI: Tor on by default when talking to the outside world
`-tor auto` (default): if every endpoint is on this machine or the local
network, connect directly; otherwise use an explicit `-proxy`, else a Tor
already running (system daemon on 9050, Tor Browser on 9150,
`SPEAKEASY_TOR_SOCKS` for custom ports), else start the `tor` binary with a
private data directory next to the wallet. If no Tor can be found,
spending commands refuse (pass `-tor off` to go ahead) and read-only
commands warn and continue.

- *Why:* privacy should not depend on remembering a flag. Local development
  is unaffected. The only cost is a wait of up to a minute on Tor's first
  connection.
- *Rejected:* embedding Tor in the binary (C via cgo, or Arti, which is
  Rust): a large build dependency, and users would get Tor security updates
  from us instead of from their system. Refusing every command without Tor
  (too harsh for balance checks). Silently connecting directly (the
  failure users never notice).
- *Credit:* Wasabi Wallet, Samourai/Whirlpool and Feather, which route all
  traffic through Tor by default; Zcash's Tor support in zcashd.

### 9.3 Relayers and the web app as onion services
`speakeasy relay -onion DIR` and `speakeasy web -onion DIR` publish `.onion`
addresses; relayers advertise theirs in `/v1/info`. Onion traffic shares
one rate-limit budget, separate from clearnet clients.

- *Why:* an onion address is end-to-end inside Tor: no exit node sees the
  request. Tor connects from loopback, so per-IP limits would lump every
  onion user into one client; a separate budget keeps them usable, and
  `X-Forwarded-For` (which anyone can send through Tor) is ignored there.

### 9.4 Browser: onion auto-switch, one notice, a guide
Opened at its `.onion` address, the page switches to onion node and relayer
addresses from its config, with nothing to set. Elsewhere it shows one
notice before the first relayed transaction ("don't show again" is
offered), a header badge, and a Network privacy card with an optional
custom node.

- *Why:* a web page cannot bundle Tor; Tor Browser is the safe way. The
  notice teaches the split that keeps Adena out of Tor Browser: deposit in a
  normal browser with Adena (the deposit address is public anyway), then
  send or withdraw in Tor Browser, which needs only the Secret Recovery
  Key, because the relayer pays gas.
- *Rejected:* detecting Tor Browser by fingerprint (unreliable, and
  fingerprinting users is the opposite of the goal); in-browser Tor (not
  production-ready); installing Adena in Tor Browser (extensions make users
  more identifiable).
- *Credit:* Tornado Cash's guidance to use Tor or a fresh browser session;
  the Tor Project's onion services.

---

## 10. Audit before the demo (October 2026)
Five parallel reviews (realms; circuits and client crypto; relayer and
chain client; web app, WASM and CLI; the private swap end to end). No
critical or high finding on funds: no theft, double spend, lock or proof
forgery. Fixed: the vault relayer-fee protocol-fee bypass, the swap
minimum re-quoted at submit, the slippage tip shown as a cost, an
uncapped token-vault merge fee, vault switching mid-flow, the gas leg's
fee and linkability checks, a gnokey command built from chain data,
mixing-queue flooding with replayed spent proofs, swap nullifiers seen by
the node early in mixing mode, retries after a broadcast with unknown
outcome, `X-Forwarded-For` spoofing, an unbounded rate-limit map, node
queries before proof checks, error messages leaking internals, directory
listing in the web server, test-AMM overflow, coins or allowances left at
the adapter, and test gaps (token→GNOT swaps, tampered surplus,
`TransactFor` guards).

Found afterwards, while reviewing the demo's audit report: in a vault
without an association-set provider, a payment still carried the label
of the deposit that funded it, and labels map publicly to depositors, so
a payee (or their auditor) could see which public deposit paid them. The
circuit only checks labels in label mode, so the client now gives outputs
no label outside it (`txLabel`); no circuit change. In label mode the
label is required and the disclosure is the documented one (§5).

Fixed afterwards, at the owner's request (they had first been listed as
accepted):

- *Inserter reward front-running:* the Insert circuit now has the
  submitter's address as a public input, filled in by the realm from its
  caller, so a proof copied from the mempool is invalid for anyone else
  (`z12_insert_other_caller`). A circuit change: the development keys
  were regenerated; the real ceremony comes after the audit anyway.
- *Duplicate pool deposits:* the pool records every commitment
  (sorted shards, like nullifiers) and refuses one already deposited, so
  no deposit can be stranded (`z11_duplicate_deposit`). Entries are the
  raw 32 bytes (+3,200 ugnot of refundable storage per deposit); the 256
  shard objects are created at deploy, so the deployer pays their storage
  once (~700 bytes each) instead of the first depositors. Deploys are
  therefore simulated with a larger gas ceiling.
- *Proofs bound to one deployment:* the vault's external-data hash now
  starts with a domain tag, the vault's own address and the chain id, so
  a proof is invalid in any other vault or chain (`z6_vault_other_deployment`).
  No circuit change.
- *Viewing keys complete only for honest owners:* encryption is now
  proved in the circuit and the owner key binds the encryption key
  (§4.3), so a viewing key provably sees every note its account can spend
  (`TestVerifiableEncryption`).

Accepted, with reasons:

| Finding | Severity | Why accepted (for now) |
|---|---|---|
| Spend cost grows with a nullifier shard an attacker fills with dummy-input transfers | Low | ~4,000 transactions put 8k entries in one shard and add ~9M gas (~0.009 GNOT) to 1/256 of spends; reaching a gas limit needs ~10^6 transactions. Revisit with many more, lazily allocated shards if seen. |
| Zero-value transfers churn the root history and fill the queue | Low | Costs gas per transaction, never funds; proofs are rebuilt against a newer root. A minimum transfer fee is the lever if abused. |
| A swap's re-shield label can be front-run (same nonce, attacker's own swap) | Low | Griefing only: the victim's swap reverts and is retried with a new nonce; the attacker pays the AMM fee and gas. Binding the nonce to the withdrawal's nullifiers is the fix for a production adapter. |
| Relayers pay gas when a swap or batch reverts after simulation | Low | Same as any relayed transaction; relayers rate-limit and price the risk. |

## 11. Not doing (for now), and why

| Idea | Status | Why not now |
|---|---|---|
| Waku peer-to-peer relayer network (as Railgun uses) | Backlog | Solves relayer discovery more than IP privacy (the first peer still sees your IP); needs a large network to be private; its spam protection registers members on another chain; replaces the relayer interface. Worth it once several independent relayers exist, ideally over Tor. |
| Network-level privacy in the chain (Monero's Dandelion++) | Not possible | Requires a chain change (§1.1). |
| Front end served from the chain (gnoweb + fingerprint registry) | Backlog | Removes hosting risk, but needs a loader and key-fingerprint registry; onion hosting covers most of the risk first. |
| Token vaults and private swaps on the testnet | After the hackathon | Built and tested on a local chain in the realms, the CLI and the relayer (token deposits, swaps; §4.7, §6.7). The web app shows the GNOT vault only. Not deployed on onyx: each token vault is a new realm with its own deploy statement and checks, and swaps need an adapter for an exchange that trades the token there. |
| PLONK / universal setup | Rejected | No native verifier support; larger proofs (§2.1). |
| Mandatory compliance screening | Rejected | A gatekeeper over everyone's funds; association sets give compliance without one (§5.1). |
| Any operator or "auditor" master key | Rejected | A backdoor. Disclosure is the owner's choice, via viewing keys (§4.2). |
| Onion address and decentralized hosting for the app | Before mainnet | §12.5. |
| Moving off BN254 to BLS12-381 | Before mainnet | Needs BLS12-381 in Gno's standard library (§13.2). |
| A post-quantum vault (STARK proofs, ML-KEM notes) | Paused | Built and run on stock Gno; about 2.33B gas per transaction and 19 minutes to prove (§13.3). Needs a built-in STARK checker. |

---

## 12. Deployment and hosting (December 2026)

### 12.1 The onyx deployment: the vault only, at a versioned path
The vault went live on the onyx testnet on 2026-12-03 at
`gno.land/r/g19m3rt0ahcfe9j75jnjyyk5p2uqfkd55n8vqsml/speakeasy/v0` (tx
`de954d0a…1e6c`, height 1,588,222), with the 0.25% protocol fee (§6.5) and
the testnet ceremony keys (§7.3). The fixed pools are not deployed; the
relayer runs with `-no-pool`. The realm has no owner, no admin and no
upgrade key.

- *Why `v0`:* realms are immutable, so a fix is a new deployment. A
  version element (`/speakeasy/v0`, then `/speakeasy/v1`) keeps every
  deployment at its own permanent address, and gno names the package after
  the element before it (`speakeasy`). Funds in an old vault stay
  withdrawable there.
- *Why the vault only:* the app works with the vault, which covers what
  the pools offer (deposits and withdrawals) plus any amount and private
  transfers, in one anonymity set. Deploying the pools as well would split
  a small testnet crowd, and each extra realm needs its own deploy
  statement, checks and testing, which the hackathon deadline did not
  leave time for. They stay in the code.
- *Why no owner:* nobody, the deployer included, can pause it, change its
  fee or move funds. Anything else is a key that can be stolen or coerced.
- *How it was approved:* a plain-language statement of what the realm does,
  and the exact text it shows on chain, word for word, were approved
  before the deploy. Every deployed file was then compared with the
  planned one, along with the creator, the fee, the treasury and both
  verifying key digests, and a 1 GNOT deposit and relayed withdrawal were
  run on onyx.

### 12.2 Hosting: the app on Cloudflare Pages, the relayer on our server
The app is static files on Cloudflare Pages at `usespeakeasy.app`. The
relayer runs in its own container on our server at
`relay.usespeakeasy.app`, behind Cloudflare, which hides the server's IP
address. The server's web proxy (Caddy) keeps no access log, refuses
connections that do not come through Cloudflare, and passes each user's
IP address to the relayer only for its per-IP rate limit.

- *Why:* the app is plain files, and a static host serves them from many
  places for free with nothing of ours to keep running. The relayer must
  be a long-running program holding a funded key, so it needs a server;
  its own container keeps it apart from everything else on that server.
- *Who sees IP addresses:* the host of the page, the node and the relayer
  see the visitor's IP address, whoever hosts them. The app and the README
  say so, and point to Tor Browser and to running the app yourself (§9).
- *Rejected:* Netlify, chosen at first because it deploys from GitHub on
  its own. Pages does the same (§12.4), and any host sees visitor IPs, so
  switching changes nothing for privacy. Hosting the app on our server:
  one less service, but the server would carry all the traffic and be the
  only thing between users and the app.
- *Next:* an onion address and decentralized hosting (§12.5).

### 12.3 Builds anyone can check
Every build of the app lists the SHA-256 of each file it serves in
`SHA256SUMS`, and `scripts/verify-app.sh` downloads each file from the
live site and compares it. The prover is built with `-trimpath` and no
version-control stamp, so the same Go version (recorded in `build.txt`)
gives the same bytes. Files over Pages' 25 MiB limit (the prover and the
largest proving keys) are split into parts, and the browser checks every
prover and key file against its hash before using it, and the keys
against the verifying key digest on chain (§8.3).

- *Why:* a hosted app can be changed under its users. Published hashes
  and a reproducible build let anyone confirm that the site serves the
  code in the repository.
- *Credit:* Tornado Cash's reproducible, content-addressed frontend.

### 12.4 Automatic deploys: previews on every push, live on a tag
A GitHub Actions workflow builds the app on every push and posts a preview
link. Only a version tag (`v1.0.0`) goes live at `usespeakeasy.app`, and
the build's `SHA256SUMS` and `build.txt` are attached to that tag's
release as `app-SHA256SUMS` and `app-build.txt`.

- *Why:* changes reach the site without manual uploads, and every live
  version matches a published list of hashes, so §12.3 can be checked
  against any release.
- *Rejected:* going live on every push to `main`: the live site would
  change between releases, and no published hash list would match it.

### 12.5 Before mainnet: an onion address and decentralized hosting
Being explored before a mainnet deployment:

- *An onion address for the hosted app,* so Tor Browser users reach it
  without leaving the Tor network. The app and relayer already run as
  onion services (§9.3); this is about hosting one permanently.
- *IPFS:* the same static build added to IPFS gets a content address that
  is the hash of the whole site, so the address itself proves the content
  and no single host can take it down. A DNSLink record on
  `usespeakeasy.app` (or a realm on chain that records the current
  address) gives it a readable name. People reaching it through a public
  gateway still show their IP address to the gateway; only those running
  their own IPFS node avoid that.
- *The front end served from the chain* (gnoweb with a fingerprint
  registry, §11).

Why not yet: none of these is needed for a testnet demo, and each needs
hosting or pinning that has to be kept up. The app already works as plain
static files with relative paths, which is all IPFS needs.

---

## 13. The BN254 warning and the post-quantum path (December 2026)

### 13.1 The warning, and what it means for Speakeasy
On 2026-12-06 the Ethereum Foundation advised treating BN254 as insecure,
including against classical attackers, and asked Tornado Cash users to
withdraw over the following weeks. It named no attack, cost or security
level, and recommended no replacement curve. A day earlier Jae Kwon wrote
that wallet keys on gno.land are recoverable from their seed phrase if a
curve breaks, and that only validators need to act (gnolang/gno#6575).

That covers signing keys, not proof systems. For Speakeasy:

- *A BN254 break* would let an attacker forge a Groth16 proof and drain
  the vault. The vault has no owner and no pause (§12.1), so nobody could
  stop it, and a forged withdrawal cannot be told apart from a real one.
- *Spending authority survives:* everything that spends derives from the
  Secret Recovery Key `sk` through hashes, and Groth16 proofs reveal
  nothing about the witness even if the curve breaks.
- *Privacy of past notes does not:* `E = e·G` on Baby Jubjub is public in
  each address, so a break of that curve, or a quantum computer, yields
  the viewing key `e` and every note ever sent to it. It does not yield
  `sk`.
- *Accounts unlocked with Adena* (§8.1) inherit secp256k1: whoever breaks
  the wallet key can make the signature and derive `sk`. Accounts made
  from a random key do not.
- *At risk today:* onyx testnet GNOT, which has no value.

Decision: keep the onyx vault as it is (it cannot change, and anyone can
withdraw at any time), say so plainly in the app, README and SECURITY.md,
and do not deploy on mainnet on BN254.

### 13.2 BLS12-381, being asked of the gno core team
Gno's standard library offers `crypto/bn254` (G1Add, G1Mul, PairingCheck)
and no other pairing curve. We are asking the core team to add BLS12-381
with the same interface; gnark-crypto, already a dependency, supports it,
and we offer to write it.

- *What changes for Speakeasy:* the circuits move to BLS12-381 (Poseidon
  over its scalar field, Jubjub in place of Baby Jubjub), and a new
  ceremony and vault follow. The realms' logic, the relayer and the app
  carry over. Proof checks cost somewhat more gas, in the same range.
- *Why this curve:* Ethereum's consensus, Zcash and Filecoin rely on it,
  and the Foundation's warning says Ethereum L1 is not at risk.
- *What it does not fix:* it is still an elliptic curve, so a quantum
  computer, or a general new attack on curves, would break it too.

### 13.3 A post-quantum vault, measured and paused
To see whether stock Gno can host a vault with no curve at all, we built
one on a research branch: RISC Zero STARK proofs checked in plain Gno
with the native `sha256`, and notes encrypted with ML-KEM-768 and
ChaCha20-Poly1305. On a local stock Gno v1.8.1 chain with a 3B gas block
limit it ran a 10 GNOT deposit, a private send through a relayer, the
recipient's note recovery, and a withdrawal, and rejected altered
ciphertexts, commitments, relayer signatures, replays and payouts.

| Measured | Result |
|---|---:|
| Gas per deposit, send or withdrawal | about 2.33B (77.6% of a block) |
| Proof size | about 223 KB |
| Proving a send (Apple M4) | about 19 minutes |
| Tree membership alone (Plonky3) | 1.44B gas, 12 ms to prove |
| Today's BN254 deposit, for comparison | about 18M gas |

- *Why paused:* one private payment per block, about 3.3 GNOT in fees on
  that chain, and a proof no phone or browser could make. A hosted prover
  would cost money every month and would see each user's private details.
- *What it shows:* proving time comes mostly from the general purpose
  zkVM (a handwritten circuit proved membership in 12 ms), but gas is the
  wall: hashing and field arithmetic in the interpreter cost over a
  billion gas even for membership alone. A post-quantum pool on gno.land
  needs a built-in STARK checker, or cheaper built-in pieces for one.
- *Revisit:* when a design can both verify affordably in a Gno realm and
  prove on an ordinary device.

The method and every measurement are in [post-quantum.md](post-quantum.md).

---

## References

- E. Ben-Sasson et al., "Zerocash: Decentralized Anonymous Payments from
  Bitcoin," IEEE S&P 2014.
- D. Hopwood et al., Zcash Protocol Specification (Sapling).
- A. Pertsev, R. Semenov, R. Storm, Tornado Cash (2019), and Tornado Nova.
- V. Buterin, J. Illum, M. Nadler, F. Schär, A. Soleimani, "Blockchain
  Privacy and Regulatory Compliance: Towards a Practical Equilibrium" (2023);
  0xbow, Privacy Pools.
- J. Groth, "On the Size of Pairing-based Non-interactive Arguments,"
  EUROCRYPT 2016.
- L. Grassi et al., "Poseidon: A New Hash Function for Zero-Knowledge Proof
  Systems," USENIX Security 2021; L. Grassi, D. Khovratovich,
  M. Schofnegger, "Poseidon2," AFRICACRYPT 2023.
- S. Bowe, A. Gabizon, I. Miers, "Scalable Multi-party Computation for
  zk-SNARK Parameters in the Random Beacon Model" (2017).
- Perpetual Powers of Tau (Ethereum community); drand (League of Entropy).
- Consensys gnark and gnark-crypto (Apache-2.0).
- D. Chaum, "Untraceable Electronic Mail, Return Addresses, and Digital
  Pseudonyms," CACM 1981.
- The Tor Project; Wasabi Wallet; Feather Wallet; Samourai Whirlpool;
  Railgun and Waku; Monero's Dandelion++ (G. Fanti et al., 2018).
- Gno.land, GnoVM and the Adena wallet.
