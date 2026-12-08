// Package pool is a fixed-denomination shielded GNOT pool.
//
// Deposit: send exactly Denomination ugnot with a note commitment; it joins
// a pending queue. Insert: anyone proves that the next queued commitments
// (up to batchSize) were appended to the note tree, moving the root from the
// current root to newRoot; the realm builds the public inputs from its own
// queue, so the prover chooses nothing. Withdraw: prove ownership of some
// note in the tree without saying which, reveal its nullifier hash, and
// name a recipient and an optional relayer fee. The realm hashes nothing;
// every tree update and spend is checked with a Groth16 proof.
package pool

import (
	"chain"
	"crypto/sha256"
	"encoding/hex"
	"strconv"

)

// Denomination is the fixed amount each note is worth, in the asset's base
// unit (ugnot, or the token's). One pool per size: `speakeasy deploy -denom`
// rewrites this line (default 1 GNOT).
const Denomination int64 = 1_000_000

// DepositFee is paid with each deposit on top of Denomination and goes to
// whoever inserts that deposit into the tree, so running an inserter pays
// for itself and filling the tree costs an attacker more. `speakeasy deploy
// -deposit-fee` rewrites this line (default none).
const DepositFee int64 = 0

// rootHistory is how many recent roots a withdrawal may prove against, so
// proofs built a few deposits ago stay valid.
const rootHistory = 64

// treeCapacity mirrors merkle.Depth = 20 in the prover.
const treeCapacity = 1 << 20

// batchSize mirrors circuits.Batch: leaves per Insert proof.
const batchSize = 32

// maxPending bounds the deposit queue so Insert's reads stay small. Deposits
// are refused while it is full; inserters drain batchSize per call.
const maxPending = 512


// State is laid out to touch as few stored objects as possible per call.
// Byte strings are held as string, not []byte: a string is stored inline in
// its parent object, while every []byte is an object of its own.
var (
	root      string              // current tree root (32 bytes)
	roots     [rootHistory]string // ring of recent roots; one object, scanned linearly
	rootsHead int
	nextIndex uint64
	pending   string // queued commitments, 32 bytes each, oldest first
	// accounted is the ugnot the pool owes to unspent notes. Anything the
	// pool holds above it arrived without a deposit; the next depositor
	// may claim it. This is what lets a deposit work from MsgCall -send,
	// a MsgRun script, or another realm alike.
	accounted int64
	// rewards is the ugnot collected as deposit fees and not yet paid to
	// inserters. The pool's balance always covers accounted + rewards.
	rewards   int64
	withdrawn int64 // number of withdrawals, for Render
)

func init() {
	pushRoot(emptyRoot)
	initTables()
}

func pushRoot(r string) {
	roots[rootsHead] = r
	rootsHead = (rootsHead + 1) % rootHistory
	root = r
}

func isKnownRoot(r string) bool {
	if r == "" {
		return false
	}
	for _, k := range roots {
		if k == r {
			return true
		}
	}
	return false
}

// Deposit queues a note worth Denomination. The coins must already be at
// the pool address when this runs (maketx call -send, or sent earlier in
// the same MsgRun script). The note enters the tree when someone calls
// Insert; until then it cannot be withdrawn.
func Deposit(cur realm, commitment []byte) {
	if !cur.IsCurrent() {
		panic("spoofed realm")
	}
	checkDepositOpen()
	// The Insert circuit range-checks all batchSize slots, so the last
	// batchSize-1 leaves could never be inserted: stop before them.
	if nextIndex+uint64(len(pending)/32) >= treeCapacity-(batchSize-1) {
		panic("pool is full")
	}
	if len(pending)/32 >= maxPending {
		panic("deposit queue is full; retry after the next Insert")
	}
	if !isFieldElement(commitment) || isZero(commitment) {
		panic("commitment must be a non-zero canonical 32-byte field element")
	}
	markDeposited(commitment)
	// The asset file decides what authorizes the deposit (coins sent with
	// the call for GNOT; an allowance or a transfer in the same transaction
	// for a GRC20 token).
	price := Denomination + DepositFee
	receiveAsset(cur, accounted+rewards, price)
	accounted += Denomination
	rewards += DepositFee
	pending += string(commitment)
	chain.Emit("Deposit",
		"commitment", hex.EncodeToString(commitment),
		"queued", strconv.Itoa(len(pending)/32),
	)
}

