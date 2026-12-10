// Package shielded implements the vault's accounts and notes: spending and
// encryption keys, shielded addresses, variable-amount notes, encrypted
// note delivery, and the external-data hash the realm recomputes.
package shielded

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	edbn254 "github.com/consensys/gnark-crypto/ecc/bn254/twistededwards"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
)

const (
	keyPrefix  = "speakeasy-key-v1-"
	addrPrefix = "speakeasy1"
)

// Account is a shielded identity. SK spends notes; the encryption scalar
// e = H(sk, EncTag), derived from SK, decrypts notes sent to this account.
// Its public key E = e·G (on Baby Jubjub, the twisted Edwards curve over
// BN254's scalar field) is part of the owner key, and the circuit proves
// every output note is encrypted to the recipient's E, so a viewing key
// (which holds e) sees every note the account can ever spend.
type Account struct {
	SK  fr.Element
	enc fr.Element          // e
	pub edbn254.PointAffine // E = e·G
}

// NewAccount draws a fresh spending key.
func NewAccount() (*Account, error) {
	var sk fr.Element
	if _, err := sk.SetRandom(); err != nil {
		return nil, err
	}
	return accountFromSK(sk)
}

func accountFromSK(sk fr.Element) (*Account, error) {
	e := EncScalar(sk)
	return &Account{SK: sk, enc: e, pub: EncPoint(e)}, nil
}

// EncScalar derives the note decryption scalar e = H(sk, EncTag).
func EncScalar(sk fr.Element) fr.Element { return merkle.Hash2(sk, merkle.EncTag) }

// EncPoint is e·G on Baby Jubjub.
func EncPoint(e fr.Element) edbn254.PointAffine {
	var p edbn254.PointAffine
	p.ScalarMultiplicationBase(e.BigInt(new(big.Int)))
	return p
}

// encKeyHash is H(E.x, E.y), the encryption key's share of the owner key.
func encKeyHash(p edbn254.PointAffine) fr.Element { return merkle.Hash2(p.X, p.Y) }

// Key encodes the spending key for backup. Treat it like a private key.
func (a *Account) Key() string { b := a.SK.Bytes(); return withSum(keyPrefix, b[:]) }

// AccountFromSignature derives an account from a wallet signature over a
// fixed message, so connecting the same wallet restores the account. The
// wide hash keeps the reduction mod r unbiased.
func AccountFromSignature(sig []byte) (*Account, error) {
	if len(sig) < 32 {
		return nil, errors.New("shielded: signature too short")
	}
	h := sha512.Sum512(append([]byte("speakeasy/v1/account\x00"), sig...))
	var sk fr.Element
	sk.SetBytes(h[:])
	if sk.IsZero() {
		return nil, errors.New("shielded: zero key")
	}
	return accountFromSK(sk)
}

// withSum appends a 4-byte checksum so a mistyped key or address is
// refused instead of silently naming another one.
func withSum(prefix string, raw []byte) string {
	return prefix + hex.EncodeToString(raw) + hex.EncodeToString(checksum(prefix, raw))
}

func checksum(prefix string, raw []byte) []byte {
	h := sha256.Sum256(append([]byte("speakeasy-checksum\x00"+prefix+"\x00"), raw...))
	return h[:4]
}

// openSum decodes a string made by withSum and checks its length and checksum.
func openSum(s, prefix string, n int, what string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, prefix) {
		return nil, fmt.Errorf("shielded: not a speakeasy %s", what)
	}
	raw, err := hex.DecodeString(strings.TrimPrefix(s, prefix))
	if err != nil || len(raw) != n+4 {
		return nil, fmt.Errorf("shielded: bad %s encoding", what)
	}
	if !bytes.Equal(raw[n:], checksum(prefix, raw[:n])) {
		return nil, fmt.Errorf("shielded: this %s has a typo (checksum mismatch)", what)
	}
	return raw[:n], nil
}

// ParseKey restores an account from Key.
func ParseKey(s string) (*Account, error) {
	raw, err := openSum(s, keyPrefix, 32, "key")
	if err != nil {
		return nil, err
	}
	var sk fr.Element
	if err := sk.SetBytesCanonical(raw); err != nil {
		return nil, err
	}
	return accountFromSK(sk)
}

