---
title: "Speakeasy: a privacy layer for Gno.land"
subtitle: Private balances, payments and swaps as ordinary realms, with verifiable viewing keys
author: The Speakeasy project
date: December 2026
version: Version 0.9, draft for the Gno community
---

## Abstract

Gno.land publishes every transaction: who paid whom, how much, and when.
Realm logic needs that; the people using the realms do not. An employer
who pays salaries in GNOT publishes the payroll, and a trader's address
publishes the trader's history.

Speakeasy adds a private balance to Gno.land with no change to the
chain or the wallet. It consists of realms, a browser app, a command-line
tool and a relayer service, all of which anyone can run. A user deposits
GNOT from the Adena wallet into a shielded vault (the command-line tool
also handles GRC20 tokens). Inside
the vault, users pay each other with the amount, the sender and the
recipient hidden, and withdraw any amount to a fresh address that nothing
on chain links to the deposit. A private swap trades between two vaults
through a public exchange without tying the trade to the user.

The user's device makes the proofs (Groth16 over BN254 [5]), and the realm
verifies them in plain Gno code with the BN254 functions Gno.land ships
today. The realms hash nothing and hold no secret; they check proofs and
keep lists. A transaction with two inputs and two outputs verifies in 17
to 18 million gas on a local chain (a 1 GNOT deposit on the onyx testnet
used 19 million), around 0.02 GNOT at 1 ugnot per 1,000 gas.

Three properties distinguish Speakeasy from the designs it borrows
from. It needs no chain change and no wallet change. Its viewing keys are
verifiable: an account can hand an auditor a read-only key that sees its
full history and cannot spend, and because the transaction proof covers
each note's encryption, the owner cannot hide notes from that auditor. And
it offers compliance without a backdoor: a deployer may attach an
association-set provider in the Privacy Pools model [4], while no operator,
provider or developer holds a key that can see or move a user's funds. We
know of no other privacy layer on Gno.land, and of no deployed shielded
system with verifiable viewing keys.

> **Status.** Speakeasy is a working prototype. It runs end to end on a
> local Gno.land chain: users make proofs in the browser and independent
> relayers submit the transactions, and the vault is live on the onyx
> testnet. No outside firm has audited it, its proving keys come from a
> testnet ceremony of three contributors, and its proofs use BN254, which
> the Ethereum Foundation now advises treating as insecure. This paper
> does not describe a system ready for real funds. Section 10 lists the
> steps between here and there.
>
> The source code is at github.com/speakeasy-gno/speakeasy and the app at
> usespeakeasy.app.

## 1. What a user sees

The web app offers the GNOT vault: deposit, private payment, withdrawal
and the audit report. The figures in this section come from the app on a
local test chain (section 8).

**Private wallet.** The user creates a shielded account in the browser. The
app reveals their Secret Recovery Key and makes them confirm it first;
that one key restores everything. They deposit any amount from Adena.
The deposit is public, like any transaction. From then on the balance is private (Figure 1, left).

**Private payments.** To pay someone, the user needs the recipient's
`speakeasy1…` address. The payment goes through a relayer. On chain it
appears as a vault transaction with two encrypted outputs; the amount, the
payer and the payee stay hidden. The relayer's fee is the one public
number (Figure 1, right).

![Left: the deposit form, with a 2 GNOT deposit in the vault activity below. Right: paying a speakeasy address; the app caught a mistyped address by its checksum.](figures/f01-balance.png "figures/f02-send.png")

**Withdrawals to fresh addresses.** The user withdraws any amount to a new
`g1…` address. A relayer submits the transaction and pays the gas, so the
fresh address needs nothing from an account linked to the user. Before the
user confirms, the app shows the relayer fee, the protocol fee and what the
recipient gets, and warns when the withdrawal would be linkable: the same
amount as one of the user's deposits, a deposit made minutes ago, an
unusual amount, a small crowd (Figure 2, left). The user's device then
makes the proof, which takes a few seconds, and the relayer submits it
(Figure 2, right).

![Left: reviewing a 0.5 GNOT withdrawal from a vault with a 0.25% protocol fee, with its fees and two warnings. Right: the fresh address received 0.49875 GNOT without signing anything.](figures/f03-withdraw.png "figures/f04-done.png")

**Audit reports.** The owner can export a viewing key. Whoever holds it
opens an audit report in the app with no account of their own: each
transaction, totals and balance, as a table, CSV or PDF. The key cannot
spend (Figure 3).

![The audit report. An auditor holding only the viewing key gets the same rows; the browser test checks that they match.](figures/f05-audit.png)

**Network privacy.** Proofs hide links on the chain, not on the internet.
The command-line tool routes through Tor [11] by default when it talks to
a remote node or relayer. Relayers and the web app can publish `.onion`
addresses; opened in Tor Browser at its onion address, the app switches to
them on its own.

The app passes automated WCAG 2.1 AA checks and is laid out for phones as
well as desktops (Figure 4).

