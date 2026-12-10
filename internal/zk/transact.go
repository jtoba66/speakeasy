package zk

import (
	"errors"
	"math/big"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/circuits"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
)

// Spend is a note being spent: its contents, owner key and leaf index,
// and (with an association set) its label's index in the set.
type Spend struct {
	Note       shielded.Note
	SK         fr.Element
	Index      uint64
	AssocIndex uint64
}

// TransactPublic are the public inputs of a Transact proof, in order.
type TransactPublic struct {
	Root          fr.Element
	PublicAmount  fr.Element
	ExtDataHash   fr.Element
	InNullifier   [circuits.Ins]fr.Element
	OutCommitment [circuits.Outs]fr.Element
	DepositLabel  fr.Element
	LabelMode     bool
	AssocRoot     fr.Element
	// OutCipher are the outputs' encryptions, proved in the circuit; Enc is
	// the same as bytes (ExtData.Enc, what the realm stores).
	OutCipher [circuits.Outs][circuits.CipherFields]fr.Element
	Enc       [circuits.Outs][]byte
}

// TransactOpts are the label and association-set parameters: the realm
// decides LabelMode (provider vault) and DepositLabel (deposits only);
// Assoc is the provider's label tree for withdrawals while it is active.
type TransactOpts struct {
	DepositLabel fr.Element
	LabelMode    bool
	Assoc        *merkle.Tree
}

// ProveTransact proves spending up to two notes into two outputs against
// t's current root, each output encrypted (in the proof) to its recipient
// in to. Missing inputs are zero-value dummies with random keys (their
// nullifiers are random, so they never collide). ext.Enc is filled in with
// the ciphertexts; pub.Enc returns them.
func ProveTransact(k *Keys, t *merkle.Tree, spends []Spend, outs [circuits.Outs]shielded.Note, to [circuits.Outs]shielded.Address, ext shielded.ExtData, opts TransactOpts) (TransactPublic, []byte, error) {
	c, pub, err := TransactWitness(t, spends, outs, to, ext, opts)
	if err != nil {
		return pub, nil, err
	}
	proof, err := k.Prove(c)
	return pub, proof, err
}

