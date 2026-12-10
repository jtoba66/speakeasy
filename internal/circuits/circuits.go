// Package circuits holds the Groth16 circuits the realms verify.
//
//	Insert:   proves newRoot is oldRoot with a batch of leaves written into
//	          the next empty slots.
//	Withdraw: (pool) proves knowledge of a note in the tree at `root`,
//	          reveals its nullifier hash, binds the recipient, relayer and
//	          fee, and proves the note is in an association set.
//	Transact: (vault) spends up to two notes and creates two, with value
//	          in, out or neither; see transact.go.
//
// Public input order matters: the realm rebuilds the same vector.
package circuits

import (
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/std/permutation/poseidon2"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
)

const Depth = merkle.Depth

// hash2 is Poseidon2 2-to-1 compression, matching merkle.Hash2.
func hash2(api frontend.API, l, r frontend.Variable) (frontend.Variable, error) {
	p, err := poseidon2.NewPoseidon2FromParameters(api, merkle.Width, merkle.FullRounds, merkle.PartialRounds)
	if err != nil {
		return nil, err
	}
	return p.Compress(l, r), nil
}

// hash1 matches merkle.Hash1: compression with the nullifier tag.
func hash1(api frontend.API, x frontend.Variable) (frontend.Variable, error) {
	return hash2(api, x, merkle.NullifierTag)
}

// root walks up from leaf; bits[l] == 1 means the node is a right child.
func root(api frontend.API, leaf frontend.Variable, bits []frontend.Variable, sib [Depth]frontend.Variable) (frontend.Variable, error) {
	cur := leaf
	for l := 0; l < Depth; l++ {
		left := api.Select(bits[l], sib[l], cur)
		right := api.Select(bits[l], cur, sib[l])
		var err error
		if cur, err = hash2(api, left, right); err != nil {
			return nil, err
		}
	}
	return cur, nil
}

// Batch is how many leaves one Insert proof appends.
const Batch = 32

// Insert circuit: appends Leaves[0..] at Start, Start+1, ... in order, and
// proves the root moved from OldRoot to NewRoot. Public: OldRoot, NewRoot,
// Start, Leaves. Unused slots are zero: inserting 0 into an empty slot
// leaves the root unchanged, so a batch shorter than Batch pads with zeros,
// and zeros must be trailing so the realm's count of real leaves matches.
type Insert struct {
	OldRoot frontend.Variable        `gnark:",public"`
	NewRoot frontend.Variable        `gnark:",public"`
	Start   frontend.Variable        `gnark:",public"`
	Leaves  [Batch]frontend.Variable `gnark:",public"`
	// Inserter is the address field of whoever submits the proof: the
	// realm fills in its caller, so a proof copied from the mempool is
	// invalid for anyone else (the inserter's reward cannot be stolen).
	Inserter frontend.Variable `gnark:",public"`

	Siblings [Batch][Depth]frontend.Variable
}

func (c *Insert) Define(api frontend.API) error {
	cur := c.OldRoot
	for i := 0; i < Batch; i++ {
		// ToBinary with Depth bits also proves Start+i < 2^Depth.
		bits := api.ToBinary(api.Add(c.Start, i), Depth)
		before, err := root(api, 0, bits, c.Siblings[i])
		if err != nil {
			return err
		}
		api.AssertIsEqual(before, cur) // slot was empty under the current root
		after, err := root(api, c.Leaves[i], bits, c.Siblings[i])
		if err != nil {
			return err
		}
		cur = after
		if i+1 < Batch {
			// Once a slot is zero, every later slot must be zero too.
			api.AssertIsEqual(api.Mul(api.IsZero(c.Leaves[i]), c.Leaves[i+1]), 0)
		}
	}
	api.AssertIsEqual(cur, c.NewRoot)
	// Bind the inserter (an otherwise unconstrained public input gets no
	// verifying-key weight; squaring it gives it one).
	api.AssertIsEqual(api.Mul(c.Inserter, c.Inserter), api.Mul(c.Inserter, c.Inserter))
	return nil
}

// Withdraw circuit. Public: Root, NullifierHash, Recipient, Relayer, Fee.
//
// A note is (nullifier, secret); its commitment is H(nullifier, secret) and
// the value revealed on spend is H(nullifier). Recipient and Relayer are
// 248-bit digests of the bech32 address strings (see note.AddressField).
type Withdraw struct {
	Root          frontend.Variable `gnark:",public"`
	NullifierHash frontend.Variable `gnark:",public"`
	Recipient     frontend.Variable `gnark:",public"`
	Relayer       frontend.Variable `gnark:",public"`
	Fee           frontend.Variable `gnark:",public"`
	// AssocRoot is an association set (Privacy Pools): a tree of deposits
	// an association-set provider vouches for. With no provider the realm
	// requires AssocRoot == Root, so the second path is the first one.
	AssocRoot frontend.Variable `gnark:",public"`

	Nullifier     frontend.Variable
	Secret        frontend.Variable
	Index         frontend.Variable
	Siblings      [Depth]frontend.Variable
	AssocIndex    frontend.Variable
	AssocSiblings [Depth]frontend.Variable
}

func (c *Withdraw) Define(api frontend.API) error {
	cm, err := hash2(api, c.Nullifier, c.Secret)
	if err != nil {
		return err
	}
	nh, err := hash1(api, c.Nullifier)
	if err != nil {
		return err
	}
	api.AssertIsEqual(nh, c.NullifierHash)
	r, err := root(api, cm, api.ToBinary(c.Index, Depth), c.Siblings)
	if err != nil {
		return err
	}
	api.AssertIsEqual(r, c.Root)
	ar, err := root(api, cm, api.ToBinary(c.AssocIndex, Depth), c.AssocSiblings)
	if err != nil {
		return err
	}
	api.AssertIsEqual(ar, c.AssocRoot)
	// Tie the bound fields into the constraint system so a proof cannot be
	// replayed with a different recipient, relayer or fee. A public input
	// that appears in no constraint gets a zero verifying-key point and is
	// not bound at all; squaring each one gives it a real constraint.
	// withdraw_test.go checks that tampering with any of them fails.
	for _, v := range []frontend.Variable{c.Recipient, c.Relayer, c.Fee} {
		sq := api.Mul(v, v)
		api.AssertIsEqual(sq, api.Mul(v, v))
	}
	return nil
}