![The app on a desktop and on a phone.](figures/f06-desktop.png "figures/f07-phone.png")

**Beyond the app.** The realms, the command-line tool and the relayer do
more than the web app shows today. Any GRC20 token can have its own vault,
and a token withdrawal can bring GNOT for gas to the same fresh address. A
private swap trades between two vaults through a public exchange (section
6). Fixed pools of 1, 10 and 100 GNOT in the Tornado Cash style [3] give
each note the same size, and several pool notes can be withdrawn in one
transaction (section 5). The full test run of section 8 covers each of
these on a local chain. None of them is deployed on the onyx testnet yet.

## 2. Why this is hard on Gno.land, and the one rule that makes it work

Privacy pools on Ethereum (Tornado Cash and its successors) keep a Merkle
tree of note commitments on chain. The contract hashes each deposit up the
tree itself. Ethereum can afford that because it has cheap hash precompiles
and years of gas work behind them.

Gno.land has neither. We measured on the mainnet standard library: one
Poseidon2 hash [6] in pure Gno costs about 28.7 million gas, and a
Merkle path of 20 levels about 1.29 billion, against a block limit of 3
billion. No realm can hash a tree at that price.

Gno.land does ship `crypto/bn254`: the BN254 curve operations, on the same
interface as Ethereum's EIP-196/197 precompiles. A Groth16 verifier needs
those operations and nothing else.

So the rule is: **the realm never hashes.** Each change to the tree and
each spend arrives with a proof. The realm verifies the proof and updates
its lists (Table 1).

*Table 1. What each realm entry point proves and checks.*

| Step | Who proves | What the realm checks |
|---|---|---|
| Deposit (pool) | nobody | the coins arrived; it queues the note's commitment |
| Insert | anyone (relayers do it) | one proof that up to 32 queued commitments were appended to the tree, taking the root from the old value to the new |
| Transact (vault) | the note owner | the root is recent; the two nullifiers are unused; the public amount and the external-data hash, which the realm computes itself; the proof; then it queues the outputs and pays out |
| Withdraw (pool) | the note owner | the root is recent; the nullifier is unused; the proof; it pays out |

The realm builds the Insert proof's public inputs from its own queue, so
the inserter chooses nothing. Two inserters racing do no harm: the loser's
proof is stale and the realm rejects it. Pool deposits never touch the
tree, so they need no proof, cost about 7.6 million gas, and cannot
collide. A vault deposit is a Transact with coins attached.

Measured gas drove the rest of the engineering. On Gno.land a transaction
pays for the objects it touches, far more than for compute: each stored
object it reads costs about 59 thousand gas, each write about 24 thousand,
and each byte it adds costs 100 ugnot of storage deposit. So the realms
compile verifying keys in as constants, hold byte strings as `string`
(stored inline) rather than `[]byte` (an object each), keep recent roots in
one fixed array, and store nullifiers and commitments in 256 pre-allocated
sorted shards searched by binary search, which stops an attacker from
inflating a query's cost by filling a shard.

## 3. The vault: notes, keys and transactions

The vault follows the Zcash Sapling note model [1, 2] as Tornado Nova
adapted it [3].

**Notes.** A note is `(amount, owner key, blinding, label)`. The tree stores
its commitment, a Poseidon2 hash of those four values, and nothing else.
Spending a note publishes its nullifier, a hash of the commitment, its
position and the owner's nullifier key. Each note has one nullifier, and
its owner alone can compute it.

**Keys.** One spending key `sk` yields:

- `ak = H(sk, AkTag)`, the authorization key;
- `nk = H(sk, NkTag)`, the nullifier key;
- `e = H(sk, EncTag)`, the decryption scalar, with public key `E = e·G` on
  Baby Jubjub (a curve inside BN254's scalar field, so the circuit works on
  it without emulation);
- the owner key `pk = H(H(ak, nk), H(E.x, E.y))`.

A `speakeasy1…` address carries `H(ak, nk)` and the compressed `E`: what a
payer needs and no more. The Secret Recovery Key is `sk`; it restores
each vault, each token and each pool note.

**Transactions.** A vault transaction spends two notes and creates two (a
payment and change, or a zero-value padding note). The Transact circuit
(41,170 constraints) proves that:

1. the prover owns each input and it sits in the tree under the public root
   (a zero-amount dummy input skips the tree check);
2. the nullifiers are correct and distinct;
3. each amount is below 2^64, and `in₀ + in₁ + publicAmount = out₀ + out₁`;
4. each output's commitment matches its contents, and the prover encrypted
   it (section 4) to the key its owner key commits to;
5. a hash of the external data is bound into the proof.

The realm computes `publicAmount` itself from the public deposit or
withdrawal amount and the relayer fee, so the prover cannot choose it. A
deposit has a positive public amount and coins attached; a private payment
has a public amount of zero and a relayer fee; a withdrawal has a negative
public amount paid to the recipient.

