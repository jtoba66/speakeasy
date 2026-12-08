# A post-quantum Speakeasy on stock Gno

Research notes, December 2026.

Speakeasy checks Groth16 proofs on BN254 and encrypts notes on Baby
Jubjub. Both are elliptic curves. On 2026-12-06 the Ethereum Foundation
advised treating BN254 as insecure, and a quantum computer would break
every curve in use today. Before asking anything of the chain, we wanted
to know whether stock Gno can already hold a private vault that uses no
elliptic curve at all.

It can. We built one, and on a local Gno v1.8.1 chain it took a deposit,
a private payment through a relayer and a withdrawal, all checked by
hash based proofs in plain Gno code. It is also far too expensive to
launch. This note records how we built it, what each piece costs, and
what gno.land would need for a post-quantum privacy pool to be practical.

## Results at a glance

| | Today (BN254) | Post-quantum vault |
|---|---:|---:|
| Proof system | Groth16 | RISC Zero STARK |
| Trusted setup | per circuit ceremony | none |
| Proof size | about 200 bytes | about 223 KB |
| Gas per deposit, send or withdrawal | about 18M | about 2.33B |
| Share of a 3B gas block | under 1% | 77.6% |
| Proving a private send | seconds, in the browser | about 19 minutes, Apple M4 |
| Note encryption | Baby Jubjub | ML-KEM-768 and ChaCha20-Poly1305 |

## The question

Gno's standard library has `crypto/sha256`, `crypto/merkle`, `keccak256`
and `chacha20` as native functions, and `crypto/bn254` as its only pairing
curve. A STARK is checked with hashes and arithmetic, never with a curve,
so in principle a realm can verify one with what is already there. The
open question was cost: nobody had run a STARK verifier on Gno.

Every measurement below ran on stock Gno v1.8.1 (commit `8107b128`), on
disposable local chains with a 3 billion gas block limit, using signed
transactions from throwaway accounts. Proving ran on an Apple M4.

## Step 1: what costs gas in Gno

We first measured the building blocks a verifier needs.

| Workload | Gas |
|---|---:|
| One depth 20 Merkle opening with native SHA-256 | about 0.39M |
| 128 such openings | 50.2M |
| 512 KB of transaction payload | 24.9M |
| One Poseidon2 permutation written in Gno | 6.9M |
| 128 Poseidon2 permutations written in Gno | 620M |
| A reference STARK (MiMC, 230 KB proof, not private) | 447M |

Native SHA-256 costs about 19,000 gas per hash. Poseidon2, the hash most
STARKs use inside their circuits, costs about 4.8 million gas per
permutation in bulk when written in Gno, even over RISC Zero's 31 bit
field, because the interpreter charges for every field operation. Moving large proofs is cheap. Hashing in Gno code is not.
That one gap shapes everything that follows.

## Step 2: private membership with a handwritten circuit

The core of any spend is proving that a note sits in the tree without
saying which one. We wrote that statement as a custom AIR in Plonky3
0.5.2: a 32 level Poseidon2 Merkle path, with hiding FRI and SHA-256 for
the proof's own commitments, so Gno can check those with its native hash.
The verifier realm fixes the trace width, domains, openings, FRI schedule
and encoding, and compiles the circuit's program in as constants.

| Measured | Result |
|---|---:|
| Proof size | 289,752 bytes |
| Gas, first version | 2,177,592,629 |
| Gas, optimized | 1,442,253,780 |
| Proving time | 12.28 ms |

The optimization keeps query rows in Montgomery form, which removes
repeated conversions while hashing, and computes both trace dot products
in one loop. That cut gas by a third. The realm rejected a wrong root, an
altered FRI Merkle sibling, a non canonical field element and a truncated
proof, then accepted an honest proof again.

Proving in 12 ms shows that a handwritten circuit is fast. But membership
alone already uses half a block, before ownership, nullifiers, value
balance or note delivery.

## Step 3: a complete private send in a zkVM

To cover every rule of a payment without writing each one as an AIR, we
proved the spend inside RISC Zero 3.1.0 and checked its succinct receipt
in Gno. The guest program checks, for two notes in and two notes out:

- ownership of both inputs
- both Merkle paths
- nullifier derivation
- value conservation
- the recipient and change commitments
- delivery of each output to its recipient with ML-KEM-768 and
  ChaCha20-Poly1305

The guest ran 6,472,778 cycles in 7 segments. Proving took about 18.5
minutes; the native Rust verifier checks the receipt in 3.7 ms.

Checking it in Gno took one change to the proof format. The upstream
recursion wrapper commits with raw, unpadded SHA-256 compressions, which
Gno has no native function for. Its 5,661 compressions exhausted a whole
block, and the full hash workload measured 9.17 billion gas over six
transactions. We proved the same spend with domain separated, padded
SHA-256 for the outer commitments, keeping the upstream Fiat-Shamir
transcript, so Gno can use its native `sha256.Sum256`. That commitment
workload fell to 149M gas.

