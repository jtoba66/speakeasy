// Package note defines shielded notes and the field encodings shared with
// the realms.
package note

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
)

const prefix = "speakeasy-note-v1-"

// Note is a (nullifier, secret) pair. Whoever holds it can spend it.
type Note struct {
	Nullifier fr.Element
	Secret    fr.Element
}

// New draws a fresh random note.
func New() (Note, error) {
	var n Note
	if _, err := n.Nullifier.SetRandom(); err != nil {
		return n, err
	}
	if _, err := n.Secret.SetRandom(); err != nil {
		return n, err
	}
	return n, nil
}

// Commitment is the leaf inserted into the tree.
func (n Note) Commitment() fr.Element { return merkle.Hash2(n.Nullifier, n.Secret) }

// NullifierHash is revealed when the note is spent.
func (n Note) NullifierHash() fr.Element { return merkle.Hash1(n.Nullifier) }

// String encodes the note for backup. Treat it like a private key.
func (n Note) String() string {
	a, b := n.Nullifier.Bytes(), n.Secret.Bytes()
	return prefix + hex.EncodeToString(a[:]) + hex.EncodeToString(b[:])
}

// Parse decodes a note produced by String.
func Parse(s string) (Note, error) {
	var n Note
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, prefix) {
		return n, errors.New("note: missing prefix")
	}
	raw, err := hex.DecodeString(strings.TrimPrefix(s, prefix))
	if err != nil || len(raw) != 64 {
		return n, fmt.Errorf("note: bad encoding")
	}
	if err := n.Nullifier.SetBytesCanonical(raw[:32]); err != nil {
		return n, err
	}
	if err := n.Secret.SetBytesCanonical(raw[32:]); err != nil {
		return n, err
	}
	if n.Secret == merkle.NullifierTag {
		// Such a note's commitment would equal its nullifier hash, publishing
		// the deposit on spend. New never draws it; refuse it on import.
		return n, errors.New("note: secret collides with the nullifier tag")
	}
	return n, nil
}

// AddressField maps a bech32 address string to a field element: SHA-256 of
// the string with the first byte cleared (248 bits, always below the field
// modulus). The realm computes the same value with the native sha256.
func AddressField(addr string) fr.Element {
	d := sha256.Sum256([]byte(addr))
	d[0] = 0
	var e fr.Element
	e.SetBytes(d[:])
	return e
}