**External data.** The prover hashes the recipient, relayer, amounts, fee
and the two encrypted outputs, with a domain tag, the vault's own address
and the chain id, into one public input that the realm recomputes. A
relayer or front-runner cannot change where the money goes, what the fee
is, or what the recipient will decrypt, and a proof is valid in one vault on
one chain.

**Finding notes without a server.** Each output's 160-byte encrypted note
goes into a public, append-only log. A wallet pages through the log and
tries its key on each entry. There is no indexer and no mailbox server that
learns who receives what. Output *i* in the log is leaf *i* in the tree, so
wallets match by position.

**Spent status without leaking ownership.** Spent nullifiers go into a
public log too. A wallet downloads the whole log and checks on the user's
device. If it asked the node "is this note spent?" right before relaying,
even by shard, the node could match the question to the transaction that
follows.

**Capacity.** The tree holds 2^20 notes. Once it is full the vault drains:
the realm still accepts a withdrawal whose outputs are both the public zero
note, so funds cannot be locked in, and a deployer can open a new vault.

## 4. Verifiable viewing keys

A viewing key is `(ak, nk, e)`. It finds each incoming note, reads amounts,
computes nullifiers, and so sees the account's full history and balance. It
cannot spend, because spending proves knowledge of `sk`.

Zcash has had full viewing keys for years. The gap, in Zcash as in Tornado
Nova, is that the sender encrypts the note off chain, and nothing forces
them to encrypt it to the right key. An owner paying themselves could
encrypt a note to a key their auditor does not hold, and the auditor would
see a balance that is too low. Viewing keys there are complete for an honest
owner and incomplete for a dishonest one.

Speakeasy proves the encryption inside the transaction, in the manner
of MACI's in-circuit encryption [9]:

- for each output the prover picks a random `r`, computes `R = r·G` and
  `S = r·E` for the recipient's `E`, derives `k = H(S.x, S.y)`, and masks
  the amount, blinding and label with `H(k, 1)`, `H(k, 2)`, `H(k, 3)`;
- the five resulting field elements (`R` and the three masked values) are
  public inputs, and the circuit recomputes them from the note it commits
  to;
- the owner key commits to `E`, and spending a note recomputes `E` from
  `sk`, so a note encrypted to any other key is a note nobody can spend.

So a viewing key can read each note its account can ever spend. The
commitment authenticates the plaintext, so the scheme needs no separate
MAC. The cost is real: the circuit grew from 22,578 to 41,170 constraints,
the proving key from 8.9 to 15.2 MB (development keys made by one party), and proving from about 0.29 s to
0.43 s on four cores (0.93 s to 1.46 s on one). We think an audit claim
that holds against a dishonest owner is worth that.

A viewing key still cannot see the other side of a payment or tell a
withdrawal from a merge, and the chain stores no times. The report states
these limits.

## 5. Fixed pools, batching and inserters

The fixed pools are the simplest model: a note of 1 (or 10, or 100) GNOT, a
9,206-constraint Withdraw circuit, and an anonymity set of each deposit of
that size. Pool notes derive from the same account key as the vault, so one
Secret Recovery Key covers them too.

Deposits queue; anyone inserts. The Insert circuit (279,869 constraints,
the one proof the browser never makes) appends up to 32 queued commitments
in one transaction of about 12 million gas, about 0.0004 GNOT per deposit
when full. Relayers run an inserter loop. A deployment may pay inserters a
small per-deposit reward, which also puts a price on each slot an attacker
might fill. The inserter's address is a public input the realm fills from
its caller, so a proof copied from the mempool is worthless to anyone else.

Withdrawals batch: up to 8 notes in one transaction, each to its own
address. Three notes in one transaction cost 21.0 million gas against 12.4
million for one, about 44% less per note. With timing mixing on [10], a relayer
holds requests for a round, submits the round in random order, and can put
different users' withdrawals into one transaction.

The pools are not deployed on the onyx testnet. Before they are, their
Withdraw proof must also bind the pool's address and the chain id, as the
vault's Transact proof already does; that is a circuit change and a new
phase 2 of the ceremony.

## 6. Private swaps and other apps

A shielded balance that can only be withdrawn is half a wallet. We asked
whether a user could *use* other Gno apps from the vault with the app and
the chain learning nothing about which deposit funded them. For a useful
class of apps the answer is yes, with one small adapter realm per app and
no new circuit.

A private swap is one relayed transaction:

1. the vault pays the adapter realm (a `TransactFor` withdrawal that the
   named adapter alone can collect);
2. the adapter trades on the exchange with a minimum output;
3. it deposits that minimum, no more, into the other vault as a new note for
   the user, who pre-proved it. Output above the minimum tips the relayer;
   the adapter keeps nothing.