// PubKey is the owner key: what notes are owned by.
func (a *Account) PubKey() fr.Element { return OwnerKey(a.SK) }

// OwnerKey derives the owner key H(H(ak, nk), H(E.x, E.y)) from a spending
// key, matching the circuit: ak = H(sk, akTag), nk = H(sk, nkTag) and
// E = H(sk, encTag)·G.
func OwnerKey(sk fr.Element) fr.Element {
	return ownerKey(spendInner(sk), EncPoint(EncScalar(sk)))
}

// spendInner is H(ak, nk), the spending half of the owner key.
func spendInner(sk fr.Element) fr.Element {
	return merkle.Hash2(merkle.Hash2(sk, merkle.AkTag), merkle.Hash2(sk, merkle.NkTag))
}

func ownerKey(inner fr.Element, enc edbn254.PointAffine) fr.Element {
	return merkle.Hash2(inner, encKeyHash(enc))
}

// DepositLabel is the label the vault assigns a deposit: sha256(depositor |
// nonce) with the first byte cleared. Binding it to the depositor's address
// means nobody can claim or front-run another depositor's label.
func DepositLabel(depositor string, nonce []byte) fr.Element {
	d := sha256.Sum256(append([]byte(depositor), nonce...))
	d[0] = 0
	var l fr.Element
	l.SetBytes(d[:])
	return l
}

// Address is what others need to pay this account privately: the spending
// half of the owner key and the encryption key. PubKey is derived from
// them, so a payer encrypts to the key the owner key commits to.
type Address struct {
	Inner  fr.Element          // H(ak, nk)
	Enc    edbn254.PointAffine // E
	PubKey fr.Element          // H(Inner, H(E.x, E.y))
}

// NewAddress builds an address from its parts.
func NewAddress(inner fr.Element, enc edbn254.PointAffine) Address {
	return Address{Inner: inner, Enc: enc, PubKey: ownerKey(inner, enc)}
}

// Address returns the account's shielded address.
func (a *Account) Address() Address { return NewAddress(spendInner(a.SK), a.pub) }

// String encodes an address as speakeasy1<hex inner><hex compressed E><checksum>.
func (ad Address) String() string {
	b, e := ad.Inner.Bytes(), ad.Enc.Bytes()
	return withSum(addrPrefix, append(b[:], e[:]...))
}

// ParseAddress decodes Address.String. The encryption key must be a point
// of the prime-order subgroup (anything else could not be decrypted).
func ParseAddress(s string) (Address, error) {
	var ad Address
	raw, err := openSum(s, addrPrefix, 64, "address")
	if err != nil {
		return ad, err
	}
	var inner fr.Element
	if err := inner.SetBytesCanonical(raw[:32]); err != nil {
		return ad, err
	}
	var enc edbn254.PointAffine
	if _, err := enc.SetBytes(raw[32:]); err != nil || !enc.IsOnCurve() || !inSubgroup(enc) || enc.IsZero() {
		return ad, errors.New("shielded: bad address encryption key")
	}
	return NewAddress(inner, enc), nil
}

func inSubgroup(p edbn254.PointAffine) bool {
	var q edbn254.PointAffine
	order := edbn254.GetEdwardsCurve().Order
	q.ScalarMultiplication(&p, &order)
	return q.IsZero()
}

// NK is the nullifier key H(sk, NkTag). Nullifiers use it, so a viewing
// key (which carries nk but not sk) can see spends without spending.
func (a *Account) NK() fr.Element { return merkle.Hash2(a.SK, merkle.NkTag) }

// Note is a variable-amount note. Label ties it to the deposit its value
// came from (used by association sets; set by the depositor, inherited by
// every note the value flows into).
type Note struct {
	Amount   uint64
	PubKey   fr.Element
	Blinding fr.Element
	Label    fr.Element
}

// NewNote creates a note of amount ugnot owned by pubKey with a label.
func NewNote(amount uint64, pubKey, label fr.Element) (Note, error) {
	n := Note{Amount: amount, PubKey: pubKey, Label: label}
	_, err := n.Blinding.SetRandom()
	return n, err
}

// NewLabel draws a fresh deposit label (non-zero, random).
func NewLabel() (fr.Element, error) {
	var l fr.Element
	for l.IsZero() {
		if _, err := l.SetRandom(); err != nil {
			return l, err
		}
	}
	return l, nil
}

