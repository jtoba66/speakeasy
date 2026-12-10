package note

import (
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
)

func TestDeriveDeterministicAndSeparated(t *testing.T) {
	var sk, sk2 fr.Element
	sk.SetUint64(12345)
	sk2.SetUint64(12346)
	a := Derive(sk, "dev", "gno.land/r/speakeasy/pool", 0)
	if a != Derive(sk, "dev", "gno.land/r/speakeasy/pool", 0) {
		t.Fatal("derivation is not deterministic")
	}
	distinct := map[fr.Element]string{}
	for name, n := range map[string]Note{
		"base":      a,
		"counter":   Derive(sk, "dev", "gno.land/r/speakeasy/pool", 1),
		"pool":      Derive(sk, "dev", "gno.land/r/speakeasy/pool10", 0),
		"chain":     Derive(sk, "test5", "gno.land/r/speakeasy/pool", 0),
		"other key": Derive(sk2, "dev", "gno.land/r/speakeasy/pool", 0),
	} {
		cm := n.Commitment()
		if prev, dup := distinct[cm]; dup {
			t.Fatalf("%s and %s derive the same note", name, prev)
		}
		distinct[cm] = name
		if n.Nullifier == n.Secret || n.Secret == merkle.NullifierTag {
			t.Fatalf("%s: degenerate note", name)
		}
		if _, err := Parse(n.String()); err != nil {
			t.Fatalf("%s: derived note does not round-trip: %v", name, err)
		}
	}
}

func TestScanRecoversWithGaps(t *testing.T) {
	var sk fr.Element
	sk.SetUint64(777)
	pool := map[fr.Element]bool{}
	// Counters 0, 1, 5 and 23 landed; 2-4 and 6-22 never did (gaps < 20).
	for _, i := range []uint64{0, 1, 5, 23} {
		pool[Derive(sk, "dev", "p", i).Commitment()] = true
	}
	// A counter beyond a 20-gap is not found (as in HD wallets).
	pool[Derive(sk, "dev", "p", 23+GapLimit+1).Commitment()] = true
	found, next := Scan(sk, "dev", "p", func(cm fr.Element) bool { return pool[cm] })
	var got []uint64
	for _, f := range found {
		got = append(got, f.Counter)
	}
	if len(got) != 4 || got[0] != 0 || got[1] != 1 || got[2] != 5 || got[3] != 23 || next != 24 {
		t.Fatalf("found %v next %d", got, next)
	}
	if n := NextFree(sk, "dev", "p", 0, func(cm fr.Element) bool { return pool[cm] }); n != 2 {
		t.Fatalf("NextFree from 0 = %d, want 2", n)
	}
}
