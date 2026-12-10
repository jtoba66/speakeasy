package zk

import (
	"testing"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/consensys/gnark/frontend"

	"github.com/speakeasy-gno/speakeasy/internal/circuits"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/note"
)

func sib(s [merkle.Depth]fr.Element) (out [merkle.Depth]frontend.Variable) {
	for i := range s {
		out[i] = s[i]
	}
	return
}

func TestInsertAndWithdraw(t *testing.T) {
	ins, err := Setup(Insert)
	if err != nil {
		t.Fatal(err)
	}
	wd, err := Setup(Withdraw)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("constraints: insert=%d withdraw=%d", ins.CS.GetNbConstraints(), wd.CS.GetNbConstraints())

	tree := merkle.New()
	// A partial batch first (3 of 8 slots), so the note is not at index 0
	// and the zero-padding path is exercised.
	var first []fr.Element
	for i := 0; i < 3; i++ {
		m, _ := note.New()
		first = append(first, m.Commitment())
	}
	if _, _, _, err := ProveInsert(ins, tree, first, "g1inserter"); err != nil {
		t.Fatalf("partial batch: %v", err)
	}
	n, err := note.New()
	if err != nil {
		t.Fatal(err)
	}
	idx := tree.NextIndex()
	if idx != 3 {
		t.Fatalf("next index %d, want 3", idx)
	}
	if _, _, _, err := ProveInsert(ins, tree, []fr.Element{n.Commitment()}, "g1inserter"); err != nil {
		t.Fatalf("insert proof: %v", err)
	}
	if tree.Leaf(idx) != n.Commitment() {
		t.Fatal("leaf not at expected index")
	}
	// A batch may not exceed the circuit size, and leaves must be non-zero.
	if _, _, _, err := ProveInsert(ins, merkle.New(), make([]fr.Element, circuits.Batch+1), "g1inserter"); err == nil {
		t.Fatal("oversized batch accepted")
	}
	if _, _, _, err := ProveInsert(ins, merkle.New(), []fr.Element{{}}, "g1inserter"); err == nil {
		t.Fatal("zero leaf accepted")
	}

	recipient := note.AddressField("g1recipient")
	relayer := note.AddressField("g1relayer")
	assign := &circuits.Withdraw{
		Root: tree.Root(), NullifierHash: n.NullifierHash(),
		Recipient: recipient, Relayer: relayer, Fee: 1000,
		AssocRoot: tree.Root(),
		Nullifier: n.Nullifier, Secret: n.Secret, Index: idx, Siblings: sib(tree.Path(idx)),
		AssocIndex: idx, AssocSiblings: sib(tree.Path(idx)),
	}
	if _, err := wd.Prove(assign); err != nil {
		t.Fatalf("withdraw proof: %v", err)
	}

	// Re-prove to get a gnark proof object, then verify it against
	// tampered public inputs: each must be rejected.
	w, _ := frontend.NewWitness(assign, ecc.BN254.ScalarField())
	p, err := groth16.Prove(wd.CS, wd.PK, w)
	if err != nil {
		t.Fatal(err)
	}
	other := note.AddressField("g1attacker")
	cases := map[string]func(c *circuits.Withdraw){
		"recipient": func(c *circuits.Withdraw) { c.Recipient = other },
		"relayer":   func(c *circuits.Withdraw) { c.Relayer = other },
		"fee":       func(c *circuits.Withdraw) { c.Fee = 999 },
		"root":      func(c *circuits.Withdraw) { c.Root = merkle.Zero(merkle.Depth) },
		"nullifier": func(c *circuits.Withdraw) { c.NullifierHash = recipient },
		"assoc":     func(c *circuits.Withdraw) { c.AssocRoot = merkle.Zero(merkle.Depth) },
	}
	for name, mutate := range cases {
		c := *assign
		mutate(&c)
		pw, err := frontend.NewWitness(&c, ecc.BN254.ScalarField(), frontend.PublicOnly())
		if err != nil {
			t.Fatal(err)
		}
		if groth16.Verify(p, wd.VK, pw) == nil {
			t.Errorf("tampered %s still verifies", name)
		}
	}
}

func TestNoteRoundTrip(t *testing.T) {
	n, _ := note.New()
	m, err := note.Parse(n.String())
	if err != nil || m != n {
		t.Fatalf("round trip: %v", err)
	}
}

func TestVerifyWithdrawOffline(t *testing.T) {
	ins, err := Setup(Insert)
	if err != nil {
		t.Fatal(err)
	}
	wd, err := Setup(Withdraw)
	if err != nil {
		t.Fatal(err)
	}
	tree := merkle.New()
	n, _ := note.New()
	if _, _, _, err := ProveInsert(ins, tree, []fr.Element{n.Commitment()}, "g1inserter"); err != nil {
		t.Fatal(err)
	}
	pub, proof, err := ProveWithdraw(wd, tree, n, 0, "g1recipient", "g1relayer", 77, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyWithdraw(wd.VK, proof, pub); err != nil {
		t.Fatalf("valid proof rejected: %v", err)
	}
	bad := pub
	bad.Fee = 78
	if VerifyWithdraw(wd.VK, proof, bad) == nil {
		t.Fatal("proof verified with a different fee")
	}
	bad = pub
	bad.Recipient = "g1attacker"
	if VerifyWithdraw(wd.VK, proof, bad) == nil {
		t.Fatal("proof verified with a different recipient")
	}
	garbled := append([]byte{}, proof...)
	garbled[100] ^= 1
	if VerifyWithdraw(wd.VK, garbled, pub) == nil {
		t.Fatal("garbled proof verified")
	}

	// Association sets: a proof against a provider's set verifies with that
	// set's root, and a note outside the set cannot be proved at all.
	other, _ := note.New()
	set := merkle.New()
	set.Insert(other.Commitment())
	set.Insert(n.Commitment())
	apub, aproof, err := ProveWithdraw(wd, tree, n, 0, "g1recipient", "g1relayer", 77, &Assoc{Tree: set, Index: 1})
	if err != nil {
		t.Fatal(err)
	}
	if apub.AssocRoot != set.Root() || VerifyWithdraw(wd.VK, aproof, apub) != nil {
		t.Fatal("association-set proof rejected")
	}
	if _, _, err := ProveWithdraw(wd, tree, n, 0, "g1recipient", "g1relayer", 77, &Assoc{Tree: set, Index: 0}); err == nil {
		t.Fatal("proved membership at another note's position")
	}
}
