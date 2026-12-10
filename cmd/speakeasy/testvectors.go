package main

import (
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/gnolang/gno/gnovm/pkg/gnolang"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/note"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// Test addresses, computed exactly like testutils.TestAddress in Gno.
var (
	bob     = testAddress("bob")
	bobAddr = bob
	relayer = testAddress("relayer")
)

const fee = 10_000

func testAddress(name string) string {
	raw := []byte("____________________")
	copy(raw, name)
	conv, err := bech32.ConvertBits(raw, 8, 5, true)
	if err != nil {
		panic(err)
	}
	enc, err := bech32.Encode("g", conv)
	if err != nil {
		panic(err)
	}
	return enc
}

type insertVec struct{ root, proof []byte }

type withdrawVec struct {
	proof, root, assoc, nh []byte
	recipient              string
}

func b32(e fr.Element) []byte { b := e.Bytes(); return b[:] }

func cmdTestVectors(args []string) error {
	fs := newFlags("testvectors")
	keys := fs.String("keys", defaultKeys(), "directory with the keys vk.gno was written from (default: $SPEAKEASY_KEYS, else the ceremony keys)")
	out := fs.String("out", "realm/r/speakeasy/pool", "realm directory for the filetests")
	vaultOut := fs.String("vault-out", "realm/r/speakeasy/vault", "vault realm directory for its filetests")
	fs.Parse(args)

	ins, err := zk.Load(*keys, zk.Insert)
	if err != nil {
		return err
	}
	wd, err := zk.Load(*keys, zk.Withdraw)
	if err != nil {
		return err
	}
	tree := merkle.New()
	insert := func(notes ...note.Note) (insertVec, error) {
		leaves := make([]fr.Element, len(notes))
		for i, n := range notes {
			leaves[i] = n.Commitment()
		}
		_, root, p, err := zk.ProveInsert(ins, tree, leaves, testCaller)
		return insertVec{b32(root), p}, err
	}
	withdraw := func(n note.Note, idx uint64, to string, assoc *zk.Assoc) (withdrawVec, error) {
		pub, p, err := zk.ProveWithdraw(wd, tree, n, idx, to, relayer, fee, assoc)
		return withdrawVec{p, b32(pub.Root), b32(pub.AssocRoot), b32(pub.NullifierHash), to}, err
	}

	a, _ := note.New()
	b, _ := note.New()
	cms := []string{hex.EncodeToString(b32(a.Commitment())), hex.EncodeToString(b32(b.Commitment()))}
	ia, err := insert(a, b) // one batch holding both deposits
	if err != nil {
		return err
	}
	wa, err := withdraw(a, 0, bob, nil)
	if err != nil {
		return err
	}
	// The same insertion proved for another submitter: copying an honest
	// inserter's proof out of the mempool does not work.
	_, oroot, op, err := zk.ProveInsert(ins, merkle.New(), []fr.Element{a.Commitment(), b.Commitment()}, bob)
	if err != nil {
		return err
	}
	iother := insertVec{b32(oroot), op}
	// A valid proof against an association set other than the pool tree:
	// a pool without a provider must refuse it.
	set := merkle.New()
	if _, err := set.Insert(a.Commitment()); err != nil {
		return err
	}
	wx, err := withdraw(a, 0, bob, &zk.Assoc{Tree: set, Index: 0})
	if err != nil {
		return err
	}

	files := map[string]string{
		"z1_flow_filetest.gno":               flowTest(cms, ia, wa),
		"z2_double_spend_filetest.gno":       doubleSpendTest(cms, ia, wa),
		"z3_redirect_filetest.gno":           redirectTest(cms, ia, wa),
		"z4_unfunded_filetest.gno":           unfundedTest(cms),
		"z5_stale_insert_filetest.gno":       staleInsertTest(cms, ia),
		"z6_overpay_filetest.gno":            overpayTest(cms),
		"z7_empty_insert_filetest.gno":       emptyInsertTest(ia),
		"z8_zero_commit_filetest.gno":        zeroCommitmentTest(),
		"z9_short_queue_filetest.gno":        shortQueueTest(cms, ia),
		"z10_assoc_filetest.gno":             assocTest(cms, ia, wx),
		"z11_duplicate_deposit_filetest.gno": duplicateDepositTest(cms),
		"z12_insert_other_caller_filetest.gno": header + "\nfunc main(cur realm) {\n" + depCall(cms[0]) + depCall(cms[1]) + insCall(iother) +
			"}\n\n// Error:\n// invalid insert proof (the tree may have moved; resync and retry)\n",
	}
	if err := writeFiles(*out, files); err != nil {
		return err
	}
	if err := writeASPVectors(*keys, *out, filepath.Join(filepath.Dir(filepath.Dir(*out)), "speakeasytest", "poolasp")); err != nil {
		return err
	}
	if err := writePoolFeeVectors(*keys, *out, filepath.Join(filepath.Dir(filepath.Dir(*out)), "speakeasytest", "poolfee")); err != nil {
		return err
	}
	if err := writePoolTokenVectors(*keys, *out, filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(*out))), "assets", "grc20.gno"),
		filepath.Join(filepath.Dir(filepath.Dir(*out)), "speakeasytest", "pooltoken")); err != nil {
		return err
	}
	if err := writeVaultVectors(*keys, *vaultOut); err != nil {
		return err
	}
	return writeSwapVectors(*keys, filepath.Join(filepath.Dir(filepath.Dir(*out)), "speakeasytest", "swap"))
}

