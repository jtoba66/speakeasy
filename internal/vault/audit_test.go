package vault

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
)

func TestBuildAudit(t *testing.T) {
	alice, _ := shielded.NewAccount()
	bob, _ := shielded.NewAccount()
	f := &fakeChain{tree: merkle.New()}
	label := fr.NewElement(42)
	lb := label.Bytes()
	// tx appends one transaction: two outputs (inserted unless pending)
	// and two nullifiers (spent notes, or fresh dummies).
	tx := func(outs [2]shielded.Note, to [2]*shielded.Account, spends []fr.Element, pending bool) [2]shielded.Note {
		for i, n := range outs {
			ct, err := shielded.Encrypt(n, to[i].Address())
			if err != nil {
				t.Fatal(err)
			}
			f.outs = append(f.outs, shielded.Output{Commitment: n.Commitment(), Cipher: ct})
			if !pending {
				f.tree.Insert(n.Commitment())
			}
		}
		for len(spends) < 2 {
			spends = append(spends, fr.NewElement(uint64(1000+len(f.nulls))))
		}
		f.nulls = append(f.nulls, spends...)
		return outs
	}
	note := func(amount uint64, to *shielded.Account) shielded.Note {
		n, _ := shielded.NewNote(amount, to.PubKey(), label)
		return n
	}
	null := func(a *shielded.Account, n shielded.Note) fr.Element {
		for i, o := range f.outs {
			if o.Commitment == n.Commitment() {
				return a.Nullifier(n.Commitment(), uint64(i))
			}
		}
		t.Fatal("note not found")
		return fr.Element{}
	}

	// 1: alice deposits 10. 2: bob deposits 5 (not alice's).
	dep := tx([2]shielded.Note{note(10, alice), note(0, alice)}, [2]*shielded.Account{alice, alice}, nil, false)
	tx([2]shielded.Note{note(5, bob), note(0, bob)}, [2]*shielded.Account{bob, bob}, nil, false)
	// 3: alice sends 3 to bob, fee 1: change 6.
	s := tx([2]shielded.Note{note(3, bob), note(6, alice)}, [2]*shielded.Account{bob, alice}, []fr.Element{null(alice, dep[0])}, false)
	// 4: bob pays alice 4 from his deposit: change 1.
	r := tx([2]shielded.Note{note(4, alice), note(1, bob)}, [2]*shielded.Account{alice, bob}, nil, false)
	// 5: alice withdraws 2 of her 6 change, fee 1: change 3.
	tx([2]shielded.Note{note(3, alice), note(0, alice)}, [2]*shielded.Account{alice, alice}, []fr.Element{null(alice, s[1])}, false)
	// 6: bob sends alice 1 more, not inserted yet.
	tx([2]shielded.Note{note(1, alice), note(0, bob)}, [2]*shielded.Account{alice, bob}, nil, true)
	_ = r

	deps := []DepositRecord{{Label: fmt.Sprintf("%x", lb), Depositor: "g1alice", Amount: 10}}
	a, err := BuildAudit(f, alice.ViewingKey(), alice.Address().String(), deps)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		seq     int
		kind    string
		in, out uint64
		net     int64
		pending bool
	}
	want := []row{
		{1, "deposit", 10, 10, 0, false}, // its 10 was later spent in tx 3
		{3, "sent", 6, 10, -4, false},
		{4, "received", 4, 0, 4, false},
		{5, "withdrawn", 3, 6, -3, false},
		{6, "received", 1, 0, 1, true},
	}
	// Spends are booked on the spending transaction, not the receiving one.
	want[0].out, want[0].net = 0, 10
	if len(a.Txs) != len(want) {
		t.Fatalf("got %d transactions, want %d: %+v", len(a.Txs), len(want), a.Txs)
	}
	for i, w := range want {
		g := a.Txs[i]
		if g.Seq != w.seq || g.Kind != w.kind || g.In != w.in || g.Out != w.out || g.Net != w.net || g.Pending != w.pending {
			t.Errorf("tx %d: got %+v, want %+v", i, g, w)
		}
	}
	if a.Txs[0].Origin != "g1alice" {
		t.Errorf("deposit origin %q, want g1alice", a.Txs[0].Origin)
	}
	if a.Balance != 7 || a.Incoming != 1 {
		t.Errorf("balance %d incoming %d, want 7 and 1", a.Balance, a.Incoming)
	}
	// The report's balance matches the wallet's own scan.
	st, _ := Scan(f, alice)
	if st.Balance() != a.Balance || st.Incoming() != a.Incoming {
		t.Errorf("audit balance %d/%d, scan %d/%d", a.Balance, a.Incoming, st.Balance(), st.Incoming())
	}
	if a.TotalIn-a.TotalOut != a.Balance+a.Incoming {
		t.Errorf("totals %d - %d do not add up to the balance", a.TotalIn, a.TotalOut)
	}
	var buf bytes.Buffer
	if err := a.WriteCSV(&buf); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 6 || !strings.HasPrefix(lines[2], "3,Sent,0.000006,0.000010,-0.000004,settled,") || !strings.Contains(lines[5], "awaiting insertion") {
		t.Errorf("csv:\n%s", buf.String())
	}
	// Bob's key sees only his deposit, alice's payment and his change (the
	// fake spends nothing for him); none of alice's own transactions.
	b, _ := BuildAudit(f, bob.ViewingKey(), "", nil)
	if len(b.Txs) != 3 || b.Txs[0].Kind != "deposit" || b.Txs[1].Seq != 3 || b.Txs[1].In != 3 || b.Txs[1].Kind != "received" {
		t.Errorf("bob: %+v", b.Txs)
	}
}

func TestAuditCSVTokenUnit(t *testing.T) {
	a := &Audit{Unit: "FOO", Decimals: 4, Txs: []AuditTx{{Seq: 1, Kind: "deposit", In: 12_345, Net: 12_345}}}
	var buf bytes.Buffer
	a.WriteCSV(&buf)
	out := buf.String()
	if !strings.HasPrefix(out, "seq,type,received_foo,spent_foo,net_foo,") || !strings.Contains(out, "1,Deposit,1.2345,0.0000,1.2345,") {
		t.Fatalf("token CSV:\n%s", out)
	}
	if decimal(-1_500_000, 6) != "-1.500000" || decimal(7, 0) != "7" {
		t.Fatal("decimal")
	}
}
