package zk

import (
	"errors"

	"github.com/consensys/gnark-crypto/ecc"
	bn254 "github.com/consensys/gnark-crypto/ecc/bn254"
	"github.com/consensys/gnark-crypto/ecc/bn254/fp"
	"github.com/consensys/gnark/backend/groth16"
	groth16bn254 "github.com/consensys/gnark/backend/groth16/bn254"
	"github.com/consensys/gnark/frontend"

	"github.com/speakeasy-gno/speakeasy/internal/circuits"
	"github.com/speakeasy-gno/speakeasy/internal/note"
)

// ParseProof is the inverse of ProofBytes: -A | B | C back to a gnark proof.
func ParseProof(b []byte) (*groth16bn254.Proof, error) {
	if len(b) != 256 {
		return nil, errors.New("zk: proof must be 256 bytes")
	}
	var p groth16bn254.Proof
	var negA bn254.G1Affine
	if err := setG1(&negA, b[0:64]); err != nil {
		return nil, err
	}
	p.Ar.Neg(&negA)
	if err := setG2(&p.Bs, b[64:192]); err != nil {
		return nil, err
	}
	if err := setG1(&p.Krs, b[192:256]); err != nil {
		return nil, err
	}
	return &p, nil
}

func setG1(p *bn254.G1Affine, b []byte) error {
	if err := p.X.SetBytesCanonical(b[0:32]); err != nil {
		return err
	}
	if err := p.Y.SetBytesCanonical(b[32:64]); err != nil {
		return err
	}
	if !p.IsOnCurve() {
		return errors.New("zk: G1 point not on curve")
	}
	return nil
}

func setG2(p *bn254.G2Affine, b []byte) error {
	for i, e := range [][2]*fp.Element{{&p.X.A1, &p.X.A0}, {&p.Y.A1, &p.Y.A0}} {
		for j, f := range e {
			off := i*64 + j*32
			if err := f.SetBytesCanonical(b[off : off+32]); err != nil {
				return err
			}
		}
	}
	if !p.IsOnCurve() || !p.IsInSubGroup() {
		return errors.New("zk: G2 point invalid")
	}
	return nil
}

// VerifyWithdraw checks a withdrawal proof off-chain, as the realm would.
// Relayers run it before spending any gas on a request.
func VerifyWithdraw(vk groth16.VerifyingKey, proof []byte, pub WithdrawPublic) error {
	p, err := ParseProof(proof)
	if err != nil {
		return err
	}
	w, err := frontend.NewWitness(&circuits.Withdraw{
		Root: pub.Root, NullifierHash: pub.NullifierHash,
		Recipient: note.AddressField(pub.Recipient), Relayer: note.AddressField(pub.Relayer), Fee: pub.Fee,
		AssocRoot: pub.AssocRoot,
	}, ecc.BN254.ScalarField(), frontend.PublicOnly())
	if err != nil {
		return err
	}
	return groth16.Verify(p, vk, w)
}

// VerifyTransact checks a vault proof off-chain against the public inputs
// the realm would build.
func VerifyTransact(vk groth16.VerifyingKey, proof []byte, pub TransactPublic) error {
	p, err := ParseProof(proof)
	if err != nil {
		return err
	}
	mode := 0
	if pub.LabelMode {
		mode = 1
	}
	a := &circuits.Transact{Root: pub.Root, PublicAmount: pub.PublicAmount, ExtDataHash: pub.ExtDataHash,
		DepositLabel: pub.DepositLabel, LabelMode: mode, AssocRoot: pub.AssocRoot}
	for i := range a.InNullifier {
		a.InNullifier[i] = pub.InNullifier[i]
	}
	for i := range a.OutCommitment {
		a.OutCommitment[i] = pub.OutCommitment[i]
	}
	setCipher(a, pub.OutCipher)
	w, err := frontend.NewWitness(a, ecc.BN254.ScalarField(), frontend.PublicOnly())
	if err != nil {
		return err
	}
	return groth16.Verify(p, vk, w)
}