func bytesLit(b []byte) string {
	var s strings.Builder
	s.WriteString("[]byte{")
	for i, c := range b {
		if i > 0 {
			s.WriteString(", ")
		}
		fmt.Fprintf(&s, "%d", c)
	}
	s.WriteString("}")
	return s.String()
}

const header = `// Code generated by ` + "`speakeasy testvectors`" + `. DO NOT EDIT.

// PKGPATH: gno.land/r/test
package test

import (
	"chain"
	"chain/banker"
	"encoding/hex"
	"testing"

	"gno.land/p/nt/testutils/v0"
	"gno.land/r/speakeasy/pool"
)

var (
	alice   = testutils.TestAddress("alice")
	bob     = testutils.TestAddress("bob")
	relayer = testutils.TestAddress("relayer")
	poolAddr = chain.PackageAddress("gno.land/r/speakeasy/pool")
)

func bal(a address) int64 { return banker.NewReadonlyBanker().GetCoin(a, "ugnot") }

func hexb(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// fund simulates attaching 1 GNOT to a deposit call: MsgCall credits the
// coins to the pool and records them in the send envelope.
func fund() {
	coins := chain.Coins{{"ugnot", pool.Denomination}}
	testing.IssueCoins(poolAddr, coins)
	testing.SetOriginSend(coins)
}
`

// testCaller is the caller of realm functions in a filetest (the test
// realm), which Insert proofs are bound to.
var testCaller = gnolang.DerivePkgCryptoAddr("gno.land/r/test").String()

func depCall(cmHex string) string {
	return fmt.Sprintf("\tfund()\n\tpool.Deposit(cross(cur), hexb(%q))\n", cmHex)
}

func insCall(i insertVec) string {
	return fmt.Sprintf("\tpool.Insert(cross(cur), %s, %s)\n", bytesLit(i.root), bytesLit(i.proof))
}

func wdCall(w withdrawVec, to string) string {
	return fmt.Sprintf("\tpool.Withdraw(cross(cur), %s, %s, %s, %s, %s, relayer, %d)\n", bytesLit(w.proof), bytesLit(w.root), bytesLit(w.assoc), bytesLit(w.nh), to, fee)
}

// Two deposits, one Insert covering both, then a relayed withdrawal.
func flowTest(cms []string, ia insertVec, wa withdrawVec) string {
	return header + "\nfunc main(cur realm) {\n\ttesting.SetOriginCaller(alice)\n" + depCall(cms[0]) + depCall(cms[1]) +
		"\tprintln(\"queued:\", pool.Pending() == \"" + cms[0] + "," + cms[1] + "\", \"in tree:\", pool.NextIndex())\n" +
		// Insert proofs are bound to their submitter: here the test realm.
		"\ttesting.SetOriginCaller(address(\"" + testCaller + "\"))\n" + insCall(ia) + "\ttesting.SetOriginCaller(relayer)\n" +
		"\tprintln(\"queued:\", pool.Pending() == \"\", \"in tree:\", pool.NextIndex(), \"pool:\", bal(poolAddr))\n" +
		"\tprintln(pool.Commitments(0, 10) == \"" + cms[0] + "," + cms[1] + "\")\n" +
		wdCall(wa, "bob") +
		"\tprintln(\"bob:\", bal(bob), \"relayer:\", bal(relayer), \"pool:\", bal(poolAddr))\n}\n\n" +
		"// Output:\n// queued: true in tree: 0\n// queued: true in tree: 2 pool: 2000000\n// true\n// bob: 990000 relayer: 10000 pool: 1000000\n"
}

