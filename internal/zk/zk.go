// Package zk wraps gnark: key setup, proving, and the byte layouts the Gno
// verifier reads.
//
// Proof layout (256 bytes): -A (G1, 64) | B (G2, 128) | C (G1, 64).
// G1 is x|y, G2 is x.imag|x.real|y.imag|y.real (EIP-197), all 32-byte
// big-endian. A is negated off-chain so the realm needs no field arithmetic:
//
//	e(-A,B) · e(α,β) · e(L,γ) · e(C,δ) == 1,  L = K0 + Σ xᵢ·Kᵢ
package zk

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/consensys/gnark-crypto/ecc"
	bn254 "github.com/consensys/gnark-crypto/ecc/bn254"
	"github.com/consensys/gnark/backend/groth16"
	groth16bn254 "github.com/consensys/gnark/backend/groth16/bn254"
	"github.com/consensys/gnark/constraint"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/frontend/cs/r1cs"

	"github.com/speakeasy-gno/speakeasy/internal/circuits"
)

// Circuit names double as key file stems and Gno identifiers.
const (
	Insert   = "insert"
	Withdraw = "withdraw"
	Transact = "transact"
)

// Keys holds a compiled circuit with its proving and verifying keys.
type Keys struct {
	CS constraint.ConstraintSystem
	PK groth16.ProvingKey
	VK groth16.VerifyingKey
}

func template(name string) (frontend.Circuit, error) {
	switch name {
	case Insert:
		return &circuits.Insert{}, nil
	case Withdraw:
		return &circuits.Withdraw{}, nil
	case Transact:
		return &circuits.Transact{}, nil
	}
	return nil, fmt.Errorf("zk: unknown circuit %q", name)
}

// Compile builds the constraint system for a circuit.
func Compile(name string) (constraint.ConstraintSystem, error) {
	c, err := template(name)
	if err != nil {
		return nil, err
	}
	return frontend.Compile(ecc.BN254.ScalarField(), r1cs.NewBuilder, c)
}

// Setup runs a single-party Groth16 setup. DEVELOPMENT ONLY: whoever runs it
// knows the toxic waste and could forge proofs. Production keys must come
// from a multi-party ceremony.
func Setup(name string) (*Keys, error) {
	cs, err := Compile(name)
	if err != nil {
		return nil, err
	}
	pk, vk, err := groth16.Setup(cs)
	if err != nil {
		return nil, err
	}
	if n := len(vk.(*groth16bn254.VerifyingKey).CommitmentKeys); n != 0 {
		return nil, fmt.Errorf("zk: %s uses %d commitments; the Gno verifier supports none", name, n)
	}
	return &Keys{CS: cs, PK: pk, VK: vk}, nil
}

// Save writes <dir>/<name>.{r1cs,pk,vk}. The proving key is a raw memory
// dump: loading it skips curve-point validation, which takes ~40s in a
// browser. That is safe because a corrupted key can only produce proofs
// the chain rejects.
func (k *Keys) Save(dir, name string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	write := func(ext string, f func(io.Writer) error) error {
		file, err := os.Create(filepath.Join(dir, name+"."+ext))
		if err != nil {
			return err
		}
		if err := f(file); err != nil {
			file.Close()
			return err
		}
		return file.Close()
	}
	wt := func(w io.WriterTo) func(io.Writer) error {
		return func(out io.Writer) error { _, err := w.WriteTo(out); return err }
	}
	if err := write("r1cs", wt(k.CS)); err != nil {
		return err
	}
	if err := write("vk", wt(k.VK)); err != nil {
		return err
	}
	return write("pk", k.PK.(*groth16bn254.ProvingKey).WriteDump)
}

// Load reads keys written by Save.
func Load(dir, name string) (*Keys, error) {
	read := func(ext string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name+"."+ext)) }
	r1cs, err := read("r1cs")
	if err != nil {
		return nil, err
	}
	pk, err := read("pk")
	if err != nil {
		return nil, err
	}
	vk, err := read("vk")
	if err != nil {
		return nil, err
	}
	return LoadBytes(name, r1cs, pk, vk)
}

