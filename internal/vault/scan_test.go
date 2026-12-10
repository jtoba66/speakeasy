package vault

import (
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
)

type fakeChain struct {
	tree  *merkle.Tree
	outs  []shielded.Output
	nulls []fr.Element
}

func (f fakeChain) SyncTree() (*merkle.Tree, error)        { return f.tree, nil }
func (f fakeChain) Outputs(int) ([]shielded.Output, error) { return f.outs, nil }
func (f fakeChain) Nullifiers(int) ([]fr.Element, error)   { return f.nulls, nil }

func TestScan(t *testing.T) {
	alice, _ := shielded.NewAccount()
	bob, _ := shielded.NewAccount()
	f := fakeChain{tree: merkle.New()}
	add := func(amount uint64, to *shielded.Account, insert bool) shielded.Note {
		n, _ := shielded.NewNote(amount, to.PubKey(), fr.NewElement(9))
		ct, err := shielded.Encrypt(n, to.Address())
		if err != nil {
			t.Fatal(err)
		}
		f.outs = append(f.outs, shielded.Output{Commitment: n.Commitment(), Cipher: ct})
		if insert {
			if _, err := f.tree.Insert(n.Commitment()); err != nil {
				t.Fatal(err)
			}
		}
		return n
	}
	spent := add(5, alice, true)
	add(7, bob, true)
	add(0, alice, true) // zero-value padding output: ignored
	add(3, alice, true)
	add(2, alice, false) // queued, not yet inserted
	f.nulls = []fr.Element{alice.Nullifier(spent.Commitment(), 0)}

	st, err := Scan(f, alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Notes) != 3 || st.Balance() != 3 || st.Incoming() != 2 {
		t.Fatalf("notes %d balance %d incoming %d; want 3, 3, 2", len(st.Notes), st.Balance(), st.Incoming())
	}
	if st.Notes[1].Index != 3 {
		t.Fatalf("note index %d, want its log position 3", st.Notes[1].Index)
	}
	// A viewing key sees exactly what the account sees, spends included.
	vst, err := Scan(f, alice.ViewingKey())
	if err != nil || vst.Balance() != 3 || vst.Incoming() != 2 || len(vst.Notes) != 3 || !vst.Notes[0].Spent {
		t.Fatalf("viewing key scan differs: %v", err)
	}
	if rep := Report(vst, alice.Address().String()); rep.Balance != 3 || len(rep.Notes) != 3 || rep.Notes[0].Status != "spent" {
		t.Fatalf("report: %+v", rep)
	}
	bst, _ := Scan(f, bob)
	if bst.Balance() != 7 {
		t.Fatalf("bob balance %d, want 7", bst.Balance())
	}

	// A tree that disagrees with the log is an error, not a wrong balance.
	f.tree = merkle.New()
	f.tree.Insert(fr.NewElement(1))
	if _, err := Scan(f, alice); err == nil {
		t.Fatal("scan accepted a tree that disagrees with the outputs log")
	}
}