The withdrawal's external data gains a hash of the call, so the proof binds
the adapter, the direction, the minimum and the re-shield deposit. A relayer
that changes any of them breaks the proof, and the realm refuses anyone
else who presents it. The trade is public; the anonymity set is the source
vault. RAILGUN's RelayAdapt and Aztec Connect work the same way [8]. On Gno
a realm cannot dispatch dynamically, so each adapter imports its vaults and
exchange at compile time. The reference adapter and exchange are test
realms; an adapter for a real DEX follows the same pattern.

## 7. Relayers, fees and costs

**Relayers.** A fresh address has no GNOT for gas, and paying gas from a
known address would link it. A relayer submits the transaction, pays the
gas, and takes a fee that the proof binds, so it cannot raise it. Relayers
verify proofs off chain before touching the chain and rate limit per
client. A relayer cannot redirect funds, change the fee or forge anything;
at worst it refuses, and the user can self-relay from a fresh funded
address. Clients list several relayers, use the cheapest, and fail over to
the next (re-proving for it) if one is down.

**Fees.** Deposits pay the network's gas and nothing else. Value pays once,
when it leaves (Table 2).

*Table 2. Fees on a withdrawal or swap.*

| To | Rate | Cap |
|---|---|---|
| The project's treasury (protocol fee) | 0.25% on the onyx vault | 1%, in the realm code; default 0; a deployment's rate cannot rise |
| The relayer | gas cost + 0.25% | clients refuse more than 1% plus a gas allowance |

The vault takes the protocol fee from relayer fees too, so a large fee to
one's own relayer is no fee-free exit. On a private payment that comes to
the protocol rate on a fee of about a tenth of a GNOT.

**Measured costs.** Table 3 gives the gas of each transaction in the
full test run of section 8, on a local gnodev chain, priced at 1 ugnot
per 1,000 gas. On the onyx testnet a 1 GNOT vault deposit used 18.95
million gas.

*Table 3. Gas per transaction, measured on a local chain.*

| Transaction | Gas | At 1 ugnot / 1,000 gas |
|---|---|---|
| Vault deposit, payment or withdrawal (GNOT) | 16.9 to 18.1 M | about 0.018 GNOT |
| The same in a token vault | 17.8 to 24.6 M | 0.018 to 0.025 GNOT |
| Private swap (withdrawal, trade, re-shield) | 46.4 M | 0.046 GNOT |
| Pool deposit | about 7.6 M | 0.0076 GNOT |
| Pool withdrawal | 12.4 M | 0.012 GNOT |
| Pool batch withdrawal (3 notes) | 21.0 M | 0.021 GNOT |
| Insert, up to 32 notes | 11.6 to 12.2 M per batch | 0.012 GNOT |

Storage costs 100 ugnot per byte as a refundable deposit and, in the vault,
outweighs gas: a vault transaction adds about 760 bytes. Relayers price
from the current gas price plus 50% and the storage deposit plus 10%. The
onyx relayer quotes about 0.11 GNOT for a vault payment or withdrawal,
plus 0.25% of the amount.

Proving in the browser takes seconds. The app downloads the Transact
proving key once (44.6 MB from the testnet ceremony, plus a 3.5 MB
constraint system), checks it against the verifying key on chain, and
caches it.

All gas figures use Gno.land's draft gas schedule for `crypto/bn254`.
Upstream marks those rows "draft", so a recalibration could change the
numbers. It would not change the design.

## 8. Running it

**On the onyx testnet.** The vault went live on 2026-12-03 (height
1,588,222), with the ceremony keys and a 0.25% protocol fee, at:

    gno.land/r/g19m3rt0ahcfe9j75jnjyyk5p2uqfkd55n8vqsml/speakeasy/v0

It
has no owner, no admin and no upgrade key. The fixed pools and token vaults
are not deployed there. A smoke test the same day deposited 1 GNOT and
withdrew 0.5 GNOT through a relayer to a fresh address, which received
0.49875 GNOT. The web app at usespeakeasy.app is a reproducible build:
each release publishes the SHA-256 of every file it serves, and anyone can
fetch the live site and compare it byte for byte.

**On a local chain.** A script in the repository builds everything from
source, starts a local gnodev chain, deploys the realms, and drives each
feature through the command-line tool and real relayers, checking every
balance as it goes. Table 4 lists what its run of 2026-12-08 checked; every
step passed. A separate browser test drives the web app with a test signer
in place of Adena; the figures in section 1 come from it.

*Table 4. What the full test run checks.*