// Commitment is H(H(amount, pubKey), H(blinding, label)), matching the
// circuit.
func (n Note) Commitment() fr.Element {
	var amt fr.Element
	amt.SetUint64(n.Amount)
	return merkle.Hash2(merkle.Hash2(amt, n.PubKey), merkle.Hash2(n.Blinding, n.Label))
}

// Nullifier is H(H(commitment, index), nk), matching the circuit.
func Nullifier(cm fr.Element, index uint64, nk fr.Element) fr.Element {
	var idx fr.Element
	idx.SetUint64(index)
	return merkle.Hash2(merkle.Hash2(cm, idx), nk)
}

// CipherFields is the number of field elements in an encrypted note:
// the ephemeral key R = r·G (x, y) and amount, blinding and label, each
// masked with H(k, i) where k = H(S.x, S.y) and S = r·E is the shared
// point. All in the circuit's field, so the Transact circuit proves the
// encryption; no MAC (the recipient recomputes the commitment).
const CipherFields = 5

// CipherSize is the byte length of an encrypted note (big-endian fields).
const CipherSize = 32 * CipherFields

// Encrypt seals n for the recipient with a fresh ephemeral scalar.
func Encrypt(n Note, to Address) ([]byte, error) {
	var r fr.Element
	if _, err := r.SetRandom(); err != nil {
		return nil, err
	}
	return EncryptWith(n, to, r), nil
}

// CipherElems is EncryptWith as field elements (the circuit's view).
func CipherElems(n Note, to Address, r fr.Element) [CipherFields]fr.Element {
	var rr, ss edbn254.PointAffine
	rb := r.BigInt(new(big.Int))
	rr.ScalarMultiplicationBase(rb)
	ss.ScalarMultiplication(&to.Enc, rb)
	k := merkle.Hash2(ss.X, ss.Y)
	var amt fr.Element
	amt.SetUint64(n.Amount)
	out := [CipherFields]fr.Element{rr.X, rr.Y}
	for i, m := range []fr.Element{amt, n.Blinding, n.Label} {
		pad := mask(k, i)
		out[2+i].Add(&m, &pad)
	}
	return out
}

func mask(k fr.Element, i int) fr.Element { return merkle.Hash2(k, fr.NewElement(uint64(i+1))) }

// EncryptWith seals n for the recipient with ephemeral scalar r.
func EncryptWith(n Note, to Address, r fr.Element) []byte {
	out := make([]byte, 0, CipherSize)
	for _, e := range CipherElems(n, to, r) {
		b := e.Bytes()
		out = append(out, b[:]...)
	}
	return out
}

// ParseCipher splits a ciphertext into its canonical field elements.
func ParseCipher(ct []byte) ([CipherFields]fr.Element, error) {
	var out [CipherFields]fr.Element
	if len(ct) != CipherSize {
		return out, fmt.Errorf("shielded: a ciphertext is %d bytes", CipherSize)
	}
	for i := range out {
		if err := out[i].SetBytesCanonical(ct[i*32 : i*32+32]); err != nil {
			return out, errors.New("shielded: ciphertext field not canonical")
		}
	}
	return out, nil
}

// decrypt opens ct with decryption scalar e for owner pubKey; false when
// the note is not theirs.
func decrypt(e fr.Element, pubKey fr.Element, ct []byte, cm fr.Element) (Note, bool) {
	var n Note
	f, err := ParseCipher(ct)
	if err != nil {
		return n, false
	}
	rr := edbn254.NewPointAffine(f[0], f[1])
	if !rr.IsOnCurve() {
		return n, false
	}
	var ss edbn254.PointAffine
	ss.ScalarMultiplication(&rr, e.BigInt(new(big.Int)))
	k := merkle.Hash2(ss.X, ss.Y)
	var m [3]fr.Element
	for i := range m {
		pad := mask(k, i)
		m[i].Sub(&f[2+i], &pad)
	}
	if !m[0].IsUint64() {
		return n, false
	}
	n.Amount, n.Blinding, n.Label, n.PubKey = m[0].Uint64(), m[1], m[2], pubKey
	if n.Commitment() != cm {
		return n, false
	}
	return n, true
}

