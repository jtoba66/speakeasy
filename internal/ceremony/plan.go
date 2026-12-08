package ceremony

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	curve "github.com/consensys/gnark-crypto/ecc/bn254"
	"github.com/consensys/gnark/backend/groth16"
	groth16bn254 "github.com/consensys/gnark/backend/groth16/bn254"
)

// Plan is what a ceremony announces before anyone contributes, kept in
// <dir>/plan.json and served at /transcript/plan.json. It cannot change
// once written: when the ceremony closes, how many contributions it needs,
// which future drand round seals it, and the hashes of the starting state
// every contributor's work must build on.
type Plan struct {
	Announced        time.Time         `json:"announced"`
	ClosesAt         time.Time         `json:"closes_at"`
	MinContributions int               `json:"min_contributions"`
	Beacon           PlannedBeacon     `json:"beacon"`
	SRS              string            `json:"srs_sha256"`
	Start            map[string]string `json:"start_sha256"` // per circuit
}

// PlannedBeacon is the drand round announced to seal the ceremony.
type PlannedBeacon struct {
	Network   string    `json:"network"`
	ChainHash string    `json:"chain_hash"`
	Round     uint64    `json:"round"`
	Time      time.Time `json:"time"`
	URL       string    `json:"url"`
}

// Closed records when the ceremony stopped taking contributions.
type Closed struct {
	Time          time.Time `json:"time"`
	Contributions int       `json:"contributions"`
	Why           string    `json:"why"`
}

const (
	planFile   = "plan.json"
	closedFile = "closed.json"
	beaconFile = "beacon.json"
)

// NewPlan builds the announcement for a ceremony closing at closesAt. The
// beacon round is the first one due at least beaconDelay after the close,
// so nobody can know its value while contributions are still accepted.
func NewPlan(closesAt time.Time, minContrib int, beaconDelay time.Duration) (*Plan, error) {
	if !closesAt.After(time.Now()) {
		return nil, errors.New("the closing time must be in the future")
	}
	if minContrib < 1 {
		return nil, errors.New("at least one contribution is needed")
	}
	if beaconDelay < time.Minute {
		return nil, errors.New("the beacon must come at least a minute after the close")
	}
	closesAt = closesAt.Truncate(time.Second).UTC()
	r := DrandRoundAt(closesAt.Add(beaconDelay))
	return &Plan{
		ClosesAt:         closesAt,
		MinContributions: minContrib,
		Beacon: PlannedBeacon{Network: DrandNetwork, ChainHash: DrandChainHash, Round: r, Time: DrandTime(r),
			URL: fmt.Sprintf("%s/%s/public/%d", DrandRelays[0], DrandChainHash, r)},
	}, nil
}

