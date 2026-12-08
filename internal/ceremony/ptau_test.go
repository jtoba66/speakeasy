package ceremony

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/consensys/gnark/backend/groth16/bn254/mpcsetup"
	cs "github.com/consensys/gnark/constraint/bn254"
	"github.com/consensys/gnark/frontend"
	r1csb "github.com/consensys/gnark/frontend/cs/r1cs"
)

func smallSRS(t *testing.T, n uint64) mpcsetup.SrsCommons {
	t.Helper()
	p := mpcsetup.NewPhase1(n)
	p.Contribute()
	srs, err := mpcsetup.VerifyPhase1(n, []byte("beacon"), p)
	if err != nil {
		t.Fatal(err)
	}
	return srs
}

func TestPtauRoundTripAndTruncate(t *testing.T) {
	srs := smallSRS(t, 16)
	if err := CheckSRS(&srs); err != nil {
		t.Fatalf("valid SRS rejected: %v", err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "test.ptau")
	if err := WritePtau(path, &srs); err != nil {
		t.Fatal(err)
	}
	// A 2^4 file serves a 2^3 domain: the prefix of the powers.
	got, err := ReadPtau(path, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.G1.Tau) != 15 || len(got.G2.Tau) != 8 || !got.G1.Tau[14].Equal(&srs.G1.Tau[14]) || !got.G2.Beta.Equal(&srs.G2.Beta) {
		t.Fatal("decoded SRS differs from the original prefix")
	}
	if err := CheckSRS(got); err != nil {
		t.Fatalf("truncated SRS rejected: %v", err)
	}
	if _, err := ImportPtau(dir, path, 8); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "srs.bin")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPtau(path, 32); err == nil {
		t.Fatal("accepted a file smaller than the domain")
	}
}

func TestCheckSRSRejectsTampering(t *testing.T) {
	srs := smallSRS(t, 8)
	srs.G1.Tau[5], srs.G1.Tau[6] = srs.G1.Tau[6], srs.G1.Tau[5]
	if CheckSRS(&srs) == nil {
		t.Fatal("swapped powers accepted")
	}
	srs = smallSRS(t, 8)
	other := smallSRS(t, 8)
	srs.G2.Beta = other.G2.Beta
	if CheckSRS(&srs) == nil {
		t.Fatal("mismatched beta accepted")
	}
	srs = smallSRS(t, 8)
	srs.G1.AlphaTau[3] = other.G1.AlphaTau[3]
	if CheckSRS(&srs) == nil {
		t.Fatal("foreign alpha power accepted")
	}
	// Degenerate: τ = 0 (every power after the first is infinity) passes
	// every ratio check, so it must be rejected explicitly.
	srs = smallSRS(t, 8)
	for i := 1; i < len(srs.G1.Tau); i++ {
		srs.G1.Tau[i].SetInfinity()
	}
	for i := 1; i < len(srs.G2.Tau); i++ {
		srs.G2.Tau[i].SetInfinity()
	}
	for i := 1; i < len(srs.G1.AlphaTau); i++ {
		srs.G1.AlphaTau[i].SetInfinity()
		srs.G1.BetaTau[i].SetInfinity()
	}
	if CheckSRS(&srs) == nil {
		t.Fatal("tau = 0 accepted")
	}
}

// testdata/snarkjs_pot4.ptau was made by snarkjs 0.7 (the reference
// implementation behind the public Perpetual Powers of Tau files):
// powersoftau new bn128 4, one contribution, a beacon, prepare phase2.
// Importing it proves the decoder matches the real format, and phase 2
// can be initialized from it.
func TestImportSnarkjsPtau(t *testing.T) {
	if h, err := FileHash("testdata/snarkjs_pot4.ptau"); err != nil || len(h) != 128 {
		t.Fatalf("file hash: %q %v", h, err)
	}
	srs, err := ReadPtau("testdata/snarkjs_pot4.ptau", 16)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSRS(srs); err != nil {
		t.Fatalf("snarkjs ptau failed consistency checks: %v", err)
	}
	if _, err := ReadPtau("testdata/snarkjs_pot4.ptau", 8); err != nil {
		t.Fatal(err)
	}
}

type square struct {
	X frontend.Variable
	Y frontend.Variable `gnark:",public"`
}

func (c *square) Define(api frontend.API) error {
	api.AssertIsEqual(api.Mul(c.X, c.X), c.Y)
	return nil
}

// Phase 2 on top of the snarkjs phase 1 yields working Groth16 keys.
func TestPhase2FromSnarkjsPtau(t *testing.T) {
	srs, err := ReadPtau("testdata/snarkjs_pot4.ptau", 16)
	if err != nil {
		t.Fatal(err)
	}
	ccs, err := frontend.Compile(ecc.BN254.ScalarField(), r1csb.NewBuilder, &square{})
	if err != nil {
		t.Fatal(err)
	}
	r := ccs.(*cs.R1CS)
	var p mpcsetup.Phase2
	p.Initialize(r, srs)
	p.Contribute()
	pk, vk, err := mpcsetup.VerifyPhase2(r, srs, []byte("beacon"), &p)
	if err != nil {
		t.Fatal(err)
	}
	w, _ := frontend.NewWitness(&square{X: 3, Y: 9}, ecc.BN254.ScalarField())
	proof, err := groth16.Prove(ccs, pk, w)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := w.Public()
	if err := groth16.Verify(proof, vk, pub); err != nil {
		t.Fatalf("proof from ceremony keys rejected: %v", err)
	}
	bad, _ := frontend.NewWitness(&square{Y: 10}, ecc.BN254.ScalarField(), frontend.PublicOnly())
	if groth16.Verify(proof, vk, bad) == nil {
		t.Fatal("proof verified against a wrong statement")
	}
}
