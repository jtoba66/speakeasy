// Package asp handles association sets (Privacy Pools): a provider
// publishes a tree of deposit commitments it vouches for, and a withdrawal
// proves its deposit is in that tree without revealing which one it is.
package asp

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
)

// Set is the published form of an association set: its root and leaves,
// in tree order, as hex. The provider hosts it at the URI it publishes on
// chain; anyone can rebuild the tree and check the root.
type Set struct {
	Root   string   `json:"root"`
	Leaves []string `json:"leaves"`
}

// Build makes a set from commitments, in order.
func Build(leaves []fr.Element) (*Set, error) {
	t := merkle.New()
	s := &Set{}
	for _, l := range leaves {
		if _, err := t.Insert(l); err != nil {
			return nil, err
		}
		b := l.Bytes()
		s.Leaves = append(s.Leaves, hex.EncodeToString(b[:]))
	}
	r := t.Root()
	rb := r.Bytes()
	s.Root = hex.EncodeToString(rb[:])
	return s, nil
}

// Tree rebuilds the set's tree and checks it against the claimed root.
func (s *Set) Tree() (*merkle.Tree, error) {
	t := merkle.New()
	for i, h := range s.Leaves {
		b, err := hex.DecodeString(h)
		if err != nil || len(b) != 32 {
			return nil, fmt.Errorf("asp: bad leaf %d", i)
		}
		var e fr.Element
		if err := e.SetBytesCanonical(b); err != nil {
			return nil, err
		}
		if _, err := t.Insert(e); err != nil {
			return nil, err
		}
	}
	r := t.Root()
	rb := r.Bytes()
	if hex.EncodeToString(rb[:]) != strings.ToLower(s.Root) {
		return nil, errors.New("asp: leaves do not match the set's root")
	}
	return t, nil
}

// Load reads a set from a file path or an http(s) URL.
func Load(src string) (*Set, error) {
	var r io.Reader
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		cl := &http.Client{Timeout: 30 * time.Second}
		resp, err := cl.Get(src)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("asp: %s: HTTP %d", src, resp.StatusCode)
		}
		r = io.LimitReader(resp.Body, 256<<20)
	} else {
		f, err := os.Open(src)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	var s Set
	if err := json.NewDecoder(r).Decode(&s); err != nil {
		return nil, fmt.Errorf("asp: %w", err)
	}
	return &s, nil
}

// Save writes a set as JSON.
func (s *Set) Save(path string) error {
	b, err := json.MarshalIndent(s, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
