// Package vault is the client side of the shielded vault: finding your
// notes, choosing which to spend, and building deposits, private sends and
// withdrawals.
package vault

import (
	"crypto/rand"
	"errors"
	"fmt"
	"sort"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// Chain is what the vault client needs from a node.
type Chain interface {
	SyncTree() (*merkle.Tree, error)
	Outputs(start int) ([]shielded.Output, error)
	// Nullifiers returns the vault's whole spent-nullifier log from start.
	// Wallets download it all rather than asking about their own notes, so
	// the node cannot tell which transaction is theirs.
	Nullifiers(start int) ([]fr.Element, error)
}

// Owned is a note that belongs to the account.
type Owned struct {
	Note       shielded.Note
	Commitment fr.Element
	Index      uint64 // valid when InTree
	InTree     bool   // spendable once inserted
	Spent      bool
}

// State is the account's view of the vault after a scan, plus the vault's
// rules the caller fills in: LabelMode (the vault has an association-set
// provider) and Assoc (the provider's current label set, when withdrawals
// must prove membership).
type State struct {
	Notes     []Owned
	Tree      *merkle.Tree
	LabelMode bool
	Assoc     *merkle.Tree
	// Vault (the realm's g1 address) and ChainID: proofs are bound to this
	// deployment. Callers set them (Bind) before building a transaction.
	Vault   string
	ChainID string
}

// Bind sets the deployment the state's transactions are for.
func (s *State) Bind(vaultAddr, chainID string) *State {
	s.Vault, s.ChainID = vaultAddr, chainID
	return s
}

// Balance is the total of unspent notes in the tree (spendable now).
func (s *State) Balance() uint64 {
	var b uint64
	for _, n := range s.Notes {
		if n.InTree && !n.Spent {
			b += n.Note.Amount
		}
	}
	return b
}

// Incoming is the total of unspent notes still waiting for insertion.
func (s *State) Incoming() uint64 {
	var b uint64
	for _, n := range s.Notes {
		if !n.InTree && !n.Spent {
			b += n.Note.Amount
		}
	}
	return b
}

// Scan trial-decrypts every output and resolves each owned note's leaf
// index and spent status. v is an account or a viewing key. Outputs are
// queued and inserted in log order, so output i is leaf i; matching by
// position (not by commitment) keeps a repeated commitment from being
// counted twice.
func Scan(c Chain, v shielded.Viewer) (*State, error) {
	t, err := c.SyncTree()
	if err != nil {
		return nil, err
	}
	outs, err := c.Outputs(0)
	if err != nil {
		return nil, err
	}
	nulls, err := c.Nullifiers(0)
	if err != nil {
		return nil, err
	}
	spent := make(map[fr.Element]bool, len(nulls))
	for _, n := range nulls {
		spent[n] = true
	}
	st := &State{Tree: t}
	for i, o := range outs {
		idx := uint64(i)
		if idx < t.NextIndex() && t.Leaf(idx) != o.Commitment {
			return nil, fmt.Errorf("vault: outputs log and tree disagree at %d", i)
		}
		n, ok := v.Decrypt(o.Cipher, o.Commitment)
		if !ok || n.Amount == 0 {
			continue
		}
		own := Owned{Note: n, Commitment: o.Commitment}
		if idx < t.NextIndex() {
			own.Index, own.InTree = idx, true
			own.Spent = spent[v.Nullifier(o.Commitment, idx)]
		}
		st.Notes = append(st.Notes, own)
	}
	return st, nil
}

// ErrNeedMerge means the amount is covered only by more than two notes.
var ErrNeedMerge = errors.New("vault: amount needs more than two notes; merge notes first")

// ErrMixedLabels means the amount is covered only by notes from different
// deposits, which a vault with an association-set provider cannot combine.
var ErrMixedLabels = errors.New("vault: in this vault, value from different deposits cannot be combined; send or withdraw from one deposit's notes at a time")

// ErrNoRagequitNotes: the account holds no spendable notes from that deposit.
var ErrNoRagequitNotes = errors.New("vault: no spendable notes from this deposit in this account")

func spendable(st *State) []Owned {
	var avail []Owned
	for _, n := range st.Notes {
		if n.InTree && !n.Spent {
			avail = append(avail, n)
		}
	}
	sort.Slice(avail, func(i, j int) bool { return avail[i].Note.Amount < avail[j].Note.Amount })
	return avail
}

// selectNotes picks at most two spendable notes covering need, preferring
// a single note, then the smallest pair that covers it. In label mode a
// pair must share a label.
func selectNotes(st *State, need uint64) ([]Owned, error) {
	avail := spendable(st)
	var total uint64
	for _, n := range avail {
		total += n.Note.Amount
	}
	if total < need {
		return nil, fmt.Errorf("vault: insufficient shielded balance (%d ugnot spendable, need %d)", total, need)
	}
	for _, n := range avail {
		if n.Note.Amount >= need {
			return []Owned{n}, nil
		}
	}
	best := -1
	var pick []Owned
	mixed := false
	for i := 0; i < len(avail); i++ {
		for j := i + 1; j < len(avail); j++ {
			s := avail[i].Note.Amount + avail[j].Note.Amount
			if s < need {
				continue
			}
			if st.LabelMode && avail[i].Note.Label != avail[j].Note.Label {
				mixed = true
				continue
			}
			if best < 0 || s < uint64(best) {
				best, pick = int(s), []Owned{avail[i], avail[j]}
			}
		}
	}
	if pick == nil {
		if mixed {
			return nil, ErrMixedLabels
		}
		return nil, ErrNeedMerge
	}
	return pick, nil
}

// Tx is a proved vault transaction ready to submit.
type Tx struct {
	Args  shielded.TransactArgs
	Owned []Owned // notes it spends
}

// txLabel is the label a transaction's outputs carry. With an
// association-set provider (label mode) it must be the spent notes' label,
// which traces value to its deposit. Without one the circuit leaves labels
// free, and a label would tell a payee (and their viewing key) which
// public deposit paid them, so outputs carry none.
func txLabel(st *State, spends []Owned) fr.Element {
	var l fr.Element
	if !st.LabelMode {
		return l
	}
	for _, s := range spends {
		l = s.Note.Label
	}
	return l
}

func prove(k *zk.Keys, st *State, acct *shielded.Account, spends []Owned, outs [2]shielded.Note, to [2]shielded.Address, ext shielded.ExtData, depositLabel fr.Element, nonce []byte) (*Tx, error) {
	if nonce == nil {
		nonce = make([]byte, 32)
	}
	if st.Vault == "" || st.ChainID == "" {
		return nil, errors.New("vault: state not bound to a deployment (vault address and chain id)")
	}
	ext.Vault, ext.ChainID = st.Vault, st.ChainID
	opts := zk.TransactOpts{DepositLabel: depositLabel, LabelMode: st.LabelMode}
	// Value leaves through a withdrawal or a relayer fee; both need the
	// provider's set while it is active.
	if (ext.ExtAmount < 0 || ext.Fee > 0) && st.Assoc != nil {
		opts.Assoc = st.Assoc
	}
	var zs []zk.Spend
	for _, s := range spends {
		sp := zk.Spend{Note: s.Note, SK: acct.SK, Index: s.Index}
		if opts.Assoc != nil {
			idx, ok := findLeaf(opts.Assoc, s.Note.Label)
			if !ok {
				return nil, errors.New("vault: this deposit is not in the association-set provider's current set, so it cannot be withdrawn yet")
			}
			sp.AssocIndex = idx
		}
		zs = append(zs, sp)
	}
	// Each output is encrypted to its recipient inside the proof.
	pub, proof, err := zk.ProveTransact(k, st.Tree, zs, outs, to, ext, opts)
	if err != nil {
		return nil, err
	}
	return &Tx{
		Args: shielded.TransactArgs{
			Proof: proof, Root: pub.Root, Nullifiers: pub.InNullifier, Outputs: pub.OutCommitment,
			ExtAmount: ext.ExtAmount, Fee: ext.Fee, Recipient: ext.Recipient, Relayer: ext.Relayer, Enc: pub.Enc,
			DepositNonce: nonce, DepositLabel: pub.DepositLabel, AssocRoot: pub.AssocRoot, Call: ext.Call,
		},
		Owned: spends,
	}, nil
}

func findLeaf(t *merkle.Tree, leaf fr.Element) (uint64, bool) {
	for i := uint64(0); i < t.NextIndex(); i++ {
		if t.Leaf(i) == leaf {
			return i, true
		}
	}
	return 0, false
}

// Deposit builds a deposit of amount ugnot into one new note. depositor is
// the g1 address that will send it: the vault labels the deposit
// DepositLabel(depositor, nonce) for a fresh nonce.
func Deposit(k *zk.Keys, st *State, acct *shielded.Account, amount uint64, depositor string) (*Tx, error) {
	if amount == 0 {
		return nil, errors.New("vault: deposit amount must be positive")
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	label := shielded.DepositLabel(depositor, nonce)
	n, err := shielded.NewNote(amount, acct.PubKey(), label)
	if err != nil {
		return nil, err
	}
	z, err := shielded.NewNote(0, acct.PubKey(), label)
	if err != nil {
		return nil, err
	}
	me := acct.Address()
	return prove(k, st, acct, nil, [2]shielded.Note{n, z}, [2]shielded.Address{me, me}, shielded.ExtData{ExtAmount: int64(amount)}, label, nonce)
}

// Send builds a private transfer of amount to a shielded address, paying
// fee to relayer (may be 0 with relayer "" when self-submitting).
func Send(k *zk.Keys, st *State, acct *shielded.Account, to shielded.Address, amount uint64, relayer string, fee int64) (*Tx, error) {
	spends, err := selectNotes(st, amount+uint64(fee))
	if err != nil {
		return nil, err
	}
	var in uint64
	for _, s := range spends {
		in += s.Note.Amount
	}
	l := txLabel(st, spends)
	pay, err := shielded.NewNote(amount, to.PubKey, l)
	if err != nil {
		return nil, err
	}
	change, err := shielded.NewNote(in-amount-uint64(fee), acct.PubKey(), l)
	if err != nil {
		return nil, err
	}
	return prove(k, st, acct, spends, [2]shielded.Note{pay, change}, [2]shielded.Address{to, acct.Address()},
		shielded.ExtData{Relayer: relayer, Fee: fee}, fr.Element{}, nil)
}

// Withdraw builds a withdrawal of amount to a public g1 address.
func Withdraw(k *zk.Keys, st *State, acct *shielded.Account, recipient string, amount uint64, relayer string, fee int64) (*Tx, error) {
	return WithdrawCall(k, st, acct, recipient, amount, relayer, fee, nil)
}

// WithdrawCall is Withdraw with call data bound into the proof: the
// withdrawal can then only be collected by the adapter realm at recipient,
// through the vault's TransactFor, doing exactly what call says.
func WithdrawCall(k *zk.Keys, st *State, acct *shielded.Account, recipient string, amount uint64, relayer string, fee int64, call []byte) (*Tx, error) {
	spends, err := selectNotes(st, amount+uint64(fee))
	if err != nil {
		return nil, err
	}
	var in uint64
	for _, s := range spends {
		in += s.Note.Amount
	}
	l := txLabel(st, spends)
	change, err := shielded.NewNote(in-amount-uint64(fee), acct.PubKey(), l)
	if err != nil {
		return nil, err
	}
	z, err := shielded.NewNote(0, acct.PubKey(), l)
	if err != nil {
		return nil, err
	}
	me := acct.Address()
	return prove(k, st, acct, spends, [2]shielded.Note{change, z}, [2]shielded.Address{me, me},
		shielded.ExtData{Recipient: recipient, Relayer: relayer, ExtAmount: -int64(amount), Fee: fee, Call: call}, fr.Element{}, nil)
}

// pickPair returns two spendable notes (sharing a label in label mode),
// the largest pair when largest is set, else the smallest.
func pickPair(st *State, largest bool) []Owned {
	avail := spendable(st)
	if largest {
		for i, j := 0, len(avail)-1; i < j; i, j = i+1, j-1 {
			avail[i], avail[j] = avail[j], avail[i]
		}
	}
	if !st.LabelMode {
		if len(avail) > 2 {
			return avail[:2]
		}
		return avail
	}
	for i := range avail {
		for j := i + 1; j < len(avail); j++ {
			if avail[i].Note.Label == avail[j].Note.Label {
				return []Owned{avail[i], avail[j]}
			}
		}
	}
	if len(avail) > 0 {
		return avail[:1]
	}
	return nil
}

// Drain builds a withdrawal for a full vault: it spends up to two of the
// largest notes entirely, sends everything but the fee to recipient, and
// both outputs are the public zero note the realm requires.
func Drain(k *zk.Keys, st *State, acct *shielded.Account, recipient, relayer string, fee int64) (*Tx, error) {
	spends := pickPair(st, true)
	var in uint64
	for _, s := range spends {
		in += s.Note.Amount
	}
	if in <= uint64(fee) {
		return nil, errors.New("vault: nothing to withdraw after the fee")
	}
	z, d := shielded.DrainNote(), shielded.DrainAddress()
	return prove(k, st, acct, spends, [2]shielded.Note{z, z}, [2]shielded.Address{d, d},
		shielded.ExtData{Recipient: recipient, Relayer: relayer, ExtAmount: -int64(in - uint64(fee)), Fee: fee}, fr.Element{}, nil)
}

// Ragequit builds the vault's Ragequit for one deposit: a public
// withdrawal of up to two of the account's spendable notes carrying label
// (the deposit's label) back to depositor, the address that made the
// deposit and must submit it. It works whether or not the association-set
// provider approves the deposit: the proof's association set is a tree
// holding only this label, proved with the Insert circuit (ik). With more
// than two such notes, call it again after the first is mined.
func Ragequit(tk, ik *zk.Keys, st *State, acct *shielded.Account, label fr.Element, depositor string) (*Tx, error) {
	if !st.LabelMode {
		return nil, errors.New("vault: ragequit is only for vaults with an association-set provider; withdraw normally")
	}
	if label.IsZero() {
		return nil, errors.New("vault: missing deposit label")
	}
	var spends []Owned
	for _, n := range spendable(st) { // smallest first
		if n.Note.Label == label {
			spends = append(spends, n)
		}
	}
	if len(spends) == 0 {
		return nil, ErrNoRagequitNotes
	}
	if len(spends) > 2 {
		spends = spends[len(spends)-2:] // the two largest
	}
	var in uint64
	for _, s := range spends {
		in += s.Note.Amount
	}
	set := merkle.New()
	_, root, lproof, err := zk.ProveInsert(ik, set, []fr.Element{label}, depositor)
	if err != nil {
		return nil, err
	}
	z, err := shielded.NewNote(0, acct.PubKey(), label)
	if err != nil {
		return nil, err
	}
	own := *st
	own.Assoc = set
	me := acct.Address()
	tx, err := prove(tk, &own, acct, spends, [2]shielded.Note{z, z}, [2]shielded.Address{me, me},
		shielded.ExtData{Recipient: depositor, ExtAmount: -int64(in)}, fr.Element{}, nil)
	if err != nil {
		return nil, err
	}
	tx.Args.Ragequit = &shielded.RagequitArgs{Label: label, LabelRoot: root, LabelProof: lproof}
	return tx, nil
}

// Merge combines the two smallest spendable notes into one (no value
// moves), tidying up small notes. In label mode only notes from the same
// deposit combine.
func Merge(k *zk.Keys, st *State, acct *shielded.Account, relayer string, fee int64) (*Tx, error) {
	return merge(k, st, acct, relayer, fee, false)
}

// MergeLargest combines the two largest spendable notes into one. A
// payment spends at most two notes, so each such merge lets one more note
// count towards a large payment: the fewest merges to make it fit.
func MergeLargest(k *zk.Keys, st *State, acct *shielded.Account, relayer string, fee int64) (*Tx, error) {
	return merge(k, st, acct, relayer, fee, true)
}

func merge(k *zk.Keys, st *State, acct *shielded.Account, relayer string, fee int64, largest bool) (*Tx, error) {
	spends := pickPair(st, largest)
	if len(spends) < 2 {
		return nil, errors.New("vault: nothing to merge")
	}
	in := spends[0].Note.Amount + spends[1].Note.Amount
	if in <= uint64(fee) {
		return nil, errors.New("vault: notes too small to cover the fee")
	}
	l := txLabel(st, spends)
	m, err := shielded.NewNote(in-uint64(fee), acct.PubKey(), l)
	if err != nil {
		return nil, err
	}
	z, err := shielded.NewNote(0, acct.PubKey(), l)
	if err != nil {
		return nil, err
	}
	me := acct.Address()
	return prove(k, st, acct, spends, [2]shielded.Note{m, z}, [2]shielded.Address{me, me}, shielded.ExtData{Relayer: relayer, Fee: fee}, fr.Element{}, nil)
}

// History is a viewing-key report of every note the account received and
// whether it was spent, for auditors and tax tools.
type History struct {
	Address  string        `json:"address"`
	Balance  uint64        `json:"balance_ugnot"`
	Incoming uint64        `json:"incoming_ugnot"`
	Notes    []HistoryNote `json:"notes"`
}

// HistoryNote is one note in a History.
type HistoryNote struct {
	Index      uint64 `json:"leaf_index,omitempty"`
	Commitment string `json:"commitment"`
	Amount     uint64 `json:"amount_ugnot"`
	Label      string `json:"deposit_label"`
	Status     string `json:"status"` // spendable, spent, incoming
}

// Report builds a History from a scan.
func Report(st *State, address string) History {
	h := History{Address: address, Balance: st.Balance(), Incoming: st.Incoming()}
	for _, n := range st.Notes {
		cm, l := n.Commitment.Bytes(), n.Note.Label.Bytes()
		hn := HistoryNote{Index: n.Index, Commitment: fmt.Sprintf("%x", cm), Amount: n.Note.Amount, Label: fmt.Sprintf("%x", l)}
		switch {
		case n.Spent:
			hn.Status = "spent"
		case !n.InTree:
			hn.Status = "incoming"
		default:
			hn.Status = "spendable"
		}
		h.Notes = append(h.Notes, hn)
	}
	return h
}
