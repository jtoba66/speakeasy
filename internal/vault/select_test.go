package vault

import (
	"errors"
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/shielded"
)

func state(amounts ...uint64) *State {
	st := &State{}
	for i, a := range amounts {
		st.Notes = append(st.Notes, Owned{Note: shielded.Note{Amount: a}, InTree: true, Index: uint64(i)})
	}
	return st
}

func sum(ns []Owned) (s uint64) {
	for _, n := range ns {
		s += n.Note.Amount
	}
	return
}

func TestSelectNotes(t *testing.T) {
	cases := []struct {
		have []uint64
		need uint64
		want uint64 // total of the chosen notes; 0 means an error
	}{
		{[]uint64{5, 3, 9}, 4, 5},    // smallest single note that covers
		{[]uint64{5, 3, 9}, 9, 9},    // exact single
		{[]uint64{5, 3, 9}, 10, 12},  // smallest covering pair (3+9)
		{[]uint64{5, 3, 9}, 18, 0},   // insufficient
		{[]uint64{1, 1, 1, 1}, 3, 0}, // needs a merge
	}
	for i, c := range cases {
		got, err := selectNotes(state(c.have...), c.need)
		if c.want == 0 {
			if err == nil {
				t.Errorf("case %d: expected an error", i)
			}
			continue
		}
		if err != nil || sum(got) != c.want || len(got) > 2 {
			t.Errorf("case %d: got %v (%v), want total %d", i, sum(got), err, c.want)
		}
	}
	if _, err := selectNotes(state(1, 1, 1, 1), 3); !errors.Is(err, ErrNeedMerge) {
		t.Errorf("want ErrNeedMerge, got %v", err)
	}
}

func TestSelectSkipsSpentAndPending(t *testing.T) {
	st := state(10, 2)
	st.Notes[0].Spent = true
	st.Notes = append(st.Notes, Owned{Note: shielded.Note{Amount: 50}})
	if _, err := selectNotes(st, 3); err == nil {
		t.Fatal("spent or uninserted notes were selected")
	}
	if st.Balance() != 2 || st.Incoming() != 50 {
		t.Fatalf("balance %d incoming %d", st.Balance(), st.Incoming())
	}
}

// In label mode (a vault with a provider) a pair must come from one deposit.
func TestSelectLabelMode(t *testing.T) {
	st := state(3, 4, 5)
	st.Notes[0].Note.Label = fr.NewElement(1)
	st.Notes[1].Note.Label = fr.NewElement(2)
	st.Notes[2].Note.Label = fr.NewElement(1)
	got, err := selectNotes(st, 7)
	if err != nil || sum(got) != 7 {
		t.Fatalf("without label mode: %v %v", sum(got), err) // 3+4
	}
	st.LabelMode = true
	got, err = selectNotes(st, 7)
	if err != nil || sum(got) != 8 || got[0].Note.Label != got[1].Note.Label {
		t.Fatalf("label mode should pick 3+5 from deposit 1: %v %v", sum(got), err)
	}
	if _, err := selectNotes(st, 9); !errors.Is(err, ErrMixedLabels) {
		t.Fatalf("want ErrMixedLabels, got %v", err) // only 4+5 covers it, across deposits
	}
}

// Outputs carry the spent notes' label only in label mode: otherwise a
// payee would learn which public deposit paid them.
func TestTxLabel(t *testing.T) {
	st := state(3)
	st.Notes[0].Note.Label = fr.NewElement(7)
	if l := txLabel(st, st.Notes); !l.IsZero() {
		t.Fatalf("without label mode outputs should carry no label, got %v", l.String())
	}
	st.LabelMode = true
	if l := txLabel(st, st.Notes); l != fr.NewElement(7) {
		t.Fatalf("label mode should keep the deposit's label, got %v", l.String())
	}
}

// Merge picks the two smallest notes, MergeLargest the two largest.
func TestPickPair(t *testing.T) {
	st := state(5, 1, 9, 3, 7)
	if got := sum(pickPair(st, false)); got != 4 {
		t.Fatalf("smallest pair sums to %d, want 4", got)
	}
	if got := sum(pickPair(st, true)); got != 16 {
		t.Fatalf("largest pair sums to %d, want 16", got)
	}
	if got := pickPair(state(2), true); len(got) != 1 {
		t.Fatalf("one note: got %d", len(got))
	}
}

func TestRagequitRefusals(t *testing.T) {
	acct, err := shielded.NewAccount()
	if err != nil {
		t.Fatal(err)
	}
	var label fr.Element
	label.SetUint64(7)
	if _, err := Ragequit(nil, nil, &State{}, acct, label, "g1x"); err == nil {
		t.Fatal("ragequit without a provider should be refused")
	}
	st := &State{LabelMode: true}
	if _, err := Ragequit(nil, nil, st, acct, fr.Element{}, "g1x"); err == nil {
		t.Fatal("ragequit without a label should be refused")
	}
	var other fr.Element
	other.SetUint64(8)
	n, _ := shielded.NewNote(5, acct.PubKey(), other)
	st.Notes = []Owned{{Note: n, InTree: true}}
	if _, err := Ragequit(nil, nil, st, acct, label, "g1x"); !errors.Is(err, ErrNoRagequitNotes) {
		t.Fatalf("notes of another deposit: got %v, want ErrNoRagequitNotes", err)
	}
}
