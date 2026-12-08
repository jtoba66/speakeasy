# Audit guide

This is the starting point for an independent audit: what is in scope, what
each component must guarantee, the specifications to check the code
against, what is already known, and how to run everything. Pin the audit to
one commit and freeze the circuits for its duration. The current keys come
from a testnet ceremony; the mainnet ceremony runs only after the audit, on
the audited circuits.

## Scope

| Tier | Component | Files | Size (lines, non-test) |
|---|---|---|---|
| Critical | Circuits | `internal/circuits/circuits.go` (Insert, Withdraw, Merkle, Poseidon2 wiring), `internal/circuits/transact.go` | ~300 |
| Critical | Realms (contracts) | `realm/r/speakeasy/pool/*.gno`, `realm/r/speakeasy/vault/*.gno` (excluding `filetests/`, generated `vk.gno`) | ~1,840 |
| Critical | On-chain Groth16 verifier | `realm/r/speakeasy/*/verifier.gno` (BN254 natives, EIP-197 layout) | in the above |
| High | Off-chain crypto | `internal/merkle` (Poseidon2 tree), `internal/note`, `internal/shielded` (keys, viewing keys, note encryption, ext-data hash) | ~650 |
| High | Proving and verification | `internal/zk` (witness building, prechecks, key formats, VK digest, Gno key generation) | ~650 |
| High | Trusted setup | `internal/ceremony` (gnark mpcsetup wrapper, .ptau import and checks, coordinator) | ~1,200 |
| Medium | Wallet logic | `internal/vault` (scanning, note selection, transaction building), `internal/asp` | ~530 |
| Medium | Relayer | `internal/relay` (validation, fee guard, timing mixing, rate limiting) | ~800 |
| Low | Clients | `cmd/speakeasy`, `cmd/wasm`, `web/` (JS: UI, encrypted storage) | ~5,300 |

Dependencies of note: gnark v0.16.3 and gnark-crypto v0.21.0 (Groth16,
Poseidon2, Baby Jubjub, mpcsetup) and the gno.land BN254 natives
(`crypto/bn254`).

## Specifications