| Feature | What the run did |
|---|---|
| Fixed pools | deposits, batched inserts, a relayed withdrawal to a fresh address, three notes withdrawn in one transaction, pool notes recovered from the Secret Recovery Key alone |
| Vault | a deposit, a private payment and a relayed withdrawal |
| Viewing keys | an audit report built from the viewing key alone |
| Association sets | an approved note withdrawn and an excluded one refused, in the pool and the vault; payments in label mode; ragequit returning an excluded deposit to its depositor only |
| Fees | the protocol fee on withdrawals and on relayer fees, the relayer's gas plus 0.25%, and the 1% cap enforced at deploy |
| Relayers | failover (the first refuses, the second re-proves and pays), health checks, metrics, an alert when its balance runs low, and a clean shutdown |
| Tor | the node and the relayer reached only through a SOCKS proxy |
| Tokens | a FOO pool; a FOO vault with a deposit, a private payment, a relayed withdrawal and an audit; 5 FOO and 0.5 GNOT withdrawn to the same fresh address |
| Private swap | 2 GNOT from the vault traded on a test exchange and 82.7092 FOO shielded again, in one transaction |

## 9. Security

### 9.1 What is hidden, and from whom

**Hidden on chain:** who paid whom inside the vault, the amounts of private
payments, account balances, and which deposit funded a withdrawal or swap.

**Public on chain:** that a deposit, a withdrawal or a swap happened, their
public amounts and addresses, the relayer and its fee, and the timing of
all of it.

**Who we defend against:**

- *Anyone reading the chain.* They see the public facts above and nothing
  else. A withdrawal could have come from any deposit in the vault.
- *Relayers.* A relayer sees the recipient and the client's IP address
  (unless the client uses Tor). It cannot steal, redirect, change the fee
  or forge: the proof binds all of that. It can refuse to serve; another
  relayer, or the user's own fresh address, serves instead.
- *Nodes.* A wallet asks a node nothing that depends on which notes it
  holds; it downloads the full logs.
- *An owner trying to deceive their own auditor.* The proof covers the
  encryption, so a viewing key is complete (section 4).
- *A provider, operator or developer.* None of them holds a key that sees
  or moves a user's funds. An association-set provider can refuse its own
  path and nothing else, and if it goes silent for about a week the pool
  falls back to no provider.

**What the user must do for privacy to hold:** wait between deposit and
withdrawal; avoid amounts that match a single deposit; use fresh addresses;
use Tor (the CLI does by default; the app shows how). The app and CLI warn
in each of these cases. Privacy grows with the crowd, and a vault on a
testnet is a small one.

**Trust assumptions:** the Groth16 trusted setup (the current keys come
from a multi party ceremony [7] with 3 contributors on testnet, sound if
any one of them discarded their randomness); the soundness of Groth16, of
BN254 (which the Ethereum Foundation now advises treating as insecure,
limitation 8), and of Poseidon2 at the parameters its authors recommend;
and gnark [12], the library that proves and generates the verifying keys,
with the on-chain verifier checked against it byte for byte. The realm
checks that each public input is canonical (below the field order);
without that check a nullifier and its field-wrapped twin would both
verify.

### 9.2 Reviews so far

Eight internal review passes covered the realms, the circuits and client
cryptography, the verifier, the relayer, the ceremony tooling, the clients
and the web app. The largest was four parallel reviews of the whole
codebase; the latest came before the onyx deploy in December 2026. None
found a way to create money, double-spend or steal. We fixed what they
found, except the accepted items in 9.3. No outside firm has audited the
code yet; Appendix A is the brief for one.

### 9.3 Known limitations

We would rather list these ourselves.

1. **No external audit yet.** All reviews so far are internal. An
   independent audit of the circuits, verifier and realms comes before any
   deployment with real funds.
2. **A small testnet ceremony.** The current keys come from a multi party
   ceremony with 3 contributors, each on their own device. It is enough for
   a testnet, but a mainnet deployment needs a ceremony with a wide, public
   set of contributors (section 10). That one runs after the audit, because
   a circuit change after the ceremony would void it.
3. **Gas figures are draft.** Upstream marks Gno.land's `crypto/bn254` gas
   prices "draft". Costs may change; correctness does not.
4. **Small crowd at launch.** Privacy is as large as the anonymity set. The
   first users should wait longer between deposit and withdrawal, and the
   app tells them so.
5. **Edges are public.** Deposit and withdrawal amounts, addresses and
   times are visible, and an observer can link a withdrawal to a deposit
   that matches it by amount and timing. Any pool on a public chain has this
   edge; the warnings exist for it.
6. **Metadata.** Nodes and relayers see IP addresses unless the client uses
   Tor. A clearnet visitor who dismisses the notice is visible to the
   relayer; an adversary watching both ends of Tor can correlate traffic; a
   deposit made with Adena shows the depositor's IP to Adena's node (the
   deposit address is public in any case).
7. **Label mode discloses the funding deposit to the payee.** In a vault
   with an association-set provider, a payment carries its deposit's label,
   so the recipient learns which public deposit funded it. Outside label
   mode (the default) notes carry no label. The app says so.
8. **BN254.** Proofs use the only pairing curve Gno offers. On 2026-12-06
   the Ethereum Foundation advised treating it as insecure, even against
   classical attackers, without naming an attack. A break would allow
   forged proofs, which could drain the vault; it would not let anyone
   spend without `sk`. A break of Baby Jubjub, or a quantum computer, could
   reveal past notes through the public `E`. Mainnet waits for a stronger
   curve (section 10).
