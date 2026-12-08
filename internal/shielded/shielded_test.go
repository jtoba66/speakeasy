package shielded

import (
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
)

func TestKeyAndAddressRoundTrip(t *testing.T) {
	a, err := NewAccount()
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseKey(a.Key())
	if err != nil {
		t.Fatal(err)
	}
	if b.PubKey() != a.PubKey() || b.Address().String() != a.Address().String() {
		t.Fatal("key round trip changed the account")
	}
	ad, err := ParseAddress(a.Address().String())
	if err != nil {
		t.Fatal(err)
	}
	if ad.String() != a.Address().String() {
		t.Fatal("address round trip changed it")
	}
	if _, err := ParseAddress("speakeasy1zz"); err == nil {
		t.Fatal("accepted a malformed address")
	}
	if _, err := ParseKey("speakeasy-key-v1-00"); err == nil {
		t.Fatal("accepted a malformed key")
	}
}

func TestEncryptDecrypt(t *testing.T) {
	bob, _ := NewAccount()
	eve, _ := NewAccount()
	label, _ := NewLabel()
	n, err := NewNote(1_234_567, bob.PubKey(), label)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := Encrypt(n, bob.Address())
	if err != nil {
		t.Fatal(err)
	}
	if len(ct) != CipherSize {
		t.Fatalf("cipher is %d bytes, want %d", len(ct), CipherSize)
	}
	got, ok := bob.Decrypt(ct, n.Commitment())
	if !ok || got.Amount != n.Amount || got.Blinding != n.Blinding || got.Label != n.Label {
		t.Fatal("recipient could not decrypt")
	}
	if _, ok := eve.Decrypt(ct, n.Commitment()); ok {
		t.Fatal("another account decrypted the note")
	}
	ct[40] ^= 1
	if _, ok := bob.Decrypt(ct, n.Commitment()); ok {
		t.Fatal("tampered ciphertext accepted")
	}
}

func TestExtDataValidate(t *testing.T) {
	bad := []ExtData{
		{ExtAmount: 5, Fee: 1, Relayer: "g1x"},
		{ExtAmount: -5},
		{Fee: 3},
	}
	for i, e := range bad {
		if e.Validate() == nil {
			t.Errorf("case %d: invalid ext data accepted", i)
		}
	}
}

// The vault realm hard-codes the drain note's commitment.
func TestDrainCommitmentMatchesRealm(t *testing.T) {
	src, err := os.ReadFile("../../realm/r/speakeasy/vault/vault.gno")
	if err != nil {
		t.Fatal(err)
	}
	c := DrainNote().Commitment()
	b := c.Bytes()
	if !strings.Contains(string(src), `drainCommitment = "`+hex.EncodeToString(b[:])+`"`) {
		t.Fatal("vault.gno drainCommitment does not match shielded.DrainNote")
	}
}

func TestViewingKey(t *testing.T) {
	bob, _ := NewAccount()
	eve, _ := NewAccount()
	vk := bob.ViewingKey()
	parsed, err := ParseViewingKey(vk.String())
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Address().String() != bob.Address().String() {
		t.Fatal("viewing key does not reproduce the address")
	}
	label, _ := NewLabel()
	n, _ := NewNote(42, bob.PubKey(), label)
	ct, _ := Encrypt(n, bob.Address())
	got, ok := parsed.Decrypt(ct, n.Commitment())
	if !ok || got.Amount != 42 {
		t.Fatal("viewing key cannot read incoming notes")
	}
	if parsed.Nullifier(n.Commitment(), 7) != bob.Nullifier(n.Commitment(), 7) {
		t.Fatal("viewing key computes different nullifiers")
	}
	if ev := eve.ViewingKey(); ev.Nullifier(n.Commitment(), 7) == bob.Nullifier(n.Commitment(), 7) {
		t.Fatal("another account's viewing key matches")
	}
	// The viewing key carries nk, never sk.
	skb := bob.SK.Bytes()
	if strings.Contains(vk.String(), hex.EncodeToString(skb[:])) {
		t.Fatal("viewing key leaks the spending key")
	}
}

