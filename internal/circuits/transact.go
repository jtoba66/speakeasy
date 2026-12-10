package circuits

import (
	tedwards "github.com/consensys/gnark-crypto/ecc/twistededwards"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/std/algebra/native/twistededwards"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
)

// Ins and Outs are the notes a Transact proof spends and creates.
const (
	Ins       = 2
	Outs      = 2
	AmountBit = 64 // amounts are range-checked to 64 bits
	// CipherFields is the size of an encrypted output (shielded.CipherFields).
	CipherFields = 5
)

// Transact is the variable-amount circuit: two notes in, two notes out,
// with viewing keys and deposit labels. docs/design.md (Vault) has the
// full specification.
//
// From a spending key sk: ak = H(sk, akTag), nk = H(sk, nkTag) and
// e = H(sk, encTag), with E = e·G on Baby Jubjub. The owner key is
// H(H(ak, nk), H(E.x, E.y)). A note commits to
// H(H(Amount, PubKey), H(Blinding, Label)), and spending it at PathIndex
// reveals the nullifier H(H(commitment, PathIndex), nk). Each output is
// encrypted in the circuit to its recipient's E, so a viewing key sees
// every note its account can spend.
//
// sum(in) + PublicAmount == sum(out), with PublicAmount = extAmount - fee
// mod r. Inputs with Amount 0 are dummies. ExtDataHash binds the recipient,
// relayer, fee, extAmount and encrypted outputs; the realm recomputes it.
type Transact struct {
	Root          frontend.Variable                     `gnark:",public"`
	PublicAmount  frontend.Variable                     `gnark:",public"`
	ExtDataHash   frontend.Variable                     `gnark:",public"`
	InNullifier   [Ins]frontend.Variable                `gnark:",public"`
	OutCommitment [Outs]frontend.Variable               `gnark:",public"`
	DepositLabel  frontend.Variable                     `gnark:",public"`
	LabelMode     frontend.Variable                     `gnark:",public"`
	AssocRoot     frontend.Variable                     `gnark:",public"`
	OutCipher     [Outs][CipherFields]frontend.Variable `gnark:",public"`

	InAmount     [Ins]frontend.Variable
	InSK         [Ins]frontend.Variable
	InBlinding   [Ins]frontend.Variable
	InLabel      [Ins]frontend.Variable
	InPathIndex  [Ins]frontend.Variable
	InPath       [Ins][Depth]frontend.Variable
	InAssocIndex [Ins]frontend.Variable
	InAssocPath  [Ins][Depth]frontend.Variable

	OutAmount   [Outs]frontend.Variable
	OutInner    [Outs]frontend.Variable // recipient's H(ak, nk)
	OutEncX     [Outs]frontend.Variable // recipient's E
	OutEncY     [Outs]frontend.Variable
	OutEphem    [Outs]frontend.Variable // ephemeral scalar r
	OutBlinding [Outs]frontend.Variable
	OutLabel    [Outs]frontend.Variable
}

// commitment mirrors shielded.Note.Commitment.
func commitment(api frontend.API, amount, pubKey, blinding, label frontend.Variable) (frontend.Variable, error) {
	inner, err := hash2(api, amount, pubKey)
	if err != nil {
		return nil, err
	}
	bl, err := hash2(api, blinding, label)
	if err != nil {
		return nil, err
	}
	return hash2(api, inner, bl)
}

// ownerKey is H(inner, H(E.x, E.y)), matching shielded.OwnerKey.
func ownerKey(api frontend.API, inner frontend.Variable, e twistededwards.Point) (frontend.Variable, error) {
	eh, err := hash2(api, e.X, e.Y)
	if err != nil {
		return nil, err
	}
	return hash2(api, inner, eh)
}