// LoadBytes builds Keys from the three files' contents.
func LoadBytes(name string, r1cs, pk, vk []byte) (*Keys, error) {
	k := &Keys{
		CS: groth16.NewCS(ecc.BN254),
		PK: groth16.NewProvingKey(ecc.BN254),
		VK: groth16.NewVerifyingKey(ecc.BN254),
	}
	if _, err := k.CS.ReadFrom(bytes.NewReader(r1cs)); err != nil {
		return nil, fmt.Errorf("zk: read %s.r1cs: %w", name, err)
	}
	if err := k.PK.(*groth16bn254.ProvingKey).ReadDump(bytes.NewReader(pk)); err != nil {
		return nil, fmt.Errorf("zk: read %s.pk: %w", name, err)
	}
	if _, err := k.VK.ReadFrom(bytes.NewReader(vk)); err != nil {
		return nil, fmt.Errorf("zk: read %s.vk: %w", name, err)
	}
	if err := checkPK(k); err != nil {
		return nil, fmt.Errorf("zk: %s.pk: %w", name, err)
	}
	return k, nil
}

// checkPK guards against a tampered proving key. The raw dump skips point
// validation for speed; a key whose δ is the point at infinity would still
// yield proofs the chain accepts, but without the randomisation that makes
// them zero-knowledge (two proofs of the same witness would be identical).
// So δ must match the verifying key's δ and be a real point.
func checkPK(k *Keys) error {
	pk := k.PK.(*groth16bn254.ProvingKey)
	vk := k.VK.(*groth16bn254.VerifyingKey)
	if pk.G1.Delta.IsInfinity() || pk.G2.Delta.IsInfinity() || !pk.G1.Delta.IsOnCurve() || !pk.G2.Delta.IsOnCurve() {
		return errors.New("delta is not a valid point (tampered key)")
	}
	if !pk.G2.Delta.Equal(&vk.G2.Delta) {
		return errors.New("delta differs from the verifying key (tampered or mismatched key)")
	}
	return nil
}

// Prove creates a proof for a fully assigned circuit, checks it with gnark's
// own verifier, and returns it in the Gno layout.
func (k *Keys) Prove(assignment frontend.Circuit) ([]byte, error) {
	w, err := frontend.NewWitness(assignment, ecc.BN254.ScalarField())
	if err != nil {
		return nil, err
	}
	p, err := groth16.Prove(k.CS, k.PK, w)
	if err != nil {
		return nil, err
	}
	pub, err := w.Public()
	if err != nil {
		return nil, err
	}
	if err := groth16.Verify(p, k.VK, pub); err != nil {
		return nil, fmt.Errorf("zk: self-check failed: %w", err)
	}
	return ProofBytes(p.(*groth16bn254.Proof))
}

// ProofBytes serializes a proof as -A | B | C.
func ProofBytes(p *groth16bn254.Proof) ([]byte, error) {
	if len(p.Commitments) != 0 {
		return nil, errors.New("zk: proof carries commitments")
	}
	var negA bn254.G1Affine
	negA.Neg(&p.Ar)
	var buf bytes.Buffer
	buf.Write(g1(negA))
	buf.Write(g2(p.Bs))
	buf.Write(g1(p.Krs))
	return buf.Bytes(), nil
}

func g1(p bn254.G1Affine) []byte {
	x, y := p.X.Bytes(), p.Y.Bytes()
	return append(x[:], y[:]...)
}

func g2(p bn254.G2Affine) []byte {
	out := make([]byte, 0, 128)
	for _, e := range [][32]byte{p.X.A1.Bytes(), p.X.A0.Bytes(), p.Y.A1.Bytes(), p.Y.A0.Bytes()} {
		out = append(out, e[:]...)
	}
	return out
}

// VKParts returns the verifying key in the Gno layout.
func VKParts(vk groth16.VerifyingKey) (alphaBeta, gamma, delta []byte, ic [][]byte) {
	v := vk.(*groth16bn254.VerifyingKey)
	alphaBeta = append(g1(v.G1.Alpha), g2(v.G2.Beta)...)
	gamma = g2(v.G2.Gamma)
	delta = g2(v.G2.Delta)
	for _, k := range v.G1.K {
		ic = append(ic, g1(k))
	}
	return
}

// LoadVK reads only <dir>/<name>.vk, all a relayer needs.
func LoadVK(dir, name string) (groth16.VerifyingKey, error) {
	raw, err := os.ReadFile(filepath.Join(dir, name+".vk"))
	if err != nil {
		return nil, err
	}
	vk := groth16.NewVerifyingKey(ecc.BN254)
	if _, err := vk.ReadFrom(bytes.NewReader(raw)); err != nil {
		return nil, fmt.Errorf("zk: read %s.vk: %w", name, err)
	}
	return vk, nil
}
