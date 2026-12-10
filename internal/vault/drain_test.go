package vault

import (
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// Drain spends the largest notes whole and both outputs are the public
// zero note the realm requires once the vault is full.
func TestDrainProof(t *testing.T) {
	k, err := zk.Setup(zk.Transact)
	if err != nil {
		t.Fatal(err)
	}
	acct, _ := shielded.NewAccount()
	f := fakeChain{tree: merkle.New()}
	for _, amt := range []uint64{3_000_000, 1_000_000, 5_000_000} {
		n, _ := shielded.NewNote(amt, acct.PubKey(), fr.NewElement(7))
		ct, _ := shielded.Encrypt(n, acct.Address())
		f.outs = append(f.outs, shielded.Output{Commitment: n.Commitment(), Cipher: ct})
		f.tree.Insert(n.Commitment())
	}
	st, err := Scan(f, acct)
	if err != nil {
		t.Fatal(err)
	}
	st.Bind("g1vault", "dev")
	tx, err := Drain(k, st, acct, "g1recipient", "g1relayer", 50_000)
	if err != nil {
		t.Fatal(err)
	}
	zero := shielded.DrainNote().Commitment()
	if tx.Args.Outputs[0] != zero || tx.Args.Outputs[1] != zero {
		t.Fatal("drain outputs are not the zero note")
	}
	if tx.Args.ExtAmount != -(8_000_000-50_000) || len(tx.Owned) != 2 {
		t.Fatalf("ext %d spends %d; want the two largest notes in full", tx.Args.ExtAmount, len(tx.Owned))
	}
}
