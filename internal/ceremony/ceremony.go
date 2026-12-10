// Package ceremony runs the multi-party Groth16 setup for the pool's
// circuits, so no single party knows the toxic waste. The keys are sound as
// long as at least one contributor in each phase destroys their randomness.
//
// The transcript is a directory:
//
//	phase1/0001.ph1 ...         universal powers-of-tau contributions
//	srs.bin                     phase 1 sealed with a public random beacon
//	<circuit>/0001.ph2 ...      per-circuit contributions
//
// Contributors receive the latest file, run Contribute, and send back the
// next one; anyone can re-verify the whole chain from the files alone.
package ceremony

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/backend/groth16/bn254/mpcsetup"
	cs "github.com/consensys/gnark/constraint/bn254"

	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// Circuits are the circuits the pool needs keys for.
var Circuits = []string{zk.Insert, zk.Withdraw, zk.Transact}

// DomainSize is the phase 1 size: the next power of two above the largest
// circuit (insert, 279,872 constraints -> 2^19).
func DomainSize() (uint64, error) {
	var max int
	for _, c := range Circuits {
		ccs, err := zk.Compile(c)
		if err != nil {
			return 0, err
		}
		if n := ccs.GetNbConstraints(); n > max {
			max = n
		}
	}
	return ecc.NextPowerOfTwo(uint64(max)), nil
}

// Domain overrides the phase 1 size (0: DomainSize), for dry runs on a
// subset of the circuits.
var Domain uint64

func domain() (uint64, error) {
	if Domain > 0 {
		return Domain, nil
	}
	return DomainSize()
}

func files(dir, ext string) ([]string, error) {
	m, err := filepath.Glob(filepath.Join(dir, "*."+ext))
	if err != nil {
		return nil, err
	}
	sort.Strings(m)
	return m, nil
}

func readInto(path string, v io.ReaderFrom) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	n, err := v.ReadFrom(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if int(n) != len(raw) {
		return fmt.Errorf("%s: trailing bytes", path)
	}
	return nil
}

// write saves v to path and returns the file's SHA-256 for the public log.
func write(path string, v io.WriterTo) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if _, err := v.WriteTo(&buf); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		return "", err
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

func next(dir, ext string, existing []string) string {
	return filepath.Join(dir, fmt.Sprintf("%04d.%s", len(existing)+1, ext))
}

// Contribute1 adds a phase 1 contribution and returns (file, sha256).
// The domain size is DomainSize() unless Domain overrides it.
func Contribute1(dir string) (string, string, error) {
	pdir := filepath.Join(dir, "phase1")
	prev, err := files(pdir, "ph1")
	if err != nil {
		return "", "", err
	}
	var p mpcsetup.Phase1
	if len(prev) == 0 {
		n, err := domain()
		if err != nil {
			return "", "", err
		}
		p.Initialize(n)
	} else if err := readInto(prev[len(prev)-1], &p); err != nil {
		return "", "", err
	}
	p.Contribute()
	out := next(pdir, "ph1", prev)
	sum, err := write(out, &p)
	return out, sum, err
}

// Seal1 verifies every phase 1 contribution and seals it with a public
// beacon (e.g. a future drand round), writing srs.bin.
func Seal1(dir string, beacon []byte) (string, error) {
	prev, err := files(filepath.Join(dir, "phase1"), "ph1")
	if err != nil {
		return "", err
	}
	if len(prev) == 0 {
		return "", errors.New("no phase 1 contributions")
	}
	contribs := make([]*mpcsetup.Phase1, len(prev))
	for i, f := range prev {
		contribs[i] = new(mpcsetup.Phase1)
		if err := readInto(f, contribs[i]); err != nil {
			return "", err
		}
	}
	n, err := domain()
	if err != nil {
		return "", err
	}
	srs, err := mpcsetup.VerifyPhase1(n, beacon, contribs...)
	if err != nil {
		return "", fmt.Errorf("phase 1 verification failed: %w", err)
	}
	return write(filepath.Join(dir, "srs.bin"), &srs)
}

func loadSRS(dir string) (*mpcsetup.SrsCommons, error) {
	var srs mpcsetup.SrsCommons
	if err := readInto(filepath.Join(dir, "srs.bin"), &srs); err != nil {
		return nil, err
	}
	return &srs, nil
}

