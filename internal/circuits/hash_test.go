package circuits

import (
	"testing"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/test"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
)

type hashCircuit struct {
	L, R frontend.Variable
	Out  frontend.Variable `gnark:",public"`
}

func (c *hashCircuit) Define(api frontend.API) error {
	h, err := hash2(api, c.L, c.R)
	if err != nil {
		return err
	}
	api.AssertIsEqual(h, c.Out)
	return nil
}

// The in-circuit Poseidon2 must agree with merkle.Hash2 exactly: same
// width, rounds and round keys. A mismatch would make every proof fail
// (or, worse, pass against a different tree).
func TestHash2MatchesNative(t *testing.T) {
	cases := [][2]uint64{{0, 0}, {1, 2}, {123, 456}, {1 << 40, 7}}
	for _, c := range cases {
		l, r := fr.NewElement(c[0]), fr.NewElement(c[1])
		out := merkle.Hash2(l, r)
		if err := test.IsSolved(&hashCircuit{}, &hashCircuit{L: l, R: r, Out: out}, ecc.BN254.ScalarField()); err != nil {
			t.Fatalf("hash2(%d,%d): circuit disagrees with merkle.Hash2: %v", c[0], c[1], err)
		}
		one := fr.One()
		var wrong fr.Element
		wrong.Add(&out, &one)
		if test.IsSolved(&hashCircuit{}, &hashCircuit{L: l, R: r, Out: wrong}, ecc.BN254.ScalarField()) == nil {
			t.Fatal("circuit accepted a wrong hash")
		}
	}
	// The parameters are the paper's recommended instance, not the default.
	if merkle.FullRounds != 8 || merkle.PartialRounds != 56 {
		t.Fatalf("rounds %d/%d, want 8/56", merkle.FullRounds, merkle.PartialRounds)
	}
}
