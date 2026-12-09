# Research: using other Gno apps privately

**Question.** Speakeasy hides who owns what inside its pools and vault.
Can a user also *use* other apps (swap on a DEX, pay a realm, mint, stake)
from their shielded balance, without the app or the chain learning which
deposit, and without a chain change?

**Short answer.** Yes, for a useful class of interactions, with one small
realm per integrated app (an *adapter*) and a vault upgrade that needs no
new circuit and no new ceremony. This began as a design study; the swap
adapter of section 5 has since been built (see its status note), and the
rest is still design. Section 7 is the recommendation.

---

## 1. What "private use" can and cannot mean

When a shielded user interacts with an app, three things could leak:

| What | Can it be hidden? |
|---|---|
| **Who**: which deposit or account funded the action | Yes. This is what the vault already hides, and it carries over. |
| **What**: the action and its amounts (swap 10 FOO for GNOT) | No, not with an existing app. The app runs on chain in the clear, so its inputs and outputs are public. |
| **Linking**: whether two actions are by the same person | Yes, if each action is funded from the vault and results return to it. |

So the goal is **unlinkable use**: the swap happens in public, but nobody
can tell which shielded user made it, or connect it to their other
activity. This is the model of RAILGUN's RelayAdapt and Aztec Connect
(section 3). Hiding the action itself needs apps built for privacy, such
as a shielded AMM (Penumbra's approach), which is out of scope.

## 2. What exists today (no new code)

**Withdraw to a fresh address, then use the app publicly.** The vault
withdraws to a fresh `g1` address through a relayer, and the user then
uses any app from it.

- *Works with:* every app, today.
- *Hides:* which deposit funded the fresh address.
- *Leaks:* everything the fresh address does afterwards is public and
  linked together.
- *Problems:*
  - The fresh address needs GNOT for gas, so a token-only withdrawal is
    stuck without a GNOT withdrawal too.
  - Proceeds stay public unless deposited back, and that deposit is
    linked to the fresh address.
- *Verdict:* fine for one-off payments. Weak for repeated use. The
  research below is about doing better.

**Paying a realm address directly.** A vault withdrawal's recipient can be
a realm's address. But in Gno a bank send to a realm runs no code (there
is no receive hook). A realm only learns about a payment when it is called
with coins attached (`OriginSend`) or when it compares its balance before
and after. So this only works for realms that credit by balance (like our
own pools), not for typical apps.

## 3. How others do it

**RAILGUN RelayAdapt (Ethereum).**
1. A relayer submits the user's proof and call data to an adapter
   contract.
2. The proof commits to the adapter and the call parameters.
3. The adapter unshields to itself, runs a sequence of calls (for
   example a Uniswap swap), and re-shields the results to the user, all
   in one transaction.

If any step fails, the whole transaction reverts. The user trusts the
adapter's code, not the relayer.

**Aztec Connect (Ethereum L2, retired).** Small "bridge contracts" (50 to
100 lines each) gave the rollup a two-in, two-out interface to one L1
protocol.
- Users' requests of the same type were batched.
- The bridge called the protocol once with the aggregate.
- Proceeds were split back into private notes.

Batching made it cheaper, and hid individual users inside the batch even
better.

**Penumbra / Namada.** Privacy-native chains: a shielded DEX with batch
auctions, and a multi-asset shielded pool. They need chain-level support,
which our "no chain change" rule excludes.

**What carries over.** An adapter per app, proofs that commit to the call,
one atomic transaction, results re-shielded, and optionally batching.

## 4. Gno facts that shape the design

These are from the local gno checkout (see the research notes in the
section 9 references).

1. **No calls by runtime path.** A realm cannot call "the realm at path
   X" chosen at runtime. Imports are static and type-checked at deploy.
   - Runtime dispatch only exists through *registered values*, such as
     the DAO proxy's swappable implementation or grc20reg's token
     registry.
   - A method on a value declared in another realm runs that realm's code
     with the *caller* still as the current realm. The docs warn this can
     inherit the caller's authority.
   - *Consequence:* the vault must not call adapters through a registry.
     Instead, each adapter imports the vault and the app, and calls both.
2. **Crossing calls name the caller.** When realm A calls
   `B.F(cross(cur), ...)`, B sees A as `cur.Previous()`. The vault can
   therefore check exactly which adapter is calling it.
3. **Transactions are atomic.** All messages of a transaction, and
   everything inside a message, succeed together or leave no state behind
   (fees are still paid). A panic crossing a realm boundary aborts the
   whole transaction.
4. **No receive hook.** Realm-to-realm payment is "send, then call", or
   for GRC20 "approve, then call" (the app pulls with `TransferFrom`).
   - Apps that verify payment with `OriginSend` only accept direct user
     calls.
   - Such apps cannot be used through an adapter without changes; the
     atomicswap and wugnot examples are like this.