| Measured | Result |
|---|---:|
| Full verifier transaction | 2,313,581,113 gas |
| Gas left in a 3B block | 686,418,887 |
| Proof size | 222,668 bytes |
| Outer wrapper proving step | 8.26 s |

The Gno verifier checks the fixed recursion program, the pinned guest
image's claim of successful execution, every STARK opening, the
constraint equation and FRI. It rejected a changed public journal, an
altered final Merkle opening and a truncated proof; Rust also rejected
the proof against a different guest image.

## Step 4: a working vault

We then built a vault realm around that verifier, with a second guest
program covering deposits, sends and withdrawals. The realm recomputes
the proof's public journal from the actual signer, payout account, known
root, fee, commitments and ciphertexts. It records nullifiers, pays fees
and withdrawals, and appends commitments to its tree with native
SHA-256. A test relayer forwards each finished proof over HTTP.

The run deposited 10 GNOT, sent a private payment through the relayer,
recovered the recipient's 4.5 GNOT note from the chain with the
recipient's ML-KEM key, and withdrew 0.5 GNOT to a fresh address. At the
end the realm held five notes and three spent nullifiers, and the vault's
real balance and its liabilities both stood at 2.5 GNOT.

| Transaction | Gas | Proving (Apple M4) |
|---|---:|---:|
| Deploy the vault | 222,627,072 | |
| Deposit | 2,328,554,928 | about 37 minutes |
| Private send through the relayer | 2,328,803,022 | about 19 minutes |
| Withdrawal through the relayer | 2,329,134,121 | about 33 minutes |

The deposit and withdrawal proofs ran in parallel, which slowed both; the
send ran alone with four threads. Once a proof was ready, each signed
transaction was submitted and included within about two seconds.

The vault rejected an altered ciphertext, a changed output commitment,
the wrong relayer signature, a replay and a redirected payout, and each
rejection left its state unchanged.

## Post-quantum notes cost less to scan

Every wallet finds its notes by trying to decrypt each new one. With
ML-KEM, that trial is faster than with today's Baby Jubjub encryption:

| Trial decryption of a note | ML-KEM-768 | Baby Jubjub |
|---|---:|---:|
| Native Go | 88 µs | 220 µs |
| WebAssembly | 110 µs | 692 µs |

An ML-KEM note is 1,144 bytes. Because the guest proves each ciphertext
is addressed to its recipient, a viewing key would still see every note
its account can spend, as it does today. Post-quantum note encryption is
the one piece we could adopt with no change to the proof system.

## What we learned

1. **A curve free vault is possible on gno.land today.** Every rule of
   a private payment was checked on chain with only Gno's native hashes,
   with no chain change and no trusted setup.
2. **Gas is the wall.** A private payment fills 77.6% of a block, so the
   chain could carry one per block, at about 3.3 GNOT in fees on the test
   chain. Most of the cost is hashing and field arithmetic in the
   interpreter.
3. **Proving time comes from the zkVM, not from STARKs.** The general
   purpose zkVM took 19 minutes for a send; a handwritten circuit proved
   membership in 12 ms. A custom spend circuit should prove in seconds.
4. **A hosted prover is not an answer.** It would cost money every month
   and would see each user's private details. A launch candidate must
   prove on the user's own device.

## Decision

We paused the post-quantum rewrite and kept Groth16 for the testnet. We
will reopen it when a design can both verify affordably in a Gno realm
and prove on an ordinary device. The first test then is one complete
send, recording proving time, peak memory, gas, fee and note recovery,
with every ownership, conservation, nullifier and delivery check kept and
the private witness never leaving the device.

## What gno.land would need

- **Near term, BLS12-381** in the standard library, mirroring
  `crypto/bn254`. Speakeasy moves its circuits to it and runs a new
  ceremony. It answers the BN254 warning but not a quantum computer.
- **Long term, a built in STARK verifier,** or cheaper native pieces for
  one: arithmetic over a small STARK field and a native Poseidon2. Native
  SHA-256 already runs about 250 times cheaper than Poseidon2 written in
  Gno, and the same gap separates today's 2.33B gas from an affordable
  private payment.

This fits the gno.land view that security should rest on hashes: a
privacy pool built this way needs no trusted setup, and every proof it
accepts rests on hash functions alone.

## Limits

- Fees above come from a local chain, not onyx or mainnet pricing.
- The verifiers are research ports and have not been audited. The
  concrete post-quantum soundness of the padded SHA-256 outer layer still
  needs review.
- The vault proofs were prepared ahead of each transaction; no wallet or
  browser integration was built.
- The research code, scripts and fixtures are kept in a separate private
  branch and are available on request.
