package ceremony

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	bls "github.com/consensys/gnark-crypto/ecc/bls12-381"
)

// The final beacon comes from drand's quicknet, the League of Entropy's
// public randomness network: a new value every 3 seconds, each a threshold
// BLS signature over its round number that nobody can compute in advance.
// The ceremony announces a round due after it closes; seal2 fetches that
// round and checks its signature against the network's public key below,
// so no relay has to be trusted.
const (
	DrandNetwork   = "drand quicknet"
	DrandChainHash = "52db9ba70e0cc0f6eaf7803dd07447a1f5477735fd3f661792ba94600c84e971"
	drandPublicKey = "83cf0f2896adee7eb8b5f01fcad3912212c437e0073e911fb90022d3e760183c8c4b450b6a0a6c3ac6a5776a2d1064510d1fec758c921cc22b0e17e63aaf4bcb5ed66304de9cf809bd274ca73bab4af5a6e9c76a4bc09e76eae8991ef5ece45a"
	drandGenesis   = 1692803367
	drandPeriod    = 3
	drandDST       = "BLS_SIG_BLS12381G1_XMD:SHA-256_SSWU_RO_NUL_"
)

// DrandRelays serve the same signed values; any one valid answer is enough.
var DrandRelays = []string{"https://api.drand.sh", "https://api2.drand.sh", "https://api3.drand.sh", "https://drand.cloudflare.com"}

// DrandRoundAt is the first round published at or after t.
func DrandRoundAt(t time.Time) uint64 {
	s := t.Unix() - drandGenesis
	if t.Nanosecond() > 0 {
		s++ // round up: the round must not come before t
	}
	if s <= 0 {
		return 1
	}
	r := uint64(s/drandPeriod) + 1
	if s%drandPeriod != 0 {
		r++
	}
	return r
}

// DrandTime is when round r is published.
func DrandTime(r uint64) time.Time {
	return time.Unix(drandGenesis+int64(r-1)*drandPeriod, 0).UTC()
}

// Beacon is a verified drand value.
type Beacon struct {
	Network    string `json:"network"`
	ChainHash  string `json:"chain_hash"`
	Round      uint64 `json:"round"`
	Signature  string `json:"signature"`
	Randomness string `json:"randomness"` // sha256 of the signature: the seal input
}

// VerifyDrand checks a quicknet signature for round and returns the
// round's randomness.
func VerifyDrand(round uint64, sigHex string) ([]byte, error) {
	sigB, err := hex.DecodeString(sigHex)
	if err != nil || len(sigB) != bls.SizeOfG1AffineCompressed {
		return nil, errors.New("drand: malformed signature")
	}
	var sig bls.G1Affine
	if _, err := sig.SetBytes(sigB); err != nil {
		return nil, fmt.Errorf("drand: bad signature point: %w", err)
	}
	pkB, _ := hex.DecodeString(drandPublicKey)
	var pk bls.G2Affine
	if _, err := pk.SetBytes(pkB); err != nil {
		return nil, fmt.Errorf("drand: bad public key: %w", err)
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], round)
	digest := sha256.Sum256(msg[:])
	h, err := bls.HashToG1(digest[:], []byte(drandDST))
	if err != nil {
		return nil, err
	}
	_, _, _, g2 := bls.Generators()
	var negG2 bls.G2Affine
	negG2.Neg(&g2)
	ok, err := bls.PairingCheck([]bls.G1Affine{sig, h}, []bls.G2Affine{negG2, pk})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("drand: signature for round %d does not verify", round)
	}
	r := sha256.Sum256(sigB)
	return r[:], nil
}

// FetchDrand gets round from the relays and returns the first answer whose
// signature verifies. It fails if the round is not out yet.
func FetchDrand(ctx context.Context, round uint64) (*Beacon, error) {
	if at := DrandTime(round); time.Now().Before(at) {
		return nil, fmt.Errorf("drand round %d is due at %s; it is not out yet", round, at.Format(time.RFC3339))
	}
	hc := &http.Client{Timeout: 15 * time.Second}
	var errs []error
	for _, relay := range DrandRelays {
		u := fmt.Sprintf("%s/%s/public/%d", relay, DrandChainHash, round)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		resp, err := hc.Do(req)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", relay, err))
			continue
		}
		var v struct {
			Round     uint64 `json:"round"`
			Signature string `json:"signature"`
		}
		err = json.NewDecoder(resp.Body).Decode(&v)
		resp.Body.Close()
		if err != nil || v.Round != round {
			errs = append(errs, fmt.Errorf("%s: unexpected answer", relay))
			continue
		}
		rnd, err := VerifyDrand(round, v.Signature)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", relay, err))
			continue
		}
		return &Beacon{Network: DrandNetwork, ChainHash: DrandChainHash, Round: round, Signature: v.Signature, Randomness: hex.EncodeToString(rnd)}, nil
	}
	return nil, fmt.Errorf("drand round %d: no relay gave a valid answer: %w", round, errors.Join(errs...))
}