5. **MsgRun runs as the signer.** A script's realm address *is* the
   signing account. A relayer running a script would therefore hold the
   user's funds mid-script, and nothing on chain would bind what it does
   with them. MsgRun is not a safe adapter for relayed use.
6. **Gas is not the limit.** The default block (and therefore transaction)
   gas limit is 3B.
   - Our vault transaction costs about 14M gas.
   - An adapter call (one spend proof, one app call, one deposit proof) is
     roughly 30 to 50M.
   - Our verifier already uses gno's native BN254 operations
     (`crypto/bn254`: G1 add/mul and the pairing check, about 1.8M gas for
     a Groth16 check at the current draft prices). Most of a transaction's
     gas is fixed overhead (signature, account, loading the realm: about
     7.8M) and storage, not proof checking.
7. **No DEX in the examples.** There is no AMM realm in
   `examples/gno.land` to integrate against today. GnoSwap is the obvious
   first target on mainnet.

## 5. Design: adapter realms

> **Status: built** for swaps (the vault's `Call` and `TransactFor`, a
> reference adapter `realm/r/speakeasytest/swap`, test AMM, relayer `/v1/vault/swap`,
> and `speakeasy vault swap`; the web app has no Swap action). Re-shielding uses
> option 1's floor; the surplus goes to the relayer as a tip rather than
> a relayer-proved remainder note. See decisions §6.7.

```
 user (browser)            relayer                   chain, one transaction
 ───────────────           ───────                   ──────────────────────────────────────────
 prove spend of notes  ─▶  submits adapter.Swap ─▶  adapter ── vault.TransactFor(cross) ─▶ vault
 with ExtData binding                                 │        (verifies proof, checks caller ==
 adapter + call data                                  │         adapter and call hash, pays adapter)
                                                      ├── dex.Swap(cross)  (public swap)
                                                      └── vault.Transact deposit (cross)
                                                           → new note for the user
```

### 5.1 Vault change (realm only)

- Add a field `Call` (bytes) to the external data whose hash the proof
  commits to: `ExtDataHash = sha256(recipient, relayer, ext, fee, enc0,
  enc1, sha256(call))`.
- The hash is computed by the realm and the client, and the circuit only
  takes it as a public input. So this needs **no new circuit and no new
  ceremony**, only a new vault version (realm and client).
- Add `TransactFor(cur, …, call []byte)`. It is a withdrawal whose
  recipient must be the calling realm (`cur.Previous().Address()`), and
  whose `call` must hash to the committed value.
- The user's proof therefore authorizes exactly "send X to adapter A to
  do D". A relayer can submit it but cannot change A, D, X or the fee.

### 5.2 Adapter (one per app, about 100 lines)

- It imports the vault(s) and the app.
- Example: `SwapExactIn(cur, proof…, call)`, where `call` encodes
  `{tokenIn, tokenOut, amountIn, minOut, deadline, reshield}`.
- Steps:
  1. Call `vault.TransactFor`, receiving `amountIn` of `tokenIn`.
  2. Approve the DEX and swap with `minOut`. If the swap returns less,
     the transaction reverts.
  3. Re-shield the output into the vault (or the token vault for
     `tokenOut`) as a note for the user.
- Adapters are immutable and hold nothing between transactions. Anything
  left over at the end makes the transaction revert.

### 5.3 Re-shielding an amount nobody knows in advance

A vault deposit needs a proof for an exact amount, but a swap's output is
only known when it runs. Options, from simplest:

1. **Floor plus remainder, no new circuit.**
   - *Floor:* the user pre-proves a deposit of `minOut` to their own
     address. Its commitment is in `call`, so it is bound by the proof.
   - *Remainder:* at execution the relayer, who sees the simulated output,
     proves a second output note for the remainder, encrypted to the
     user's address. Deposit proofs spend nothing, so the relayer needs
     only the user's public address and the opening of the floor note.
   - *Risk:* a dishonest relayer can only lose the remainder (the
     slippage margin), not the floor.
   - *Hardening:* the user tightens `minOut`, or the remainder goes to a
     fixed-size pool note instead.
2. **Fixed pools as the landing zone.** Pool deposits need no proof, only
   a commitment.
   - The adapter deposits `floor(out / note size)` pool notes whose
     commitments the user listed in `call`.
   - The rest goes to the relayer as part of the fee, or into a
     floor-plus-remainder vault note as in option 1.
   - *Good for:* large, round amounts.