9. **Accepted issues of low severity,** none touching funds:
    - *Shard growth.* An attacker can grow one nullifier shard with
      dummy-input transfers; about 4,000 transactions add about 0.009 GNOT
      of gas to 1 in 256 spends. Reaching a gas limit would take around a
      million transactions. We will revisit with more, lazily allocated
      shards if it happens.
    - *Zero-value churn.* Zero-value transfers can fill the insert queue or
      rotate the 64 root history, so proofs in flight retry. The attacker
      pays gas and storage on each transaction; a minimum fee is the lever
      if this is abused.
    - *Swap griefing.* An attacker can front-run a swap's re-shield label
      with the same nonce; the victim's swap reverts and retries with a new
      nonce, and the attacker pays the exchange fee and gas. Binding the
      nonce to the withdrawal's nullifiers is the fix for a production
      adapter.
    - *Relayer gas on reverts.* A relayer pays gas when a batch or swap
      reverts after simulation, as with any relayed transaction; relayers
      rate limit and price the risk.
10. **Secrets on disk.** The CLI wallet file holds keys in plain text
    (mode 0600), and signing keys come from the environment. The browser
    keeps the key only if the user sets a device password, encrypted under
    it (PBKDF2-SHA256, 600k iterations, AES-GCM). Clearing site data
    removes that copy; the Secret Recovery Key restores the account.

## 10. The road to mainnet

In order:

1. **A stronger proof curve.** On 2026-12-06 the Ethereum Foundation
   advised treating BN254 as insecure, naming no attack (9.3). We are
   asking the gno core team to add BLS12-381 alongside `crypto/bn254`; the circuits
   then move to it before the audit and the ceremony, which must use the
   final circuits. A built-in STARK checker would be the post-quantum
   path: a STARK vault we ran on stock Gno used about 2.33 billion gas per
   transaction and took about 19 minutes to prove.
2. **Independent audit** of the circuits, the verifier, the realms and the
   client cryptography, pinned to one commit, with the circuits frozen.
   Appendix A is the brief.
3. **Mainnet ceremony.** Phase 1 imports the Perpetual Powers of Tau
   (hundreds of contributors; 2^19 covers our largest circuit). Phase 2 is
   per circuit and multi party [7]: if one contributor discards their
   randomness, nobody can forge proofs. The coordinator and the browser and
   terminal contribution apps ran the testnet ceremony on 2026-12-02: a
   browser contribution takes about 8 minutes, the terminal app about 24
   seconds, and 100 contributors take under a day. A drand round announced
   in advance seals the result. The mainnet ceremony uses the same tools
   with a public call for contributors.
4. **Mainnet**, after a longer public testnet run, under a registered
   namespace, with a deposit
   cap for a staged rollout, several independent relayers, and the proving
   keys served from a CDN or bundled with the app.
5. **Adapters for real exchanges**, and the nonce binding noted in 9.3.

We are not building some things on purpose (Table 5).

*Table 5. What we are not building, and why.*

| Idea | Why not |
|---|---|
| An operator or "auditor" master key | A backdoor. Disclosure is the owner's choice, through viewing keys. |
| Mandatory compliance screening | A gatekeeper over everyone's funds. Association sets give compliance without one. |
| PLONK or another universal setup | No native verifier on Gno.land, and larger proofs. |
| STARK proofs, for now | Proofs of 220 to 290 KB, and our verifiers in Gno used half to three quarters of a block. Not until Gno can check them natively (step 1). |
| A peer to peer relayer network (Waku, as RAILGUN uses) | It solves relayer discovery more than IP privacy, needs a large network to be private, and replaces the relayer interface. Worth it once several independent relayers exist. |
| Privacy at the network level, in the chain (Dandelion++) | It needs a chain change. |

## 11. Related work and credits

Speakeasy stands on published work and open source. Zerocash and Zcash
Sapling [1, 2] gave it the note and nullifier model, the key hierarchy,
full viewing keys and in-band encrypted notes. Tornado Cash and Tornado
Nova [3] gave it the contract-on-an-existing-chain model, relayers, the
two in, two out join split and the external-data hash. Privacy Pools [4] gave it
association sets and deposit labels. RAILGUN's RelayAdapt and Aztec
Connect [8] showed how to use public apps through adapters without linking
the user; MACI and Aztec [9] showed how to prove encryption in circuit.
The cryptography is Groth16 [5], Poseidon2 [6], and the multi party setup
of Bowe, Gabizon and Miers [7] over the Perpetual Powers of Tau; the
timing mixer follows Chaum [10]. gnark and gnark-crypto [12] provide the
circuits, the prover and the ceremony primitives; Gno.land, the GnoVM, its
`crypto/bn254` natives and the Adena wallet [13] are the platform; the Tor
Project [11], and the defaults of Wasabi, Samourai and Feather wallets,
shaped the network-privacy design.