// Decrypt tries to open ct as a note for a whose commitment is cm. It
// returns false (no error) when the note is not for this account.
func (a *Account) Decrypt(ct []byte, cm fr.Element) (Note, bool) {
	return decrypt(a.enc, a.PubKey(), ct, cm)
}

// Nullifier is the account's nullifier for the note cm at index.
func (a *Account) Nullifier(cm fr.Element, index uint64) fr.Element {
	return Nullifier(cm, index, a.NK())
}

// Viewer can find and track an account's notes: an Account, or a
// ViewingKey that cannot spend.
type Viewer interface {
	Decrypt(ct []byte, cm fr.Element) (Note, bool)
	Nullifier(cm fr.Element, index uint64) fr.Element
}

const viewPrefix = "speakeasy-view-v1-"

// ViewingKey sees an account's whole history (incoming notes, amounts,
// spends, balance) but cannot spend: it holds ak, the nullifier key and the
// decryption scalar e, not sk. The owner key is H(H(ak, nk), H(e·G)), so a
// viewing key cannot be forged for an address, and since the circuit proves
// every note is encrypted to the key its owner key commits to, the viewing
// key provably sees every note the account can spend. Give it to an
// auditor, an accountant or a tax tool.
type ViewingKey struct {
	AK     fr.Element
	NK     fr.Element
	PubKey fr.Element
	enc    fr.Element
}

// ViewingKey derives the account's viewing key.
func (a *Account) ViewingKey() *ViewingKey {
	return &ViewingKey{AK: merkle.Hash2(a.SK, merkle.AkTag), NK: a.NK(), PubKey: a.PubKey(), enc: a.enc}
}

// String encodes the viewing key. Anyone holding it can see everything the
// account does, so share it deliberately.
func (v *ViewingKey) String() string {
	ak, nk, e := v.AK.Bytes(), v.NK.Bytes(), v.enc.Bytes()
	return withSum(viewPrefix, append(append(ak[:], nk[:]...), e[:]...))
}

// ParseViewingKey decodes ViewingKey.String.
func ParseViewingKey(s string) (*ViewingKey, error) {
	raw, err := openSum(s, viewPrefix, 96, "viewing key")
	if err != nil {
		return nil, err
	}
	v := &ViewingKey{}
	if err := v.AK.SetBytesCanonical(raw[:32]); err != nil {
		return nil, err
	}
	if err := v.NK.SetBytesCanonical(raw[32:64]); err != nil {
		return nil, err
	}
	if err := v.enc.SetBytesCanonical(raw[64:]); err != nil {
		return nil, err
	}
	v.PubKey = ownerKey(merkle.Hash2(v.AK, v.NK), EncPoint(v.enc))
	return v, nil
}

// Decrypt opens notes sent to the viewed account.
func (v *ViewingKey) Decrypt(ct []byte, cm fr.Element) (Note, bool) {
	return decrypt(v.enc, v.PubKey, ct, cm)
}

// Nullifier is the viewed account's nullifier for note cm at index.
func (v *ViewingKey) Nullifier(cm fr.Element, index uint64) fr.Element {
	return Nullifier(cm, index, v.NK)
}

// Address is the viewed account's shielded address.
func (v *ViewingKey) Address() Address {
	return NewAddress(merkle.Hash2(v.AK, v.NK), EncPoint(v.enc))
}

// ExtData is the transaction data bound into the proof by its hash.
type ExtData struct {
	// Vault (the vault realm's g1 address) and ChainID bind the proof to
	// one deployment; the realm fills in its own.
	Vault     string
	ChainID   string
	Recipient string // g1… address receiving -ExtAmount when withdrawing ("" otherwise)
	Relayer   string // g1… address receiving Fee ("" when none)
	ExtAmount int64  // >0 deposit, <0 withdrawal, 0 private transfer
	Fee       int64  // ugnot to the relayer, >= 0
	Enc       [2][]byte
	// Call (optional) binds what an adapter realm must do with a
	// withdrawal (see the vault's TransactFor): its SHA-256 joins the hash.
	Call []byte
}

// ExtDomain separates the vault's external-data hash from any other.
const ExtDomain = "speakeasy-vault-v3\x00"