func (c *Transact) Define(api frontend.API) error {
	api.AssertIsBoolean(c.LabelMode)
	curve, err := twistededwards.NewEdCurve(api, tedwards.BN254)
	if err != nil {
		return err
	}
	sumIn := frontend.Variable(0)
	for i := 0; i < Ins; i++ {
		api.ToBinary(c.InAmount[i], AmountBit)
		ak, err := hash2(api, c.InSK[i], merkle.AkTag)
		if err != nil {
			return err
		}
		nk, err := hash2(api, c.InSK[i], merkle.NkTag)
		if err != nil {
			return err
		}
		inner, err := hash2(api, ak, nk)
		if err != nil {
			return err
		}
		e, err := hash2(api, c.InSK[i], merkle.EncTag)
		if err != nil {
			return err
		}
		pk, err := ownerKey(api, inner, mulBase(api, curve, scalarBits(api, e)))
		if err != nil {
			return err
		}
		cm, err := commitment(api, c.InAmount[i], pk, c.InBlinding[i], c.InLabel[i])
		if err != nil {
			return err
		}
		pos, err := hash2(api, cm, c.InPathIndex[i])
		if err != nil {
			return err
		}
		nf, err := hash2(api, pos, nk)
		if err != nil {
			return err
		}
		api.AssertIsEqual(nf, c.InNullifier[i])
		r, err := root(api, cm, api.ToBinary(c.InPathIndex[i], Depth), c.InPath[i])
		if err != nil {
			return err
		}
		// Only notes with value must be in the tree (dummy inputs are 0).
		api.AssertIsEqual(api.Mul(api.Sub(r, c.Root), c.InAmount[i]), 0)
		// With an association root, real inputs' labels must be in its tree.
		ar, err := root(api, c.InLabel[i], api.ToBinary(c.InAssocIndex[i], Depth), c.InAssocPath[i])
		if err != nil {
			return err
		}
		api.AssertIsEqual(api.Mul(api.Mul(api.Sub(ar, c.AssocRoot), c.InAmount[i]), c.AssocRoot), 0)
		// A deposit in label mode spends nothing real.
		api.AssertIsEqual(api.Mul(c.LabelMode, api.Mul(c.DepositLabel, c.InAmount[i])), 0)
		sumIn = api.Add(sumIn, c.InAmount[i])
	}
	// Two inputs may never share a nullifier (double spend in one proof).
	api.AssertIsDifferent(c.InNullifier[0], c.InNullifier[1])

	// Label mode: real inputs share one label; outputs carry it (or the
	// deposit's label).
	both := api.Mul(c.InAmount[0], c.InAmount[1])
	api.AssertIsEqual(api.Mul(c.LabelMode, api.Mul(api.Sub(c.InLabel[0], c.InLabel[1]), both)), 0)
	inherited := api.Select(api.IsZero(c.InAmount[0]), c.InLabel[1], c.InLabel[0])
	want := api.Select(api.IsZero(c.DepositLabel), inherited, c.DepositLabel)

	sumOut := frontend.Variable(0)
	for j := 0; j < Outs; j++ {
		api.ToBinary(c.OutAmount[j], AmountBit)
		enc := twistededwards.Point{X: c.OutEncX[j], Y: c.OutEncY[j]}
		curve.AssertIsOnCurve(enc)
		pk, err := ownerKey(api, c.OutInner[j], enc)
		if err != nil {
			return err
		}
		cm, err := commitment(api, c.OutAmount[j], pk, c.OutBlinding[j], c.OutLabel[j])
		if err != nil {
			return err
		}
		api.AssertIsEqual(cm, c.OutCommitment[j])
		// The ciphertext is the encryption of this very note to the
		// recipient's E (the key its owner key commits to).
		rb := scalarBits(api, c.OutEphem[j])
		rr := mulBase(api, curve, rb)
		ss := mulVar(api, curve, enc, rb)
		k, err := hash2(api, ss.X, ss.Y)
		if err != nil {
			return err
		}
		api.AssertIsEqual(c.OutCipher[j][0], rr.X)
		api.AssertIsEqual(c.OutCipher[j][1], rr.Y)
		for f, m := range []frontend.Variable{c.OutAmount[j], c.OutBlinding[j], c.OutLabel[j]} {
			pad, err := hash2(api, k, f+1)
			if err != nil {
				return err
			}
			api.AssertIsEqual(c.OutCipher[j][2+f], api.Add(m, pad))
		}
		// Zero-value outputs carry nothing, so their label is free (this
		// lets a full vault require the fixed public zero note).
		api.AssertIsEqual(api.Mul(api.Mul(c.LabelMode, c.OutAmount[j]), api.Sub(c.OutLabel[j], want)), 0)
		sumOut = api.Add(sumOut, c.OutAmount[j])
	}
	api.AssertIsEqual(api.Add(sumIn, c.PublicAmount), sumOut)

	// Bind ExtDataHash into the constraint system (see Withdraw).
	sq := api.Mul(c.ExtDataHash, c.ExtDataHash)
	api.AssertIsEqual(sq, api.Mul(c.ExtDataHash, c.ExtDataHash))
	return nil
}