// compile builds a circuit's constraint system (replaced in tests).
var compile = zk.Compile

func r1cs(circuit string) (*cs.R1CS, error) {
	ccs, err := compile(circuit)
	if err != nil {
		return nil, err
	}
	r, ok := ccs.(*cs.R1CS)
	if !ok {
		return nil, errors.New("unexpected constraint system type")
	}
	return r, nil
}

// Contribute2 adds a phase 2 contribution for one circuit.
func Contribute2(dir, circuit string) (string, string, error) {
	cdir := filepath.Join(dir, circuit)
	prev, err := files(cdir, "ph2")
	if err != nil {
		return "", "", err
	}
	p, err := Head(dir, circuit)
	if err != nil {
		return "", "", err
	}
	p.Contribute()
	out := next(cdir, "ph2", prev)
	sum, err := write(out, p)
	return out, sum, err
}

// initFile holds a circuit's phase 2 starting point (Initialize's output,
// no contribution), so contributors need only the latest file. It is
// deterministic: anyone can recompute it from the circuit and srs.bin.
const initFile = "init.bin"

// Head returns the state the next phase 2 contribution builds on: the
// latest contribution, or the initial state (computed once and cached).
func Head(dir, circuit string) (*mpcsetup.Phase2, error) {
	cdir := filepath.Join(dir, circuit)
	prev, err := files(cdir, "ph2")
	if err != nil {
		return nil, err
	}
	p := new(mpcsetup.Phase2)
	if len(prev) > 0 {
		return p, readInto(prev[len(prev)-1], p)
	}
	if err := readInto(filepath.Join(cdir, initFile), p); err == nil {
		return p, nil
	}
	srs, err := loadSRS(dir)
	if err != nil {
		return nil, fmt.Errorf("phase 1 must be sealed or imported first: %w", err)
	}
	r, err := r1cs(circuit)
	if err != nil {
		return nil, err
	}
	p.Initialize(r, srs)
	if _, err := write(filepath.Join(cdir, initFile), p); err != nil {
		return nil, err
	}
	return p, nil
}

// StartHash recomputes a circuit's starting state from the circuit and
// srs.bin and returns its SHA-256, to compare with the announced one.
func StartHash(dir, circuit string) (string, error) {
	srs, err := loadSRS(dir)
	if err != nil {
		return "", err
	}
	r, err := r1cs(circuit)
	if err != nil {
		return "", err
	}
	p := new(mpcsetup.Phase2)
	p.Initialize(r, srs)
	h := sha256.New()
	if _, err := p.WriteTo(h); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// HeadFile is the path of the file Head reads (after Head has run once).
func HeadFile(dir, circuit string) (string, error) {
	cdir := filepath.Join(dir, circuit)
	prev, err := files(cdir, "ph2")
	if err != nil {
		return "", err
	}
	if len(prev) > 0 {
		return prev[len(prev)-1], nil
	}
	return filepath.Join(cdir, initFile), nil
}

// Seal2 verifies a circuit's phase 2 chain, seals it with the beacon, and
// returns the final keys.
func Seal2(dir, circuit string, beacon []byte) (*zk.Keys, error) {
	prev, err := files(filepath.Join(dir, circuit), "ph2")
	if err != nil {
		return nil, err
	}
	if len(prev) == 0 {
		return nil, fmt.Errorf("no phase 2 contributions for %s", circuit)
	}
	contribs := make([]*mpcsetup.Phase2, len(prev))
	for i, f := range prev {
		contribs[i] = new(mpcsetup.Phase2)
		if err := readInto(f, contribs[i]); err != nil {
			return nil, err
		}
	}
	srs, err := loadSRS(dir)
	if err != nil {
		return nil, err
	}
	r, err := r1cs(circuit)
	if err != nil {
		return nil, err
	}
	pk, vk, err := mpcsetup.VerifyPhase2(r, srs, beacon, contribs...)
	if err != nil {
		return nil, fmt.Errorf("%s phase 2 verification failed: %w", circuit, err)
	}
	if err := CheckKeys(vk); err != nil {
		return nil, fmt.Errorf("%s: %w", circuit, err)
	}
	return &zk.Keys{CS: r, PK: pk, VK: vk}, nil
}