// TransactWitness builds the full circuit assignment and public inputs for
// a Transact proof, after the same checks ProveTransact makes.
func TransactWitness(t *merkle.Tree, spends []Spend, outs [circuits.Outs]shielded.Note, to [circuits.Outs]shielded.Address, ext shielded.ExtData, opts TransactOpts) (*circuits.Transact, TransactPublic, error) {
	var pub TransactPublic
	if len(spends) > circuits.Ins {
		return nil, pub, errors.New("zk: at most two inputs")
	}
	// Encrypt each output to its recipient with a fresh ephemeral scalar;
	// the circuit re-derives the ciphertext from the same witness.
	var ephem [circuits.Outs]fr.Element
	for j, o := range outs {
		if o.PubKey != to[j].PubKey {
			return nil, pub, errors.New("zk: an output's owner key must be its recipient's address")
		}
		if _, err := ephem[j].SetRandom(); err != nil {
			return nil, pub, err
		}
		pub.OutCipher[j] = shielded.CipherElems(o, to[j], ephem[j])
		pub.Enc[j] = shielded.EncryptWith(o, to[j], ephem[j])
		ext.Enc[j] = pub.Enc[j]
	}
	if err := ext.Validate(); err != nil {
		return nil, pub, err
	}
	// sum(in) + extAmount - fee == sum(out), checked here for a clear error
	// (in big integers: the circuit's 64-bit range checks are authoritative,
	// this must never wrap).
	sum := new(big.Int)
	for _, s := range spends {
		sum.Add(sum, new(big.Int).SetUint64(s.Note.Amount))
	}
	sum.Add(sum, big.NewInt(ext.ExtAmount))
	sum.Sub(sum, big.NewInt(ext.Fee))
	for _, o := range outs {
		sum.Sub(sum, new(big.Int).SetUint64(o.Amount))
	}
	if sum.Sign() != 0 {
		return nil, pub, errors.New("zk: inputs + external amount - fee must equal outputs")
	}
	if ext.ExtAmount > 0 && opts.DepositLabel.IsZero() {
		return nil, pub, errors.New("zk: a deposit needs a label")
	}
	if ext.ExtAmount <= 0 && !opts.DepositLabel.IsZero() {
		return nil, pub, errors.New("zk: only deposits carry a deposit label")
	}
	pub.Root = t.Root()
	pub.PublicAmount = ext.PublicAmount()
	pub.ExtDataHash = ext.Hash()
	pub.DepositLabel = opts.DepositLabel
	pub.LabelMode = opts.LabelMode
	mode := 0
	if opts.LabelMode {
		mode = 1
	}
	assoc := opts.Assoc
	if assoc != nil {
		pub.AssocRoot = assoc.Root()
	} else {
		assoc = merkle.New() // unused paths; AssocRoot stays 0
	}
	c := &circuits.Transact{Root: pub.Root, PublicAmount: pub.PublicAmount, ExtDataHash: pub.ExtDataHash,
		DepositLabel: pub.DepositLabel, LabelMode: mode, AssocRoot: pub.AssocRoot}
	setCipher(c, pub.OutCipher)
	// Dummy inputs take the transaction's label, so nothing stands out.
	label := opts.DepositLabel
	for _, s := range spends {
		if s.Note.Amount > 0 {
			label = s.Note.Label
		}
	}
	for i := 0; i < circuits.Ins; i++ {
		var s Spend
		if i < len(spends) {
			s = spends[i]
		} else {
			// Dummy: zero amount, random key and blinding, index 0.
			if _, err := s.SK.SetRandom(); err != nil {
				return nil, pub, err
			}
			if _, err := s.Note.Blinding.SetRandom(); err != nil {
				return nil, pub, err
			}
			s.Note.PubKey = shielded.OwnerKey(s.SK)
			s.Note.Label = label
		}
		if opts.LabelMode && s.Note.Amount > 0 && s.Note.Label != label {
			return nil, pub, errors.New("zk: in label mode, inputs must share one label")
		}
		if opts.Assoc != nil && s.Note.Amount > 0 && (s.AssocIndex >= assoc.NextIndex() || assoc.Leaf(s.AssocIndex) != s.Note.Label) {
			return nil, pub, errors.New("zk: input label is not in the association set")
		}
		cm := s.Note.Commitment()
		pub.InNullifier[i] = shielded.Nullifier(cm, s.Index, merkle.Hash2(s.SK, merkle.NkTag))
		c.InNullifier[i] = pub.InNullifier[i]
		c.InAmount[i] = s.Note.Amount
		c.InSK[i] = s.SK
		c.InBlinding[i] = s.Note.Blinding
		c.InLabel[i] = s.Note.Label
		c.InPathIndex[i] = s.Index
		c.InPath[i] = vars(t.Path(s.Index))
		c.InAssocIndex[i] = s.AssocIndex
		c.InAssocPath[i] = vars(assoc.Path(s.AssocIndex))
		if s.Note.Amount > 0 && (s.Index >= t.NextIndex() || t.Leaf(s.Index) != cm) {
			return nil, pub, errors.New("zk: input note is not at its index in the tree")
		}
	}
	for j, o := range outs {
		pub.OutCommitment[j] = o.Commitment()
		c.OutCommitment[j] = pub.OutCommitment[j]
		c.OutAmount[j] = o.Amount
		c.OutInner[j] = to[j].Inner
		c.OutEncX[j] = to[j].Enc.X
		c.OutEncY[j] = to[j].Enc.Y
		c.OutEphem[j] = ephem[j]
		c.OutBlinding[j] = o.Blinding
		c.OutLabel[j] = o.Label
		if opts.LabelMode && o.Amount > 0 && o.Label != label {
			return nil, pub, errors.New("zk: in label mode, outputs carry the transaction's label")
		}
	}
	return c, pub, nil
}

func setCipher(c *circuits.Transact, ct [circuits.Outs][circuits.CipherFields]fr.Element) {
	for j := range ct {
		for f := range ct[j] {
			c.OutCipher[j][f] = ct[j][f]
		}
	}
}
