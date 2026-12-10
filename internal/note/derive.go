package note

import (
	"crypto/sha256"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
)

// Derived pool notes. A note made with Derive is a function of the
// shielded account's spending key, the chain, the pool and a counter, so
// the account's one backup key recovers every pool note: Scan rebuilds
// them by checking derived commitments against the pool's deposits.
//
//	k    = H(sk, PoolTag)                 one-way: k reveals nothing about sk
//	base = H(k, poolField(chain, pool))   per chain and pool: no reuse across them
//	note = (H(base, 2i), H(base, 2i+1))   nullifier, secret for counter i
//
// The pool, circuits and note format are unchanged: a derived note is an
// ordinary (nullifier, secret) pair that happens to be reproducible.

// PoolTag separates pool-note derivation from the account's other keys
// (nk, ak use their own tags).
var PoolTag = fr.NewElement(0x706f6f6c) // "pool"

// GapLimit is how many consecutive unused counters Scan tries before it
// stops, as in HD wallets: deposits that never landed leave gaps.
const GapLimit = 20

func poolField(chainID, pool string) fr.Element {
	d := sha256.Sum256([]byte("speakeasy-pool-v1\x00" + chainID + "\x00" + pool))
	d[0] = 0
	var e fr.Element
	e.SetBytes(d[:])
	return e
}

// Derive returns the pool note for counter i.
func Derive(sk fr.Element, chainID, pool string, i uint64) Note {
	base := merkle.Hash2(merkle.Hash2(sk, PoolTag), poolField(chainID, pool))
	return Note{
		Nullifier: merkle.Hash2(base, fr.NewElement(2*i)),
		Secret:    merkle.Hash2(base, fr.NewElement(2*i+1)),
	}
}

// Found is a derived note seen in the pool.
type Found struct {
	Counter uint64
	Note    Note
}

// Scan derives notes from counter 0 and returns those whose commitment
// has(cm) reports, stopping after GapLimit unused counters in a row. It
// also returns the next unused counter (past the last one found).
func Scan(sk fr.Element, chainID, pool string, has func(fr.Element) bool) ([]Found, uint64) {
	var out []Found
	next, miss := uint64(0), 0
	for i := uint64(0); miss < GapLimit; i++ {
		n := Derive(sk, chainID, pool, i)
		if has(n.Commitment()) {
			out = append(out, Found{Counter: i, Note: n})
			next, miss = i+1, 0
			continue
		}
		miss++
	}
	return out, next
}

// NextFree returns the first counter at or after from whose commitment is
// not already in the pool (has), so two devices restored from one key do
// not deposit the same note twice once they have synced.
func NextFree(sk fr.Element, chainID, pool string, from uint64, has func(fr.Element) bool) uint64 {
	for i := from; ; i++ {
		if !has(Derive(sk, chainID, pool, i).Commitment()) {
			return i
		}
	}
}
