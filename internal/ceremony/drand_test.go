package ceremony

import (
	"encoding/hex"
	"testing"
	"time"
)

// Round 1000 of quicknet, as every public relay serves it.
const (
	round1000Sig  = "b44679b9a59af2ec876b1a6b1ad52ea9b1615fc3982b19576350f93447cb1125e342b73a8dd2bacbe47e4b6b63ed5e39"
	round1000Rand = "fe290beca10872ef2fb164d2aa4442de4566183ec51c56ff3cd603d930e54fdd"
)

func TestVerifyDrand(t *testing.T) {
	r, err := VerifyDrand(1000, round1000Sig)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(r) != round1000Rand {
		t.Fatalf("randomness %x", r)
	}
	// The same signature is not valid for another round.
	if _, err := VerifyDrand(1001, round1000Sig); err == nil {
		t.Fatal("accepted a signature for the wrong round")
	}
	bad := []byte(round1000Sig)
	bad[10] ^= 1
	if _, err := VerifyDrand(1000, string(bad)); err == nil {
		t.Fatal("accepted a tampered signature")
	}
}

func TestDrandRounds(t *testing.T) {
	if DrandTime(1).Unix() != drandGenesis || DrandTime(2).Unix() != drandGenesis+3 {
		t.Fatal("round times")
	}
	for _, r := range []uint64{1, 2, 1000, 9_000_000} {
		at := DrandTime(r)
		if DrandRoundAt(at) != r || DrandRoundAt(at.Add(-time.Second)) != r || DrandRoundAt(at.Add(-time.Millisecond)) != r || DrandRoundAt(at.Add(time.Millisecond)) != r+1 || DrandRoundAt(at.Add(time.Second)) != r+1 {
			t.Fatalf("round %d", r)
		}
	}
}