// Insert appends the oldest queued commitments (up to batchSize) to the
// tree. Anyone may call it; the proof must show newRoot is the current root
// with exactly those leaves written at nextIndex onward. Slots past the
// queue's end are zero in the proof, which leaves the root unchanged.
func Insert(cur realm, newRoot, proof []byte) {
	if !cur.IsCurrent() {
		panic("spoofed realm")
	}
	n := len(pending) / 32
	if n == 0 {
		panic("nothing to insert")
	}
	if n > batchSize {
		n = batchSize
	}
	if !isFieldElement(newRoot) {
		panic("root must be a canonical 32-byte field element")
	}
	inputs := make([][]byte, 0, 4+batchSize)
	inputs = append(inputs, []byte(root), newRoot, u64Field(nextIndex))
	for i := 0; i < batchSize; i++ {
		if i < n {
			inputs = append(inputs, []byte(pending[i*32:i*32+32]))
		} else {
			inputs = append(inputs, make([]byte, 32))
		}
	}
	// The proof names its submitter, so nobody can copy it from the
	// mempool and submit it (and take the inserter's reward) first.
	inputs = append(inputs, addressField(cur.Previous().Address()))
	if !verify(insertKey(), proof, inputs) {
		panic("invalid insert proof (the tree may have moved; resync and retry)")
	}
	for i := 0; i < n; i++ {
		appendCommitment(nextIndex, []byte(pending[i*32:i*32+32]))
		nextIndex++
	}
	pending = pending[n*32:]
	pushRoot(string(newRoot))
	if DepositFee > 0 {
		reward := int64(n) * DepositFee
		rewards -= reward
		sendAsset(cur, cur.Previous().Address(), reward)
	}
	chain.Emit("Insert",
		"start", strconv.FormatUint(nextIndex-uint64(n), 10),
		"count", strconv.Itoa(n),
		"root", hex.EncodeToString(newRoot),
	)
}

// Withdraw spends a note: Denomination-fee-protocol fee to recipient, fee
// to relayer, the protocol fee (if the deployment has one) to Treasury.
// The caller does not matter; a relayer can submit this on a user's behalf,
// and the proof pins recipient, relayer and fee so it cannot redirect funds.
func Withdraw(cur realm, proof, proofRoot, assocRoot, nullifierHash []byte, recipient, relayer address, fee int64) {
	if !cur.IsCurrent() {
		panic("spoofed realm")
	}
	pfee := protocolFee(Denomination)
	if fee < 0 || fee > Denomination-pfee {
		panic("fee out of range")
	}
	if !recipient.IsValid() || (fee > 0 && !relayer.IsValid()) {
		panic("invalid address")
	}
	// Paying the pool itself would strand the value as unaccounted surplus.
	if recipient == cur.Address() || (fee > 0 && relayer == cur.Address()) {
		panic("recipient and relayer cannot be the pool")
	}
	if !isFieldElement(proofRoot) || !isFieldElement(assocRoot) || !isFieldElement(nullifierHash) {
		panic("roots and nullifier hash must be canonical 32-byte field elements")
	}
	if !isKnownRoot(string(proofRoot)) {
		panic("unknown or expired root")
	}
	checkAssoc(assocRoot, proofRoot)
	if isSpent(nullifierHash) {
		panic("note already spent")
	}
	inputs := [][]byte{proofRoot, nullifierHash, addressField(recipient), addressField(relayer), u64Field(uint64(fee)), assocRoot}
	if !verify(withdrawKey(), proof, inputs) {
		panic("invalid withdraw proof")
	}
	markSpent(nullifierHash)
	appendNullifier(nullifierHash)
	accounted -= Denomination
	withdrawn++

	// Skip zero amounts: a fee of the whole note leaves nothing to send,
	// and a zero-coin send would abort the withdrawal.
	if out := Denomination - fee - pfee; out > 0 {
		sendAsset(cur, recipient, out)
	}
	if fee > 0 {
		sendAsset(cur, relayer, fee)
	}
	if pfee > 0 {
		sendAsset(cur, address(Treasury), pfee)
	}
	chain.Emit("Withdraw", "nullifierHash", hex.EncodeToString(nullifierHash))
}

