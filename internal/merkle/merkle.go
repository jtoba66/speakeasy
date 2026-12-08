// Package merkle implements the Poseidon2 note-commitment tree shared by
// the circuits and the off-chain tools. The pool realm never hashes: it stores
// roots and checks proofs that were built against this exact tree.
package merkle

import (
	"errors"
	"math/big"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr/poseidon2"
)

// Depth is the number of levels; the tree holds 2^Depth leaves.
const Depth = 20

// EmptyLeaf is the value of an unused leaf slot.
var EmptyLeaf = fr.Element{}

// Poseidon2 parameters: width 2, 8 full and 56 partial rounds, the
// instance the Poseidon2 paper recommends for BN254 at 128-bit security
// with its margin (gnark's convenience default is 6/50, the paper's
// minimum before margin). The circuit uses the same numbers; the round
// keys derive from them deterministically on both sides.
const (
	Width         = 2
	FullRounds    = 8
	PartialRounds = 56
)

var perm = poseidon2.NewPermutation(Width, FullRounds, PartialRounds)

// Hash2 is the node hash: Poseidon2 2-to-1 compression with feed-forward,
// matching circuits.hash2.
func Hash2(l, r fr.Element) fr.Element {
	x := [2]fr.Element{l, r}
	if err := perm.Permutation(x[:]); err != nil {
		panic(err)
	}
	var out fr.Element
	out.Add(&x[1], &r)
	return out
}

// NullifierTag domain-separates nullifier hashes from tree nodes and
// commitments.
var NullifierTag = fr.NewElement(0x6e756c6c) // "null"

// NkTag derives the nullifier key from a spending key: nk = H(sk, tag).
// Nullifiers use nk, so a viewing key (which includes nk but not sk) can
// tell which notes were spent without being able to spend them.
var NkTag = fr.NewElement(0x6e6b) // "nk"

// AkTag derives the authorizing key ak = H(sk, tag). A vault owner key is
// H(ak, nk), so a viewing key (ak, nk) provably belongs to its address.
var AkTag = fr.NewElement(0x616b) // "ak"

// EncTag derives a vault account's note-decryption scalar e = H(sk, tag).
var EncTag = fr.NewElement(0x656e63) // "enc"

// Hash1 hashes a single field element (nullifier hashes).
func Hash1(x fr.Element) fr.Element { return Hash2(x, NullifierTag) }

var zeros [Depth + 1]fr.Element

func init() {
	zeros[0] = EmptyLeaf
	for i := 1; i <= Depth; i++ {
		zeros[i] = Hash2(zeros[i-1], zeros[i-1])
	}
}

// Zero returns the root of an empty subtree of the given height.
func Zero(level int) fr.Element { return zeros[level] }

// Tree is a sparse append-only tree. It keeps every leaf so it can produce
// paths for any index; fine for a wallet-sized mirror of the pool.
type Tree struct {
	levels []map[uint64]fr.Element
	next   uint64
}

func New() *Tree {
	t := &Tree{levels: make([]map[uint64]fr.Element, Depth+1)}
	for i := range t.levels {
		t.levels[i] = map[uint64]fr.Element{}
	}
	return t
}

func (t *Tree) node(level int, idx uint64) fr.Element {
	if v, ok := t.levels[level][idx]; ok {
		return v
	}
	return zeros[level]
}

// Leaf returns the leaf at idx (EmptyLeaf if unset).
func (t *Tree) Leaf(idx uint64) fr.Element { return t.node(0, idx) }

// Root returns the current root.
func (t *Tree) Root() fr.Element { return t.node(Depth, 0) }

// NextIndex is the index the next inserted leaf will take.
func (t *Tree) NextIndex() uint64 { return t.next }

// Path returns the sibling at every level for leaf idx, bottom-up.
func (t *Tree) Path(idx uint64) [Depth]fr.Element {
	var sib [Depth]fr.Element
	for l := 0; l < Depth; l++ {
		sib[l] = t.node(l, idx^1)
		idx >>= 1
	}
	return sib
}

// Insert appends a leaf and returns its index.
func (t *Tree) Insert(leaf fr.Element) (uint64, error) {
	if t.next >= 1<<Depth {
		return 0, errors.New("merkle: tree full")
	}
	idx := t.next
	t.levels[0][idx] = leaf
	cur, i := leaf, idx
	for l := 0; l < Depth; l++ {
		if i&1 == 0 {
			cur = Hash2(cur, t.node(l, i^1))
		} else {
			cur = Hash2(t.node(l, i^1), cur)
		}
		i >>= 1
		t.levels[l+1][i] = cur
	}
	t.next++
	return idx, nil
}

// RootFromPath recomputes a root from a leaf, its index and its siblings.
func RootFromPath(leaf fr.Element, idx uint64, sib [Depth]fr.Element) fr.Element {
	cur := leaf
	for l := 0; l < Depth; l++ {
		if idx&1 == 0 {
			cur = Hash2(cur, sib[l])
		} else {
			cur = Hash2(sib[l], cur)
		}
		idx >>= 1
	}
	return cur
}

// ToBig converts a field element to *big.Int.
func ToBig(e fr.Element) *big.Int { var b big.Int; return e.BigInt(&b) }