3. **A "shield-in" circuit (new circuit and ceremony).**
   - The output note's amount is a public input, filled in at execution.
   - The commitment is computed in the circuit from the user's committed
     key and blinding plus the runtime amount.
   - *Gives:* exact re-shielding with no trust in the relayer.
   - *Costs:* a ceremony.
   - *When:* worth it once adapters are proven in use.

### 5.4 Which apps fit

- **Fits:**
  - Any app whose payment entry point accepts realm callers: GRC20
    allowance pulls (`TransferFrom`), or "send coins, then call" with
    balance checks.
  - Swaps, buying with tokens, paying invoices, providing liquidity (the
    LP token is re-shielded as a token note).
- **Needs the app to change:**
  - Apps that verify payment with `OriginSend` or
    `cur.Previous().IsUserCall()`.
  - Apps that record the buyer's identity, such as an NFT minted "to the
    caller". The adapter is the caller, so the asset must be forwarded to
    a user-chosen fresh address or re-shielded, which only works if the
    asset is a token.
- **Not a fit:** actions that need the same identity over time (voting
  with a known account, positions that must be managed later). Each
  adapter call is anonymous, so there is no "me" to come back as. Such
  positions should be represented by tokens the user re-shields.

## 6. Threat model

| Threat | Mitigation |
|---|---|
| Relayer changes the call or steals the funds | The call hash and the adapter are bound in the proof. The vault pays only the bound adapter, and only when the adapter itself calls. |
| Relayer front-runs or sandwiches the swap | `minOut` and `deadline` are in the call. MEV is possible up to the slippage margin, as on any DEX. |
| Buggy or malicious adapter | Adapters are immutable, small and reviewed, and appear on an allowlist in the app and CLI. The vault cannot be drained through one: it only pays out notes whose owners proved they agreed to that adapter and call. |
| Linking by amount | Amounts are public at the app. Advise round amounts and a delay between deposit and use. The app warns, as it already does for withdrawals. |
| Linking by timing | Relayer mixing rounds (already built) can batch adapter calls. Aztec-style batching per adapter is the stronger option for later. |
| Linking by labels (vaults with an association-set provider) | The re-shield deposit is labeled by the adapter, so the provider sees "adapter output", not the user. Policy must decide whether the provider approves adapter outputs. This is the one compliance question to settle. |
| Anonymity set | It is the whole vault, not the adapter's users. For token adapters it is that token's vault. |

## 7. Recommendation

1. **Now:** document and polish the "withdraw to a fresh address" flow.
   Add a combined "GNOT for gas plus tokens" withdrawal so a fresh address
   can act. It is cheap and useful today.
2. **Next (no ceremony):**
   - Ship a vault version with the bound `Call` field and `TransactFor`.
   - Build one reference adapter: a swap against GnoSwap on a local fork,
     or against a minimal AMM realm written for the tests, using option 1
     floor-plus-remainder re-shielding.
   - Add CLI and app support for a "Swap privately" action, and an
     adapter allowlist in config.
   - Size: about two to three weeks. It reuses the token notes and the
     relayer and failover work.
3. **Later:**
   - The shield-in circuit for exact re-shielding, in the next ceremony.
   - Batching per adapter for cheaper calls and larger crowds.
4. **Separately:** confirm that `crypto/bn254`, which the verifier already
   uses, ships on the target chain at stable prices. Its gas prices are
   still marked draft.

## 8. Open questions

- Will `crypto/bn254`'s draft gas prices change before mainnet uses this
  stdlib version?
- Which GnoSwap entry points accept realm callers (allowance pulls)?
- For association-set vaults, should adapter outputs inherit the input
  note's deposit label? Doing so keeps compliance continuity but reveals
  the link to the provider.
- What is the minimum useful slippage-margin trust for option 1, and does
  it make option 2 or 3 necessary sooner?

## 9. References

- RAILGUN, RelayAdapt and adapt modules: iptf.ethereum.org/vendors/railgun,
  l2beat.com/privacy/projects/railgun.
- Aztec Connect bridges: aztec.network/blog/private-defi-with-the-aztec-connect-bridge.
- Gno interrealm semantics: `docs/resources/gno-interrealm-v2.md` (borrow
  rules, crossing, MsgRun), in the gno checkout.
- Atomic transactions: `tm2/pkg/sdk/baseapp.go` (cache wrap and
  checkpoint).
- Block gas: `tm2/pkg/bft/types/params.go` (`MaxBlockMaxGas`) and
  `docs/resources/gas-fees.md`.
- Native BN254: `gnovm/stdlibs/crypto/bn254`, with gas in
  `gnovm/stdlibs/native_gas.go`.
- Example allowance pulls: `examples/gno.land/r/demo/defi/atomicswap`,
  `r/nt/grc20reg/v0`.
- This repo: decisions §4.5 (external data bound into the proof), §4.7
  (token notes), §6 (relayers).