Notation: `H(a, b)` is gnark's Poseidon2 compression on BN254 (width 2,
with feed-forward), `r` the BN254 scalar field order, all values field
elements unless noted. Domain tags: `NullifierTag = 0x6e756c6c`,
`NkTag = 0x6e6b`, `AkTag = 0x616b`, `EncTag = 0x656e63`. `G` is the Baby
Jubjub base point (the twisted Edwards curve over BN254's scalar field).

### Merkle tree
Depth 20, leaves at index `i`, empty leaves `Zero(0) = 0`,
`Zero(l+1) = H(Zero(l), Zero(l))`, node `= H(left, right)`.

### Insert (both realms)
Public: `oldRoot, newRoot, start, leaves[32]`. Proves that writing
`leaves[0..n)` (the non-zero prefix; trailing zeros are padding) into empty
slots `start..start+n` of the tree with root `oldRoot` gives `newRoot`,
with every slot index range-checked to 20 bits. The realm builds `oldRoot`,
`start` and `leaves` from its own state and queue; the prover chooses only
`newRoot`.

### Withdraw (fixed pools)
Note `(nullifier, secret)`, commitment `cm = H(nullifier, secret)`,
nullifier hash `nh = H(nullifier, NullifierTag)`.
Public: `root, nh, recipient, relayer, fee, assocRoot` (addresses as
`sha256(bech32)` with the top byte cleared). Proves `cm` is in the tree at
`root` and in the association tree at `assocRoot` (both 20-level paths,
indices range-checked), and binds `recipient, relayer, fee` (each squared
into a constraint). The realm requires `assocRoot == root` without an
active provider.

### Transact (vault)
Keys: `ak = H(sk, AkTag)`, `nk = H(sk, NkTag)`, `e = H(sk, EncTag)`,
`E = e·G`, owner `pk = H(H(ak, nk), H(E.x, E.y))`.
Note `(amount, pk, blinding, label)`,
`cm = H(H(amount, pk), H(blinding, label))`,
nullifier `nf = H(H(cm, index), nk)`.
Public, in order: `root, publicAmount, extDataHash, nf[2], outCm[2],
depositLabel, labelMode, assocRoot, outCipher[2][5]`.
Constraints, for inputs `i` and outputs `j`:
1. `amount_i, outAmount_j < 2^64`.
2. `nf_i` computed from `sk_i` as above; `nf_0 != nf_1`.
3. `amount_i * (merkleRoot(cm_i) - root) == 0` (dummies, amount 0, skip).
4. `amount_i * assocRoot * (assocRoot(label_i) - assocRoot) == 0`.
5. `labelMode` is boolean; `labelMode * depositLabel * amount_i == 0`.
6. `labelMode * amount_0 * amount_1 * (label_0 - label_1) == 0`.
7. `want = depositLabel != 0 ? depositLabel : (amount_0 != 0 ? label_0 : label_1)`;
   `labelMode * outAmount_j * (outLabel_j - want) == 0`.
8. `outCm_j` computed from its preimage, with the recipient's `E_j` on the
   curve and `pk_j = H(inner_j, H(E_j.x, E_j.y))`.
9. `outCipher_j` encrypts output `j` to `E_j`: with ephemeral `r_j`,
   `R = r_j·G`, `S = r_j·E_j`, `k = H(S.x, S.y)`, and
   `outCipher_j = (R.x, R.y, amount + H(k, 1), blinding + H(k, 2),
   label + H(k, 3))`.
10. `sum(amount_i) + publicAmount == sum(outAmount_j)`.
11. `extDataHash` squared into a constraint.

The realm computes `publicAmount = extAmount - fee mod r`,
`extDataHash = sha256(recipient|0|relayer|0|be64(ext)|be64(fee)|enc0|enc1)`
with the top byte cleared, `depositLabel = sha256(depositor|nonce)` (top
byte cleared) for deposits and 0 otherwise, `labelMode = (ASP != "")`, and
requires `assocRoot` to be a recent published root for transactions with
`extAmount < 0 || fee > 0` while the provider is active, else 0.

## Invariants to check

1. **No inflation:** total value the vault (or a pool) pays out never
   exceeds what was deposited; `accounted` equals the sum of unspent notes.
2. **No double spend:** each note spends once (nullifier uniqueness in the
   realm; distinct nullifiers within a proof).
3. **Binding:** a proof cannot be replayed with another recipient, relayer,
   fee, amount, ciphertext, label or association root.
4. **Association sets:** with an active provider, no value derived from an
   unapproved deposit leaves the vault (withdrawal or fee), whatever path it
   took inside; without a provider, behavior is identical to no option.
5. **Liveness:** funds can always be withdrawn: a full tree drains, a
   silent provider times out, roots survive concurrent inserts (64 kept).
6. **Viewing keys** see everything and cannot spend; they cannot be forged
   for an address.
7. **Privacy:** nothing on chain or in client-node traffic links a
   withdrawal or transfer to its deposit beyond what the user's own public
   actions (amounts, timing, addresses) reveal.
8. **Verifier:** accepts exactly the proofs gnark accepts for the
   verifying key; rejects non-canonical public inputs and malformed points.

## Known issues and accepted risks

The findings of the internal reviews, with their fixes, are shared with
auditors directly. See also `docs/design.md` ("Threat model and known
limits").

Open, to fix before the component they affect is deployed:
- **Pool Withdraw is not bound to its deployment.** Its public inputs carry
  neither the pool address nor the chain id (the vault's Transact binds
  both). A proof replays only where its root is known, so this is not
  profitable today, and the same nullifier hash in two pools links the
  withdrawals. The fix is a circuit change and a new Withdraw phase 2. The
  pool is not deployed; the vault does not use Withdraw.
- **Batch relaying can be griefed.** A batch is all or nothing: a requester
  can withdraw their own note directly after the relayer's simulation and
  make the batch fail at the relayer's cost, one note cycle per try.

Accepted risks to re-evaluate:
- Proofs are checked on BN254, which the Ethereum Foundation advised on
  2026-12-06 treating as insecure, naming no attack. Mainnet waits for a
  stronger curve (`docs/decisions.md` §13).
- The Adena signature unlock (an option behind a warning; the default is a
  random key) can be phished: the signed message binds only public data, so
  any site can ask for the same signature. Wallets do not yet bind a
  signature to the requesting site (gnolang/gno#6322).
- The web app checks the prover against a hash served by the same site, so
  a compromised host could serve a different prover. Proving keys are
  checked against the verifying key on chain; the prover code is not.
- The testnet ceremony had 3 contributors, who are not identified, and its
  `plan.json` was not published outside the coordinator before it opened.
- Junk zero-value transactions can fill the vault tree (cost ~34k GNOT) or
  the insert queue, or rotate roots; mitigated by drain mode, not prevented.
- In label mode, a payment's recipient learns which deposit funded it.
- Coins sent to a realm outside a deposit go to the next depositor.
- Relayers see recipients and IP addresses (no on-chain consequence).
- Mainnet BN254 gas rows are marked draft upstream.

## Questions we would like answered

1. Is the Transact label logic sound against every way of moving value
   between labels (including zero-value notes and dummy inputs)?
2. Is the Poseidon2 parameterization (gnark defaults) and its use as a
   2-to-1 compression appropriate for commitments and nullifiers?
3. Is the Gno verifier's byte layout and canonicality checking complete?
4. Are the realm's checks-before-effects and coin accounting airtight,
   including MsgRun and realm-to-realm callers?
5. Is the .ptau import's consistency check, plus the published file hash,
   sufficient to trust an imported phase 1?

## Running everything

```sh
export GNOROOT=~/src/gno            # gnolang/gno at the commit in CI
make keys                            # ceremony proving keys, checked against SHA256SUMS
make test                            # Go tests + realm filetests
make e2e                             # local chain: pools, splits, inserter fee, ASP, vault, label mode, audit
make web e2e-web                     # browser: wallet and pools, proofs in the browser
scripts/ceremony-web.sh              # ceremony dry run through the coordinator
scripts/ceremony-rehearsal.sh        # full-size (2^19) ceremony rehearsal
```

Constraint-level attack tests live in `internal/zk/transact_test.go`
(`TestLabelModeConstraints`, `TestAssociationConstraints`,
`TestTransactRangeAndNullifier`, `TestTransactCircuitRejects`) and
`internal/zk/zk_test.go`; realm rejection tests are the `filetests/z*_filetest.gno`
files; relayer attack tests are in `internal/relay/*_test.go`.