// addressField matches note.AddressField in the prover: SHA-256 of the
// bech32 string with the first byte cleared, so it is always below r.
func addressField(a address) []byte {
	d := sha256.Sum256([]byte(string(a)))
	d[0] = 0
	return d[:]
}

// maxPage bounds one Commitments call.
const maxPage = 512

// Commitments returns up to count leaves starting at index start, as
// comma-separated hex, for wallets syncing the tree.
func Commitments(start, count int) string {
	if start < 0 || count <= 0 || uint64(start) >= nextIndex {
		return ""
	}
	if count > maxPage {
		count = maxPage
	}
	// One preallocated buffer: string += in a loop is quadratic.
	out := make([]byte, 0, count*65)
	for i := start; i < start+count && uint64(i) < nextIndex; i++ {
		c := chunkData(uint64(i) / chunkSize)
		off := (i % chunkSize) * 32
		if i > start {
			out = append(out, ',')
		}
		n := len(out)
		out = append(out, make([]byte, 64)...)
		hex.Encode(out[n:], []byte(c[off:off+32]))
	}
	return string(out)
}

// NoteSize returns Denomination, so clients learn the pool's note size
// from the chain instead of assuming it.
func NoteSize() int64 { return Denomination }

// InsertReward returns DepositFee: what a deposit costs on top of the note
// and what the inserter earns per inserted deposit.
func InsertReward() int64 { return DepositFee }

// Pending returns the queued commitments (oldest first) as comma-separated
// hex; inserters and wallets poll it.
func Pending() string {
	out := make([]byte, 0, len(pending)/32*65)
	for off := 0; off+32 <= len(pending); off += 32 {
		if off > 0 {
			out = append(out, ',')
		}
		n := len(out)
		out = append(out, make([]byte, 64)...)
		hex.Encode(out[n:], []byte(pending[off:off+32]))
	}
	return string(out)
}

// VKDigest returns the SHA-256 (hex) of a circuit's verifying key as
// compiled into this realm ("insert" or "withdraw"), so clients can refuse
// to prove with keys that do not match the deployed pool.
func VKDigest(circuit string) string {
	var k verifyingKey
	switch circuit {
	case "insert":
		k = insertKey()
	case "withdraw":
		k = withdrawKey()
	default:
		return ""
	}
	sum := sha256.Sum256([]byte(k.alphaBeta + k.gamma + k.delta + k.ic))
	return hex.EncodeToString(sum[:])
}

// Root returns the current root, hex-encoded.
func Root() string { return hex.EncodeToString([]byte(root)) }

// NextIndex returns the index the next deposit will take.
func NextIndex() uint64 { return nextIndex }

// IsKnownRoot reports whether a root (hex) is recent enough to withdraw against.
func IsKnownRoot(rootHex string) bool {
	bz, err := hex.DecodeString(rootHex)
	return err == nil && isKnownRoot(string(bz))
}

// IsSpent reports whether a nullifier hash (hex) has been used.
func IsSpent(nullifierHashHex string) bool {
	bz, err := hex.DecodeString(nullifierHashHex)
	return err == nil && len(bz) == 32 && isSpent(bz)
}

func Render(_ string) string {
	return "# Speakeasy " + AssetSymbol() + " pool\n\n" +
		"Each note is worth **" + fmtAmount(Denomination) + "**.\n\n" +
		"| | |\n|---|---|\n" +
		"| Deposits in tree | " + strconv.FormatUint(nextIndex, 10) + " |\n" +
		"| Awaiting insertion | " + strconv.Itoa(len(pending)/32) + " |\n" +
		"| Withdrawals | " + strconv.FormatInt(withdrawn, 10) + " |\n" +
		"| Unspent notes | " + strconv.FormatInt(accounted/Denomination, 10) + " |\n" +
		"| Inserter reward per deposit | " + fmtAmount(DepositFee) + " |\n" +
		"| Current root | `" + Root() + "` |\n"
}
