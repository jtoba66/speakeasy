package zk

import (
	"errors"
	"fmt"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark/frontend"

	"github.com/speakeasy-gno/speakeasy/internal/circuits"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/note"
)

func vars(s [merkle.Depth]fr.Element) (out [merkle.Depth]frontend.Variable) {
	for i := range s {
		out[i] = s[i]
	}
	return
}

// ProveInsert appends up to circuits.Batch leaves to t (in order) and
// proves the update for inserter (the g1 address that will submit it; the
// proof is valid only from that caller). The tree is modified; on error
// the caller should resync. Leaves must be non-zero.
func ProveInsert(k *Keys, t *merkle.Tree, leaves []fr.Element, inserter string) (start uint64, newRoot fr.Element, proof []byte, err error) {
	if len(leaves) == 0 || len(leaves) > circuits.Batch {
		return 0, newRoot, nil, fmt.Errorf("zk: insert batch must hold 1..%d leaves, got %d", circuits.Batch, len(leaves))
	}
	start = t.NextIndex()
	old := t.Root()
	c := &circuits.Insert{OldRoot: old, Start: start, Inserter: note.AddressField(inserter)}
	for i := 0; i < circuits.Batch; i++ {
		idx := start + uint64(i)
		c.Siblings[i] = vars(t.Path(idx))
		if i < len(leaves) {
			if leaves[i].IsZero() {
				return 0, newRoot, nil, errors.New("zk: zero leaf")
			}
			c.Leaves[i] = leaves[i]
			if _, err = t.Insert(leaves[i]); err != nil {
				return
			}
		} else {
			c.Leaves[i] = 0
		}
	}
	newRoot = t.Root()
	c.NewRoot = newRoot
	proof, err = k.Prove(c)
	return
}

// WithdrawPublic are the public inputs of a withdrawal.
type WithdrawPublic struct {
	Root          fr.Element
	NullifierHash fr.Element
	Recipient     string
	Relayer       string
	Fee           int64
	AssocRoot     fr.Element
}

// Assoc is an association set and the note's position in it.
type Assoc struct {
	Tree  *merkle.Tree
	Index uint64
}

// ProveWithdraw proves ownership of n at index idx against t's current
// root. assoc is the association set to prove membership in; nil means the
// pool has no provider and the pool tree itself is used.
func ProveWithdraw(k *Keys, t *merkle.Tree, n note.Note, idx uint64, recipient, relayer string, fee int64, assoc *Assoc) (WithdrawPublic, []byte, error) {
	if assoc == nil {
		assoc = &Assoc{Tree: t, Index: idx}
	}
	pub := WithdrawPublic{Root: t.Root(), NullifierHash: n.NullifierHash(), Recipient: recipient, Relayer: relayer, Fee: fee, AssocRoot: assoc.Tree.Root()}
	proof, err := k.Prove(&circuits.Withdraw{
		Root: pub.Root, NullifierHash: pub.NullifierHash,
		Recipient: note.AddressField(recipient), Relayer: note.AddressField(relayer), Fee: fee, AssocRoot: pub.AssocRoot,
		Nullifier: n.Nullifier, Secret: n.Secret, Index: idx, Siblings: vars(t.Path(idx)),
		AssocIndex: assoc.Index, AssocSiblings: vars(assoc.Tree.Path(assoc.Index)),
	})
	return pub, proof, err
}