Appendix B lists the main alternatives we turned down.

## References

1. E. Ben-Sasson, A. Chiesa, C. Garman, M. Green, I. Miers, E. Tromer and
   M. Virza. *Zerocash: Decentralized Anonymous Payments from Bitcoin.*
   IEEE Symposium on Security and Privacy, 2014.
2. D. Hopwood, S. Bowe, T. Hornby and N. Wilcox. *Zcash Protocol
   Specification*, Sapling. Electric Coin Company.
3. A. Pertsev, R. Semenov and R. Storm. *Tornado Cash Privacy Solution*,
   2019; and *Tornado Cash Nova*.
4. V. Buterin, J. Illum, M. Nadler, F. Schär and A. Soleimani. *Blockchain
   Privacy and Regulatory Compliance: Towards a Practical Equilibrium*,
   2023; and 0xbow, *Privacy Pools*.
5. J. Groth. *On the Size of Pairing-based Non-interactive Arguments.*
   EUROCRYPT 2016.
6. L. Grassi, D. Khovratovich, C. Rechberger, A. Roy and M. Schofnegger.
   *Poseidon: A New Hash Function for Zero-Knowledge Proof Systems.* USENIX
   Security 2021; L. Grassi, D. Khovratovich and M. Schofnegger.
   *Poseidon2: A Faster Version of the Poseidon Hash Function.* AFRICACRYPT
   2023.
7. S. Bowe, A. Gabizon and I. Miers. *Scalable Multi-party Computation for
   zk-SNARK Parameters in the Random Beacon Model*, 2017; the Perpetual
   Powers of Tau (Ethereum community); drand (League of Entropy).
8. RAILGUN, *RelayAdapt* and broadcaster fallback; Aztec, *Aztec Connect*.
9. MACI (Minimal Anti-Collusion Infrastructure), Ethereum Foundation
   Privacy and Scaling Explorations; Aztec Network, constrained note
   delivery.
10. D. Chaum. *Untraceable Electronic Mail, Return Addresses, and Digital
    Pseudonyms.* Communications of the ACM, 1981.
11. The Tor Project, *Tor* and onion services.
12. Consensys, *gnark* and *gnark-crypto* (Apache-2.0).
13. Gno.land, the GnoVM and the Adena wallet.

## Appendix A. Protocol specification

This is the brief for an outside audit. `H(a, b)` is gnark's Poseidon2
compression on BN254 (width 2, with feed-forward), `r` is the BN254
scalar field order, and every value is a field element unless noted. The
domain tags are `NullifierTag = 0x6e756c6c`, `NkTag = 0x6e6b`,
`AkTag = 0x616b` and `EncTag = 0x656e63`. `G` is the Baby Jubjub base
point.

**Merkle tree.** Depth 20, leaf `i` at index `i`, empty leaves
`Zero(0) = 0` and `Zero(l+1) = H(Zero(l), Zero(l))`, each node
`H(left, right)`.

**Insert (pools and vault).** Public inputs: `oldRoot, newRoot, start,
leaves[32]`. The proof shows that writing the nonzero prefix of `leaves`
into the empty slots from `start` of the tree with root `oldRoot` gives
`newRoot`, with each slot index range-checked to 20 bits. The realm builds
`oldRoot`, `start` and `leaves` from its own state and queue; the prover
chooses only `newRoot`.

**Withdraw (fixed pools).** A note is `(nullifier, secret)` with commitment
`cm = H(nullifier, secret)` and nullifier hash `nh = H(nullifier,
NullifierTag)`. Public inputs: `root, nh, recipient, relayer, fee,
assocRoot`, with addresses as `sha256(bech32)` with the top byte cleared.
The proof shows `cm` is in the tree at `root` and in the association tree
at `assocRoot` (20-level paths, indices range-checked) and binds
`recipient, relayer, fee`. Without an active provider the realm requires
`assocRoot == root`.

**Transact (vault).** Keys: `ak = H(sk, AkTag)`, `nk = H(sk, NkTag)`,
`e = H(sk, EncTag)`, `E = e·G`, owner `pk = H(H(ak, nk), H(E.x, E.y))`. A
note is `(amount, pk, blinding, label)` with
`cm = H(H(amount, pk), H(blinding, label))` and nullifier
`nf = H(H(cm, index), nk)`. Public inputs, in order: `root, publicAmount,
extDataHash, nf[2], outCm[2], depositLabel, labelMode, assocRoot,
outCipher[2][5]`. For inputs `i` and outputs `j` the circuit enforces:

1. `amount_i` and `outAmount_j` are below 2^64.
2. `nf_i` is computed from `sk_i` as above, and `nf_0 ≠ nf_1`.
3. `amount_i · (merkleRoot(cm_i) − root) = 0`, so a dummy input of amount
   0 skips the tree check.
