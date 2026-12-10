package ceremony

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/note"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// A full two-party ceremony on the real circuits, then proofs with the keys.
func TestCeremony(t *testing.T) {
	// ~5 minutes; run with SPEAKEASY_CEREMONY_TEST=1.
	if os.Getenv("SPEAKEASY_CEREMONY_TEST") == "" {
		t.Skip("slow: set SPEAKEASY_CEREMONY_TEST=1 to run a full ceremony")
	}
	dir := t.TempDir()
	for i := 0; i < 2; i++ {
		if _, _, err := Contribute1(dir); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Seal1(dir, []byte("test beacon 1")); err != nil {
		t.Fatal(err)
	}
	keys := map[string]*zk.Keys{}
	for _, c := range Circuits {
		for i := 0; i < 2; i++ {
			if _, _, err := Contribute2(dir, c); err != nil {
				t.Fatal(err)
			}
		}
		k, err := Seal2(dir, c, []byte("test beacon 2"))
		if err != nil {
			t.Fatal(err)
		}
		keys[c] = k
	}

	// Keys must round-trip through the on-disk format the CLI and web use.
	kdir := t.TempDir()
	for name, k := range keys {
		if err := k.Save(kdir, name); err != nil {
			t.Fatal(err)
		}
		if keys[name], _ = zk.Load(kdir, name); keys[name] == nil {
			t.Fatal("reload failed")
		}
	}

	tree := merkle.New()
	n, _ := note.New()
	if _, _, _, err := zk.ProveInsert(keys[zk.Insert], tree, []fr.Element{n.Commitment()}, "g1inserter"); err != nil {
		t.Fatalf("insert proof with ceremony keys: %v", err)
	}
	if _, _, err := zk.ProveWithdraw(keys[zk.Withdraw], tree, n, 0, "g1a", "g1b", 5, nil); err != nil {
		t.Fatalf("withdraw proof with ceremony keys: %v", err)
	}

	// Tampering with any contribution must break verification.
	f := filepath.Join(dir, zk.Withdraw, "0001.ph2")
	raw, _ := os.ReadFile(f)
	raw[len(raw)/2] ^= 1
	os.WriteFile(f, raw, 0o644)
	if _, err := Seal2(dir, zk.Withdraw, []byte("test beacon 2")); err == nil {
		t.Fatal("tampered transcript verified")
	}
}
