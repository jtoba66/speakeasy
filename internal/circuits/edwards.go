package circuits

import (
	"math/big"

	edbn254 "github.com/consensys/gnark-crypto/ecc/bn254/twistededwards"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/std/algebra/native/twistededwards"
)

// Scalar multiplication on Baby Jubjub by plain double-and-add. gnark's
// own ScalarMul uses a hint checked through a Groth16 commitment, which
// the Gno verifier does not support, so these use only additions,
// doublings and selects. Scalars are decomposed with api.ToBinary at the
// full field length, which also proves the bits are the canonical
// (reduced) representation: a prover cannot pick s + r to land on a
// different point.

// scalarBits is the canonical binary decomposition of a scalar.
func scalarBits(api frontend.API, s frontend.Variable) []frontend.Variable {
	return api.ToBinary(s)
}

var basePowers = func() [][2]*big.Int {
	n := 254
	out := make([][2]*big.Int, n)
	p := edbn254.GetEdwardsCurve().Base
	for i := 0; i < n; i++ {
		out[i] = [2]*big.Int{p.X.BigInt(new(big.Int)), p.Y.BigInt(new(big.Int))}
		p.Double(&p)
	}
	return out
}()

// mulBase is bits·G with G the curve's base point (precomputed powers).
func mulBase(api frontend.API, curve twistededwards.Curve, bits []frontend.Variable) twistededwards.Point {
	acc := twistededwards.Point{X: 0, Y: 1}
	for i, b := range bits {
		q := twistededwards.Point{X: api.Select(b, basePowers[i][0], 0), Y: api.Select(b, basePowers[i][1], 1)}
		acc = curve.Add(acc, q)
	}
	return acc
}

// mulVar is bits·P for a point P on the curve.
func mulVar(api frontend.API, curve twistededwards.Curve, p twistededwards.Point, bits []frontend.Variable) twistededwards.Point {
	acc := twistededwards.Point{X: 0, Y: 1}
	for i := len(bits) - 1; i >= 0; i-- {
		acc = curve.Double(acc)
		sum := curve.Add(acc, p)
		acc = twistededwards.Point{X: api.Select(bits[i], sum.X, acc.X), Y: api.Select(bits[i], sum.Y, acc.Y)}
	}
	return acc
}
