package asp

import (
	"path/filepath"
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
)

func TestBuildLoad(t *testing.T) {
	s, err := Build([]fr.Element{fr.NewElement(1), fr.NewElement(2)})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "set.json")
	if err := s.Save(p); err != nil {
		t.Fatal(err)
	}
	l, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Tree(); err != nil {
		t.Fatal(err)
	}
	l.Leaves = l.Leaves[:1]
	if _, err := l.Tree(); err == nil {
		t.Fatal("accepted leaves that do not match the root")
	}
}