// A viewing key with a substituted nullifier key no longer matches the
// address (pubkey = H(ak, nk)), so an owner cannot fake an audit.
func TestViewingKeyCannotBeForged(t *testing.T) {
	a, _ := NewAccount()
	vk := a.ViewingKey()
	var fake fr.Element
	fake.SetRandom()
	ak, fb, e := vk.AK.Bytes(), fake.Bytes(), vk.enc.Bytes()
	// A forger can always recompute the checksum; it is for typos only.
	forged := withSum(viewPrefix, append(append(ak[:], fb[:]...), e[:]...))
	v, err := ParseViewingKey(forged)
	if err != nil {
		t.Fatal(err)
	}
	if v.Address().String() == a.Address().String() {
		t.Fatal("a viewing key with a different nk still matches the address")
	}
}

// The hash binds the deployment: the same data for another vault or chain
// hashes differently, so a proof cannot be replayed there.
func TestExtDataHashBindsDeployment(t *testing.T) {
	e := ExtData{Vault: "g1vaultA", ChainID: "dev", Recipient: "g1to", ExtAmount: -5, Fee: 1}
	h := e.Hash()
	o := e
	o.Vault = "g1vaultB"
	if o.Hash() == h {
		t.Fatal("another vault must hash differently")
	}
	o = e
	o.ChainID = "test5"
	if o.Hash() == h {
		t.Fatal("another chain must hash differently")
	}
}

// Addresses carry the encryption key the owner key commits to; a key off
// the curve or outside the prime-order subgroup is refused, and a viewing
// key opens what the owner can.
func TestAddressEncryptionKey(t *testing.T) {
	a, _ := NewAccount()
	ad := a.Address()
	got, err := ParseAddress(ad.String())
	if err != nil || got.PubKey != a.PubKey() || got.PubKey != ad.PubKey {
		t.Fatalf("address round trip: %v", err)
	}
	s := ad.String()
	if _, err := ParseAddress(s[:len(addrPrefix)+64] + strings.Repeat("ff", 32)); err == nil {
		t.Fatal("garbage encryption key accepted")
	}
	l, _ := NewLabel()
	n, _ := NewNote(42, a.PubKey(), l)
	ct, err := Encrypt(n, ad)
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := a.ViewingKey().Decrypt(ct, n.Commitment()); !ok || m.Amount != 42 {
		t.Fatal("viewing key cannot open the owner's note")
	}
	b, _ := NewAccount()
	if _, ok := b.Decrypt(ct, n.Commitment()); ok {
		t.Fatal("someone else opened the note")
	}
}

// A one-character typo in an address, key or viewing key is refused.
func TestChecksumCatchesTypos(t *testing.T) {
	a, _ := NewAccount()
	flip := func(s string, i int) string {
		c := byte('0')
		if s[i] == '0' {
			c = '1'
		}
		return s[:i] + string(c) + s[i+1:]
	}
	addr, key, view := a.Address().String(), a.Key(), a.ViewingKey().String()
	for _, i := range []int{len("speakeasy1"), len(addr) / 2, len(addr) - 1} {
		if _, err := ParseAddress(flip(addr, i)); err == nil {
			t.Fatalf("address typo at %d accepted", i)
		}
	}
	if _, err := ParseKey(flip(key, len(key)-10)); err == nil {
		t.Fatal("key typo accepted")
	}
	if _, err := ParseViewingKey(flip(view, len(view)-10)); err == nil {
		t.Fatal("viewing key typo accepted")
	}
	if _, err := ParseViewingKey(view); err != nil {
		t.Fatal(err)
	}
}

// The same signature gives the same account; another gives another.
func TestAccountFromSignature(t *testing.T) {
	sig := []byte(strings.Repeat("s", 64))
	a, err := AccountFromSignature(sig)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := AccountFromSignature(sig)
	c, _ := AccountFromSignature([]byte(strings.Repeat("t", 64)))
	if a.Key() != b.Key() || a.Key() == c.Key() {
		t.Fatal("signature derivation is not deterministic or not distinct")
	}
	if _, err := AccountFromSignature([]byte("short")); err == nil {
		t.Fatal("accepted a short signature")
	}
}
