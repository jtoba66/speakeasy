package zk

import (
	"testing"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/test"

	"github.com/speakeasy-gno/speakeasy/internal/circuits"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
)

// to is the outputs' recipients.
func to(a, b *shielded.Account) [2]shielded.Address {
	return [2]shielded.Address{a.Address(), b.Address()}
}

func label(t *testing.T) fr.Element {
	l, err := shielded.NewLabel()
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func vnote(t *testing.T, amount uint64, owner *shielded.Account, l fr.Element) shielded.Note {
	n, err := shielded.NewNote(amount, owner.PubKey(), l)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Deposit 5 GNOT, send 2 privately to Bob, Bob withdraws 1.5 via a relayer.
func TestTransactFlow(t *testing.T) {
	keys, err := Setup(Transact)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("transact constraints: %d", keys.CS.GetNbConstraints())
	alice, _ := shielded.NewAccount()
	bob, _ := shielded.NewAccount()
	tree := merkle.New()
	l := label(t)

	a5, z0 := vnote(t, 5_000_000, alice, l), vnote(t, 0, alice, l)
	outs := [2]shielded.Note{a5, z0}
	ext := shielded.ExtData{ExtAmount: 5_000_000}
	pub, proof, err := ProveTransact(keys, tree, nil, outs, to(alice, alice), ext, TransactOpts{DepositLabel: l})
	if err != nil {
		t.Fatalf("deposit: %v", err)
	}
	if err := VerifyTransact(keys.VK, proof, pub); err != nil {
		t.Fatalf("offline verify: %v", err)
	}
	tree.Insert(a5.Commitment())
	tree.Insert(z0.Commitment())
	if n, ok := alice.Decrypt(pub.Enc[0], a5.Commitment()); !ok || n.Amount != 5_000_000 || n.Label != l {
		t.Fatal("alice cannot decrypt her deposit")
	}

	b2, a3 := vnote(t, 2_000_000, bob, l), vnote(t, 3_000_000, alice, l)
	ext = shielded.ExtData{}
	pub, _, err = ProveTransact(keys, tree, []Spend{{Note: a5, SK: alice.SK, Index: 0}}, [2]shielded.Note{b2, a3}, to(bob, alice), ext, TransactOpts{})
	if err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if pub.InNullifier[0] != alice.Nullifier(a5.Commitment(), 0) || pub.InNullifier[0] != alice.ViewingKey().Nullifier(a5.Commitment(), 0) {
		t.Fatal("nullifier must use nk, and match the viewing key's")
	}
	tree.Insert(b2.Commitment())
	tree.Insert(a3.Commitment())
	nb, ok := bob.Decrypt(pub.Enc[0], b2.Commitment())
	if !ok || nb.Amount != 2_000_000 {
		t.Fatal("bob cannot decrypt his payment")
	}

	rest, z1 := vnote(t, 470_000, bob, l), vnote(t, 0, bob, l)
	outs = [2]shielded.Note{rest, z1}
	ext = shielded.ExtData{Recipient: "g1recipient", Relayer: "g1relayer", ExtAmount: -1_500_000, Fee: 30_000}
	if _, _, err := ProveTransact(keys, tree, []Spend{{Note: nb, SK: bob.SK, Index: 2}}, outs, to(bob, bob), ext, TransactOpts{}); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	greedy := vnote(t, 600_000, bob, l)
	if _, _, err := ProveTransact(keys, tree, []Spend{{Note: nb, SK: bob.SK, Index: 2}}, [2]shielded.Note{greedy, z1}, to(bob, bob), ext, TransactOpts{}); err == nil {
		t.Fatal("unbalanced transaction accepted")
	}
	if _, _, err := ProveTransact(keys, tree, []Spend{{Note: nb, SK: alice.SK, Index: 2}}, outs, to(bob, bob), ext, TransactOpts{}); err == nil {
		t.Fatal("spent a note with the wrong key")
	}
}

// labelFixture is a tree with two of alice's notes from different deposits.
type labelFixture struct {
	alice  *shielded.Account
	tree   *merkle.Tree
	n1, n2 shielded.Note
	l1, l2 fr.Element
}

func newLabelFixture(t *testing.T) labelFixture {
	f := labelFixture{tree: merkle.New()}
	f.alice, _ = shielded.NewAccount()
	f.l1, f.l2 = label(t), label(t)
	f.n1, f.n2 = vnote(t, 3_000_000, f.alice, f.l1), vnote(t, 2_000_000, f.alice, f.l2)
	f.tree.Insert(f.n1.Commitment())
	f.tree.Insert(f.n2.Commitment())
	return f
}

// solved reports whether an assignment satisfies the circuit.
func solved(c *circuits.Transact) bool {
	return test.IsSolved(&circuits.Transact{}, c, ecc.BN254.ScalarField()) == nil
}

// Label mode (a vault with an association-set provider): value from
// different deposits never mixes, deposits label their outputs, and
// withdrawals prove their label is in the association set. Each attack is
// checked against the constraints themselves, not just the Go prechecks.
func TestLabelModeConstraints(t *testing.T) {
	f := newLabelFixture(t)
	me := to(f.alice, f.alice)
	ext := func(e shielded.ExtData, _ [2]shielded.Note) shielded.ExtData { return e }

	// Honest: spend one deposit's note, outputs keep its label.
	outs := [2]shielded.Note{vnote(t, 2_500_000, f.alice, f.l1), vnote(t, 500_000, f.alice, f.l1)}
	c, _, err := TransactWitness(f.tree, []Spend{{Note: f.n1, SK: f.alice.SK, Index: 0}}, outs, me, ext(shielded.ExtData{}, outs), TransactOpts{LabelMode: true})
	if err != nil || !solved(c) {
		t.Fatalf("honest label-mode transfer rejected: %v", err)
	}
	// Attack: relabel the change to the other deposit's label.
	bad := *c
	bad.OutLabel[1] = f.l2
	if solved(&bad) {
		t.Fatal("output relabeled to another deposit")
	}
	// Allowed: a zero-value output may carry any label (it moves nothing;
	// this is what lets a full vault require the fixed public zero note).
	outs = [2]shielded.Note{vnote(t, 3_000_000, f.alice, f.l1), shielded.DrainNote()}
	z, _, err := TransactWitness(f.tree, []Spend{{Note: f.n1, SK: f.alice.SK, Index: 0}}, outs, [2]shielded.Address{f.alice.Address(), shielded.DrainAddress()}, ext(shielded.ExtData{}, outs), TransactOpts{LabelMode: true})
	if err != nil || !solved(z) {
		t.Fatalf("zero-value output with another label rejected: %v", err)
	}

	// Attack: combine notes from two deposits.
	outs = [2]shielded.Note{vnote(t, 5_000_000, f.alice, f.l1), vnote(t, 0, f.alice, f.l1)}
	if _, _, err := TransactWitness(f.tree, []Spend{{Note: f.n1, SK: f.alice.SK, Index: 0}, {Note: f.n2, SK: f.alice.SK, Index: 1}}, outs, me, ext(shielded.ExtData{}, outs), TransactOpts{LabelMode: true}); err == nil {
		t.Fatal("prover precheck allowed mixing labels")
	}
	mixed, _, err := TransactWitness(f.tree, []Spend{{Note: f.n1, SK: f.alice.SK, Index: 0}, {Note: f.n2, SK: f.alice.SK, Index: 1}}, outs, me, ext(shielded.ExtData{}, outs), TransactOpts{})
	if err != nil || !solved(mixed) {
		t.Fatalf("without label mode, mixing must be allowed: %v", err)
	}
	mixed.LabelMode = 1
	if solved(mixed) {
		t.Fatal("circuit allowed mixing labels in label mode")
	}
	mixed.LabelMode = 2
	if solved(mixed) {
		t.Fatal("non-boolean label mode accepted")
	}

	// Deposits: outputs must carry the deposit label, and spend nothing.
	dl := label(t)
	outs = [2]shielded.Note{vnote(t, 1_000_000, f.alice, dl), vnote(t, 0, f.alice, dl)}
	dep, _, err := TransactWitness(f.tree, nil, outs, me, ext(shielded.ExtData{ExtAmount: 1_000_000}, outs), TransactOpts{DepositLabel: dl, LabelMode: true})
	if err != nil || !solved(dep) {
		t.Fatalf("honest deposit rejected: %v", err)
	}
	stolen := *dep
	stolen.DepositLabel = f.l1 // claim another deposit's label for this one
	if solved(&stolen) {
		t.Fatal("deposit outputs accepted under a different deposit label")
	}
	outs = [2]shielded.Note{vnote(t, 4_000_000, f.alice, dl), vnote(t, 0, f.alice, dl)}
	launder, _, err := TransactWitness(f.tree, []Spend{{Note: f.n1, SK: f.alice.SK, Index: 0}}, outs, me, ext(shielded.ExtData{ExtAmount: 1_000_000}, outs), TransactOpts{DepositLabel: dl})
	if err != nil || !solved(launder) {
		t.Fatalf("setup: %v", err)
	}
	launder.LabelMode = 1 // relabel old value as a fresh deposit
	if solved(launder) {
		t.Fatal("a label-mode deposit spent an existing note (relabeling it)")
	}
}

func TestAssociationConstraints(t *testing.T) {
	f := newLabelFixture(t)
	me := to(f.alice, f.alice)
	set := merkle.New()
	set.Insert(f.l1) // the provider vouches for deposit 1 only
	outs := [2]shielded.Note{vnote(t, 1_000_000, f.alice, f.l1), vnote(t, 0, f.alice, f.l1)}
	e := shielded.ExtData{Recipient: "g1to", ExtAmount: -2_000_000}
	c, pub, err := TransactWitness(f.tree, []Spend{{Note: f.n1, SK: f.alice.SK, Index: 0, AssocIndex: 0}}, outs, me, e, TransactOpts{LabelMode: true, Assoc: set})
	if err != nil || !solved(c) || pub.AssocRoot != set.Root() {
		t.Fatalf("approved withdrawal rejected: %v", err)
	}
	// The excluded deposit cannot produce a satisfying witness.
	outs2 := [2]shielded.Note{vnote(t, 0, f.alice, f.l2), vnote(t, 0, f.alice, f.l2)}
	e2 := shielded.ExtData{Recipient: "g1to", ExtAmount: -2_000_000}
	if _, _, err := TransactWitness(f.tree, []Spend{{Note: f.n2, SK: f.alice.SK, Index: 1}}, outs2, me, e2, TransactOpts{LabelMode: true, Assoc: set}); err == nil {
		t.Fatal("prover precheck allowed an excluded deposit")
	}
	x, _, err := TransactWitness(f.tree, []Spend{{Note: f.n2, SK: f.alice.SK, Index: 1}}, outs2, me, e2, TransactOpts{LabelMode: true})
	if err != nil {
		t.Fatal(err)
	}
	x.AssocRoot = set.Root()
	x.InAssocIndex[0] = 0
	x.InAssocPath[0] = vars(set.Path(0))
	if solved(x) {
		t.Fatal("circuit accepted an excluded deposit's withdrawal")
	}
}

// Altered public inputs fail verification of a real proof.
func TestTransactCircuitRejects(t *testing.T) {
	keys, err := Setup(Transact)
	if err != nil {
		t.Fatal(err)
	}
	acct, _ := shielded.NewAccount()
	tree := merkle.New()
	l := label(t)
	outs := [2]shielded.Note{vnote(t, 1_000_000, acct, l), vnote(t, 0, acct, l)}
	ext := shielded.ExtData{ExtAmount: 1_000_000}
	c, pub, err := TransactWitness(tree, nil, outs, to(acct, acct), ext, TransactOpts{DepositLabel: l})
	if err != nil {
		t.Fatal(err)
	}
	w, _ := frontend.NewWitness(c, ecc.BN254.ScalarField())
	proof, err := groth16.Prove(keys.CS, keys.PK, w)
	if err != nil {
		t.Fatal(err)
	}
	ok := func(p TransactPublic) bool {
		mode := 0
		if p.LabelMode {
			mode = 1
		}
		a := &circuits.Transact{Root: p.Root, PublicAmount: p.PublicAmount, ExtDataHash: p.ExtDataHash,
			DepositLabel: p.DepositLabel, LabelMode: mode, AssocRoot: p.AssocRoot}
		for i := range a.InNullifier {
			a.InNullifier[i] = p.InNullifier[i]
		}
		for i := range a.OutCommitment {
			a.OutCommitment[i] = p.OutCommitment[i]
		}
		setCipher(a, p.OutCipher)
		pw, _ := frontend.NewWitness(a, ecc.BN254.ScalarField(), frontend.PublicOnly())
		return groth16.Verify(proof, keys.VK, pw) == nil
	}
	if !ok(pub) {
		t.Fatal("honest proof rejected")
	}
	for name, mutate := range map[string]func(p *TransactPublic){
		"public amount": func(p *TransactPublic) { p.PublicAmount = shielded.ExtData{ExtAmount: 999_999}.PublicAmount() },
		"ext data": func(p *TransactPublic) {
			p.ExtDataHash = shielded.ExtData{ExtAmount: 1_000_000, Recipient: "g1x"}.Hash()
		},
		"output":        func(p *TransactPublic) { p.OutCommitment[0] = outs[1].Commitment() },
		"deposit label": func(p *TransactPublic) { p.DepositLabel = label(t) },
		"label mode":    func(p *TransactPublic) { p.LabelMode = true },
		"assoc root":    func(p *TransactPublic) { p.AssocRoot = tree.Root() },
		"ciphertext":    func(p *TransactPublic) { p.OutCipher[0][2] = label(t) },
	} {
		bad := pub
		mutate(&bad)
		if ok(bad) {
			t.Errorf("verified with a different %s", name)
		}
	}
}

// Amounts above 64 bits and spends that skip nk are rejected by the
// constraints.
func TestTransactRangeAndNullifier(t *testing.T) {
	f := newLabelFixture(t)
	outs := [2]shielded.Note{vnote(t, 3_000_000, f.alice, f.l1), vnote(t, 0, f.alice, f.l1)}
	c, _, err := TransactWitness(f.tree, []Spend{{Note: f.n1, SK: f.alice.SK, Index: 0}}, outs, to(f.alice, f.alice), shielded.ExtData{}, TransactOpts{})
	if err != nil || !solved(c) {
		t.Fatalf("setup: %v", err)
	}
	bad := *c
	bad.InNullifier[0] = shielded.Nullifier(f.n1.Commitment(), 0, f.alice.SK) // sk instead of nk
	if solved(&bad) {
		t.Fatal("nullifier keyed by sk accepted")
	}
	// An output of 2^64 (wrapping a negative change) is out of range.
	var big fr.Element
	big.SetString("18446744073709551616")
	over := *c
	over.OutAmount[1] = big
	if solved(&over) {
		t.Fatal("65-bit amount accepted")
	}
}

func TestAddressAndKeyRoundTrip(t *testing.T) {
	a, _ := shielded.NewAccount()
	b, err := shielded.ParseKey(a.Key())
	if err != nil || b.SK != a.SK || b.Address().String() != a.Address().String() {
		t.Fatal("key round trip")
	}
	var neg = shielded.ExtData{ExtAmount: -5, Fee: 1, Recipient: "g1x", Relayer: "g1y"}
	var want fr.Element
	want.SetInt64(-6)
	if neg.PublicAmount() != want {
		t.Fatal("negative public amount must wrap mod r")
	}
}

// The encryption is proved: a ciphertext that does not open to the note
// fails the constraints, a viewing key opens what the circuit accepted,
// and a note owned under a different encryption key than the owner's
// canonical one cannot be spent (so it cannot hide from the viewing key).
func TestVerifiableEncryption(t *testing.T) {
	f := newLabelFixture(t)
	bob, _ := shielded.NewAccount()
	outs := [2]shielded.Note{vnote(t, 1_000_000, bob, f.l1), vnote(t, 2_000_000, f.alice, f.l1)}
	c, pub, err := TransactWitness(f.tree, []Spend{{Note: f.n1, SK: f.alice.SK, Index: 0}}, outs, to(bob, f.alice), shielded.ExtData{}, TransactOpts{})
	if err != nil || !solved(c) {
		t.Fatalf("honest transfer rejected: %v", err)
	}
	if n, ok := bob.ViewingKey().Decrypt(pub.Enc[0], outs[0].Commitment()); !ok || n.Amount != 1_000_000 {
		t.Fatal("bob's viewing key cannot open his payment")
	}
	for f := 0; f < circuits.CipherFields; f++ {
		bad := *c
		bad.OutCipher[0][f] = label(t)
		if solved(&bad) {
			t.Fatalf("ciphertext field %d replaced by junk accepted", f)
		}
	}
	// Encrypting to a key other than the one the owner key commits to.
	other, _ := shielded.NewAccount()
	wrong := *c
	wrong.OutEncX[0], wrong.OutEncY[0] = other.Address().Enc.X, other.Address().Enc.Y
	if solved(&wrong) {
		t.Fatal("output encrypted to a key its owner key does not commit to")
	}
	// A note owned under a non-canonical encryption key (same spending
	// half) is unspendable.
	alt := shielded.NewAddress(f.alice.Address().Inner, other.Address().Enc)
	hidden, _ := shielded.NewNote(1_000_000, alt.PubKey, f.l1)
	f.tree.Insert(hidden.Commitment())
	outs = [2]shielded.Note{vnote(t, 1_000_000, f.alice, f.l1), vnote(t, 0, f.alice, f.l1)}
	h, _, err := TransactWitness(f.tree, []Spend{{Note: hidden, SK: f.alice.SK, Index: 2}}, outs, to(f.alice, f.alice), shielded.ExtData{}, TransactOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if solved(h) {
		t.Fatal("spent a note owned under a non-canonical encryption key")
	}
}