// LoadPlan reads a ceremony's announcement (nil if it has none).
func LoadPlan(dir string) (*Plan, error) {
	raw, err := os.ReadFile(filepath.Join(dir, planFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p := new(Plan)
	if err := json.Unmarshal(raw, p); err != nil {
		return nil, fmt.Errorf("ceremony: %s: %w", planFile, err)
	}
	return p, nil
}

// LoadClosed reads the closing record (nil while open).
func LoadClosed(dir string) (*Closed, error) {
	raw, err := os.ReadFile(filepath.Join(dir, closedFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c := new(Closed)
	return c, json.Unmarshal(raw, c)
}

func writeJSONFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// CheckKeys refuses verifying keys that accept forged proofs: [δ]₂ equal
// to [γ]₂ or to the generator, which is what a skipped or empty phase 2
// leaves behind.
func CheckKeys(vk groth16.VerifyingKey) error {
	k, ok := vk.(*groth16bn254.VerifyingKey)
	if !ok {
		return errors.New("ceremony: unexpected verifying key type")
	}
	_, _, _, g2 := curve.Generators()
	switch {
	case k.G2.Delta.Equal(&k.G2.Gamma):
		return errors.New("ceremony: delta equals gamma in the verifying key: proofs could be forged")
	case k.G2.Delta.Equal(&g2):
		return errors.New("ceremony: delta is the generator in the verifying key: phase 2 had no effect")
	}
	return nil
}

// AnnouncedBeacon returns the seal input for a ceremony with a plan: the
// randomness of the announced drand round, after checking the ceremony is
// closed and has enough contributions. The verified round is saved as
// beacon.json so anyone can check it later; an existing beacon.json is
// re-verified instead of fetched again.
func AnnouncedBeacon(ctx context.Context, dir string) ([]byte, *Beacon, error) {
	plan, err := LoadPlan(dir)
	if err != nil {
		return nil, nil, err
	}
	if plan == nil {
		return nil, nil, errors.New("this ceremony announced no plan, so it has no beacon round: pass -beacon (dry runs only)")
	}
	closed, err := LoadClosed(dir)
	if err != nil {
		return nil, nil, err
	}
	if closed == nil {
		return nil, nil, errors.New("the ceremony is still open: close it (or wait for its closing time) before sealing")
	}
	var log []Contribution
	if raw, err := os.ReadFile(filepath.Join(dir, logFile)); err == nil {
		if err := json.Unmarshal(raw, &log); err != nil {
			return nil, nil, err
		}
	}
	if len(log) < plan.MinContributions {
		return nil, nil, fmt.Errorf("the ceremony has %d contributions; its plan requires at least %d, so it cannot be sealed (run a new ceremony)", len(log), plan.MinContributions)
	}
	b, err := VerifyBeaconFile(dir, plan)
	if err != nil {
		return nil, nil, err
	}
	if b == nil {
		if b, err = FetchDrand(ctx, plan.Beacon.Round); err != nil {
			return nil, nil, err
		}
		if err := writeJSONFile(filepath.Join(dir, beaconFile), b); err != nil {
			return nil, nil, err
		}
	}
	r, _ := hex.DecodeString(b.Randomness)
	return r, b, nil
}

// VerifyBeaconFile checks a saved beacon.json against the plan and drand's
// key (nil, nil when there is none yet).
func VerifyBeaconFile(dir string, plan *Plan) (*Beacon, error) {
	raw, err := os.ReadFile(filepath.Join(dir, beaconFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b := new(Beacon)
	if err := json.Unmarshal(raw, b); err != nil {
		return nil, err
	}
	if b.Round != plan.Beacon.Round || b.ChainHash != plan.Beacon.ChainHash {
		return nil, fmt.Errorf("%s is for drand round %d, but the plan announced round %d", beaconFile, b.Round, plan.Beacon.Round)
	}
	r, err := VerifyDrand(b.Round, b.Signature)
	if err != nil {
		return nil, err
	}
	if hex.EncodeToString(r) != b.Randomness {
		return nil, fmt.Errorf("%s: randomness does not match the signature", beaconFile)
	}
	return b, nil
}

// AuditFiles checks what a transcript claims against its files: every
// logged hash matches its NNNN.ph2 file, and srs.bin matches the plan.
// It does not verify the contributions themselves (Seal2 does).
func AuditFiles(dir string, circuits []string) (*Plan, []Contribution, error) {
	var log []Contribution
	raw, err := os.ReadFile(filepath.Join(dir, logFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	if err == nil {
		if err := json.Unmarshal(raw, &log); err != nil {
			return nil, nil, err
		}
	}
	for _, c := range circuits {
		got, err := files(filepath.Join(dir, c), "ph2")
		if err != nil {
			return nil, nil, err
		}
		if len(got) != len(log) {
			return nil, nil, fmt.Errorf("%s: %d contribution files but %d log entries", c, len(got), len(log))
		}
		for i, f := range got {
			h, err := fileSHA256(f)
			if err != nil {
				return nil, nil, err
			}
			if h != log[i].SHA256[c] {
				return nil, nil, fmt.Errorf("%s: %s does not match log entry #%d", c, filepath.Base(f), log[i].N)
			}
		}
	}
	plan, err := LoadPlan(dir)
	if err != nil || plan == nil {
		return plan, log, err
	}
	h, err := fileSHA256(filepath.Join(dir, "srs.bin"))
	if err != nil {
		return nil, nil, err
	}
	if h != plan.SRS {
		return nil, nil, errors.New("srs.bin does not match the hash in plan.json")
	}
	return plan, log, nil
}