4. `amount_i · assocRoot · (assocRoot(label_i) − assocRoot) = 0`.
5. `labelMode` is boolean, and `labelMode · depositLabel · amount_i = 0`.
6. `labelMode · amount_0 · amount_1 · (label_0 − label_1) = 0`.
7. With `want` the deposit label if there is one, else the label of the
   first nonzero input, `labelMode · outAmount_j · (outLabel_j − want) = 0`.
8. `outCm_j` is computed from its preimage, with the recipient's `E_j` on
   the curve and `pk_j = H(inner_j, H(E_j.x, E_j.y))`.
9. `outCipher_j` encrypts output `j` to `E_j`: with an ephemeral `r_j`,
   `R = r_j·G`, `S = r_j·E_j`, `k = H(S.x, S.y)`, and
   `outCipher_j = (R.x, R.y, amount + H(k, 1), blinding + H(k, 2),
   label + H(k, 3))`.
10. `amount_0 + amount_1 + publicAmount = outAmount_0 + outAmount_1`.
11. `extDataHash` is bound into a constraint.

The realm computes `publicAmount = extAmount − fee mod r`; `extDataHash` as
the SHA-256 of the recipient, relayer, both amounts and both encrypted
outputs, with the top byte cleared; `depositLabel = sha256(depositor,
nonce)` for deposits and 0 otherwise; and `labelMode` as whether a provider
is set. While a provider is active it requires `assocRoot` to be a recent
published root for any transaction that withdraws or pays a fee.

**Invariants to check.**

1. *No inflation:* the vault or a pool never pays out more than was
   deposited, and its accounted balance equals the sum of unspent notes.
2. *No double spend:* each note spends once.
3. *Binding:* a proof cannot be replayed with another recipient, relayer,
   fee, amount, ciphertext, label or association root.
4. *Association sets:* with an active provider, no value derived from an
   unapproved deposit leaves the vault, by withdrawal or fee, whatever path
   it took inside. Without a provider, behavior is as if the option did not
   exist.
5. *Liveness:* funds can always leave: a full tree drains, a silent provider
   times out, and roots survive concurrent inserts (64 are kept).
6. *Viewing keys* see everything, cannot spend, and cannot be forged for an
   address.
7. *Privacy:* nothing on chain or in client to node traffic links a
   withdrawal or payment to its deposit beyond what the user's own public
   actions reveal.
8. *Verifier:* it accepts exactly the proofs gnark accepts for the
   verifying key, and rejects non-canonical public inputs and malformed
   points.

**Questions for an auditor.**

1. Is the Transact label logic sound against every way of moving value
   between labels, including zero-value notes and dummy inputs?
2. Are gnark's default Poseidon2 parameters, used as a 2-to-1 compression,
   appropriate for commitments and nullifiers?
3. Is the Gno verifier's byte layout and canonicality checking complete?
4. Are the realm's checks-before-effects and coin accounting airtight,
   including MsgRun and calls from other realms?
5. Is the phase 1 import's consistency check, plus the published file hash,
   enough to trust an imported Powers of Tau?

## Appendix B. Alternatives considered

| Choice | What we turned down | Why |
|---|---|---|
| Groth16 over BN254 | PLONK or Halo2; STARKs | The chain verifies BN254 pairings natively, and a Groth16 proof is 256 bytes and verifies in about 2.4 million gas. PLONK and Halo2 have larger proofs and no native verifier; STARK proofs run to hundreds of KB. The cost is a trusted setup per circuit. |
| The realm never hashes | Merkle updates on chain, as Tornado Cash does on Ethereum | One Poseidon2 hash in pure Gno costs about 28.7 million gas, so a 20-level path would use about 1.29 billion (section 2). |
| Poseidon2 at its authors' parameters | SHA-256 in circuit, MiMC, the original Poseidon | SHA-256 costs tens of thousands of constraints per hash, MiMC needs more rounds, and the original Poseidon is slower. We kept to analyzed parameters rather than our own. |
| Two inputs, two outputs | More inputs per transaction; encrypted account balances | More inputs make every proof bigger; encrypted balances need homomorphic encryption and chain support. Larger payments merge notes first, which the app offers. |
| Fixed note sizes, one pool per size | Variable amounts in the pools | Identical notes give the cleanest anonymity set: every withdrawal could be any deposit of that size. Variable amounts are what the vault is for. |
| A fee only when value leaves, at most 1% in total | Fees on deposits or private payments | Deposits grow the crowd everyone hides in and private payments make the vault worth holding, so neither is charged. 1% is in line with what wallets charge for a swap and about twice RAILGUN's 0.5% round trip. A deployment's rate can never rise. |
| Tor by default in the command-line tool | Embedding Tor in the binary; refusing all commands without Tor | Embedding adds a large build dependency and would ship Tor updates from us rather than the user's system; refusing balance checks is too harsh. Spending commands refuse without Tor unless told otherwise. |

