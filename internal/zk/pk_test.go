package zk

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	groth16bn254 "github.com/consensys/gnark/backend/groth16/bn254"
)

// A proving key whose δ was zeroed (which would strip proof randomisation)
// is refused on load.
func TestTamperedProvingKeyRefused(t *testing.T) {
	k, err := Setup(Withdraw)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := k.Save(dir, Withdraw); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, Withdraw); err != nil {
		t.Fatalf("honest key refused: %v", err)
	}
	pk := k.PK.(*groth16bn254.ProvingKey)
	pk.G1.Delta.SetInfinity()
	pk.G2.Delta.SetInfinity()
	var buf bytes.Buffer
	if err := pk.WriteDump(&buf); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, Withdraw+".pk"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, Withdraw); err == nil {
		t.Fatal("tampered proving key accepted")
	}
}