func doubleSpendTest(cms []string, ia insertVec, wa withdrawVec) string {
	return header + "\nfunc main(cur realm) {\n" + depCall(cms[0]) + depCall(cms[1]) + insCall(ia) + wdCall(wa, "bob") + wdCall(wa, "bob") + "}\n\n// Error:\n// note already spent\n"
}

func redirectTest(cms []string, ia insertVec, wa withdrawVec) string {
	// A front-runner copies bob's proof but names itself as recipient.
	return header + "\nfunc main(cur realm) {\n" + depCall(cms[0]) + depCall(cms[1]) + insCall(ia) + wdCall(wa, "relayer") + "}\n\n// Error:\n// invalid withdraw proof\n"
}

func unfundedTest(cms []string) string {
	return header + "\nfunc main(cur realm) {\n" +
		fmt.Sprintf("\tpool.Deposit(cross(cur), hexb(%q))\n", cms[0]) +
		"}\n\n// Error:\n// this requires 1000000ugnot sent to the realm\n"
}

// Replaying an Insert proof after it was applied must fail.
func staleInsertTest(cms []string, ia insertVec) string {
	third := strings.Repeat("0", 63) + "3" // any new commitment, to have something queued
	return header + "\nfunc main(cur realm) {\n" + depCall(cms[0]) + depCall(cms[1]) + insCall(ia) + depCall(third) + insCall(ia) + "}\n\n// Error:\n// invalid insert proof (the tree may have moved; resync and retry)\n"
}

// A second copy of a note could never be withdrawn (one nullifier per
// note), so depositing the same commitment twice is refused.
func duplicateDepositTest(cms []string) string {
	return header + "\nfunc main(cur realm) {\n" + depCall(cms[0]) + depCall(cms[0]) + "}\n\n// Error:\n// this note was already deposited: a second copy could never be withdrawn\n"
}

func overpayTest(cms []string) string {
	// A direct user call must attach exactly one note's worth.
	return header + "\nfunc main(cur realm) {\n\ttesting.SetOriginCaller(alice)\n" +
		"\tcoins := chain.Coins{{\"ugnot\", 2 * pool.Denomination}}\n" +
		"\ttesting.IssueCoins(poolAddr, coins)\n\ttesting.SetOriginSend(coins)\n" +
		fmt.Sprintf("\tpool.Deposit(cross(cur), hexb(%q))\n", cms[0]) +
		"}\n\n// Error:\n// send exactly 1000000ugnot with this transaction\n"
}

func emptyInsertTest(ia insertVec) string {
	return header + "\nfunc main(cur realm) {\n" + insCall(ia) + "}\n\n// Error:\n// nothing to insert\n"
}

func zeroCommitmentTest() string {
	return header + "\nfunc main(cur realm) {\n\tfund()\n\tpool.Deposit(cross(cur), make([]byte, 32))\n}\n\n// Error:\n// commitment must be a non-zero canonical 32-byte field element\n"
}

// The proof covers two leaves but only one is queued: the realm pads the
// second public input with zero, which the proof did not commit to.
// With no association-set provider, a proof against any set other than
// the pool tree itself is refused.
func assocTest(cms []string, ia insertVec, wx withdrawVec) string {
	return header + "\nfunc main(cur realm) {\n" + depCall(cms[0]) + depCall(cms[1]) + insCall(ia) + wdCall(wx, "bob") +
		"}\n\n// Error:\n// no association-set provider: the association root must equal the root\n"
}

func shortQueueTest(cms []string, ia insertVec) string {
	return header + "\nfunc main(cur realm) {\n" + depCall(cms[0]) + insCall(ia) + "}\n\n// Error:\n// invalid insert proof (the tree may have moved; resync and retry)\n"
}