// Hash is SHA-256 over domain|vault|0|chainID|0|recipient|0|relayer|0|
// extAmount|fee|enc0|enc1[|sha256(call)] with the first byte cleared
// (always below r). The realm computes the same.
func (e ExtData) Hash() fr.Element {
	h := sha256.New()
	h.Write([]byte(ExtDomain))
	h.Write([]byte(e.Vault))
	h.Write([]byte{0})
	h.Write([]byte(e.ChainID))
	h.Write([]byte{0})
	h.Write([]byte(e.Recipient))
	h.Write([]byte{0})
	h.Write([]byte(e.Relayer))
	h.Write([]byte{0})
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(e.ExtAmount))
	h.Write(buf[:])
	binary.BigEndian.PutUint64(buf[:], uint64(e.Fee))
	h.Write(buf[:])
	h.Write(e.Enc[0])
	h.Write(e.Enc[1])
	if len(e.Call) > 0 {
		c := sha256.Sum256(e.Call)
		h.Write(c[:])
	}
	d := h.Sum(nil)
	d[0] = 0
	var out fr.Element
	out.SetBytes(d)
	return out
}

// PublicAmount is extAmount - fee as a field element (negative wraps mod r).
func (e ExtData) PublicAmount() fr.Element {
	v := new(big.Int).SetInt64(e.ExtAmount)
	v.Sub(v, new(big.Int).SetInt64(e.Fee))
	var out fr.Element
	out.SetBigInt(v) // SetBigInt reduces mod r, so negatives wrap
	return out
}

// Validate checks the bounds the realm enforces.
func (e ExtData) Validate() error {
	const max = int64(1) << 62
	if e.ExtAmount <= -max || e.ExtAmount >= max || e.Fee < 0 || e.Fee >= max {
		return errors.New("shielded: amount out of range")
	}
	if e.ExtAmount > 0 && e.Fee != 0 {
		return errors.New("shielded: deposits carry no relayer fee")
	}
	if e.ExtAmount < 0 && e.Recipient == "" {
		return errors.New("shielded: withdrawal needs a recipient")
	}
	if e.Fee > 0 && e.Relayer == "" {
		return errors.New("shielded: fee needs a relayer")
	}
	for i, c := range e.Enc {
		if len(c) != CipherSize {
			return fmt.Errorf("shielded: encrypted output %d has %d bytes, want %d", i, len(c), CipherSize)
		}
	}
	return nil
}

// Output is one entry of the vault's outputs log: a commitment and the
// note encrypted to its owner.
type Output struct {
	Commitment fr.Element
	Cipher     []byte
}

// TransactArgs are a vault transaction's public values and proof.
type TransactArgs struct {
	Proof      []byte
	Root       fr.Element
	Nullifiers [2]fr.Element
	Outputs    [2]fr.Element
	ExtAmount  int64
	Fee        int64
	Recipient  string
	Relayer    string
	Enc        [2][]byte
	// DepositNonce (deposits only, else zero) gives the deposit's label,
	// DepositLabel(depositor, nonce); AssocRoot is the association set
	// proved against (else zero).
	DepositNonce []byte
	DepositLabel fr.Element
	AssocRoot    fr.Element
	// Call is the adapter call data bound into the proof (TransactFor).
	Call []byte
	// Ragequit is set for the vault's Ragequit: the depositor takes value
	// from their own deposit back out publicly.
	Ragequit *RagequitArgs
}

// RagequitArgs are what the vault's Ragequit needs besides the withdrawal:
// the deposit's label, and an Insert proof that LabelRoot is the root of a
// tree holding only that label (submitted by the depositor).
type RagequitArgs struct {
	Label      fr.Element
	LabelRoot  fr.Element
	LabelProof []byte
}

// DrainAddress is the public address the drain note belongs to: zero
// spending half and the identity point as encryption key (nobody can
// spend it; it carries nothing).
func DrainAddress() Address {
	return NewAddress(fr.Element{}, edbn254.NewPointAffine(fr.Element{}, fr.One()))
}

// DrainNote is the public zero-value note (amount, blinding and label
// zero, owned by DrainAddress). A full vault only accepts withdrawals
// whose two outputs are this note, so no value can be left in an output it
// drops.
func DrainNote() Note { return Note{PubKey: DrainAddress().PubKey} }
