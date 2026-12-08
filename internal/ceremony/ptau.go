package ceremony

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"

	"github.com/consensys/gnark-crypto/ecc"
	curve "github.com/consensys/gnark-crypto/ecc/bn254"
	"github.com/consensys/gnark-crypto/ecc/bn254/fp"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark/backend/groth16/bn254/mpcsetup"
	"golang.org/x/crypto/blake2b"
)

// Phase 1 can come from a public powers-of-tau ceremony instead of running
// one: the Perpetual Powers of Tau (PSE) for BN254 has many independent
// contributors and publishes snarkjs .ptau files. Importing one means only
// phase 2 (per circuit) needs this project's own contributors, which is
// how Tornado Cash and most Groth16 deployments did it.
//
// The .ptau format (snarkjs binfile): "ptau", version, section count, then
// sections of (id u32, size u64, data). Section 1 is the header (n8, q,
// power); 2..6 are tauG1 (2·2^power−1 points), tauG2, alphaTauG1,
// betaTauG1 (2^power each) and betaG2 (one point). Coordinates are
// little-endian Montgomery form, which is exactly gnark's fp.Element limb
// layout; the point at infinity is all zeros.

const (
	secHeader = 1
	secTauG1  = 2
	secTauG2  = 3
	secAlpha  = 4
	secBeta   = 5
	secBetaG2 = 6
)

// FileHash is the BLAKE2b-512 of a .ptau file, the hash the Perpetual
// Powers of Tau publishes for each file. Consistency checks cannot tell a
// genuine file from one whose τ someone knows, so compare this against the
// published list before importing.
func FileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h, _ := blake2b.New512(nil)
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ImportPtau reads a .ptau file, checks it, truncates it to the domain
// size n (a power of two; use DomainSize for the project's circuits) and
// writes it as the sealed phase 1 (srs.bin) in dir. It returns the SHA-256
// of srs.bin.
func ImportPtau(dir, path string, n uint64) (string, error) {
	srs, err := ReadPtau(path, n)
	if err != nil {
		return "", err
	}
	if err := CheckSRS(srs); err != nil {
		return "", err
	}
	return write(filepath.Join(dir, "srs.bin"), srs)
}

// ReadPtau decodes the first n powers (2n−1 for tauG1) from a .ptau file.
func ReadPtau(path string, n uint64) (*mpcsetup.SrsCommons, error) {
	if n == 0 || ecc.NextPowerOfTwo(n) != n {
		return nil, errors.New("ptau: domain size must be a power of two")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil || string(magic[:]) != "ptau" {
		return nil, errors.New("ptau: not a .ptau file")
	}
	var hdr struct{ Version, NSections uint32 }
	if err := binary.Read(f, binary.LittleEndian, &hdr); err != nil {
		return nil, err
	}
	// Index sections by id, then read the ones needed in order.
	type span struct{ off, size int64 }
	secs := map[uint32]span{}
	pos := int64(12)
	for i := uint32(0); i < hdr.NSections; i++ {
		var s struct {
			ID   uint32
			Size uint64
		}
		if _, err := f.Seek(pos, io.SeekStart); err != nil {
			return nil, err
		}
		if err := binary.Read(f, binary.LittleEndian, &s); err != nil {
			return nil, fmt.Errorf("ptau: section table: %w", err)
		}
		secs[s.ID] = span{pos + 12, int64(s.Size)}
		pos += 12 + int64(s.Size)
	}
	h, ok := secs[secHeader]
	if !ok {
		return nil, errors.New("ptau: no header")
	}
	if _, err := f.Seek(h.off, io.SeekStart); err != nil {
		return nil, err
	}
	var n8 uint32
	if err := binary.Read(f, binary.LittleEndian, &n8); err != nil {
		return nil, fmt.Errorf("ptau: header: %w", err)
	}
	if n8 != 32 {
		return nil, fmt.Errorf("ptau: field size %d bytes, want 32 (BN254)", n8)
	}
	q := make([]byte, 32)
	if _, err := io.ReadFull(f, q); err != nil {
		return nil, fmt.Errorf("ptau: header: %w", err)
	}
	if new(big.Int).SetBytes(reverse(q)).Cmp(fp.Modulus()) != 0 {
		return nil, errors.New("ptau: not a BN254 file")
	}
	var power uint32
	if err := binary.Read(f, binary.LittleEndian, &power); err != nil {
		return nil, fmt.Errorf("ptau: header: %w", err)
	}
	if power > 30 {
		return nil, fmt.Errorf("ptau: implausible power %d", power)
	}
	if uint64(1)<<power < n {
		return nil, fmt.Errorf("ptau: file has 2^%d powers, circuits need %d", power, n)
	}

	srs := new(mpcsetup.SrsCommons)
	readG1 := func(id uint32, count uint64) ([]curve.G1Affine, error) {
		s, ok := secs[id]
		if !ok || uint64(s.size) < count*64 {
			return nil, fmt.Errorf("ptau: section %d missing or short", id)
		}
		f.Seek(s.off, io.SeekStart)
		r := bufio.NewReaderSize(f, 1<<20)
		out := make([]curve.G1Affine, count)
		buf := make([]byte, 64)
		for i := range out {
			if _, err := io.ReadFull(r, buf); err != nil {
				return nil, err
			}
			if err := lem(&out[i].X, buf[0:]); err != nil {
				return nil, err
			}
			if err := lem(&out[i].Y, buf[32:]); err != nil {
				return nil, err
			}
			// No point may be infinity: that would mean τ, α or β is 0.
			if out[i].IsInfinity() || !out[i].IsOnCurve() {
				return nil, fmt.Errorf("ptau: section %d point %d is infinity or not on the curve", id, i)
			}
		}
		return out, nil
	}
	readG2 := func(id uint32, count uint64) ([]curve.G2Affine, error) {
		s, ok := secs[id]
		if !ok || uint64(s.size) < count*128 {
			return nil, fmt.Errorf("ptau: section %d missing or short", id)
		}
		f.Seek(s.off, io.SeekStart)
		r := bufio.NewReaderSize(f, 1<<20)
		out := make([]curve.G2Affine, count)
		buf := make([]byte, 128)
		for i := range out {
			if _, err := io.ReadFull(r, buf); err != nil {
				return nil, err
			}
			for j, e := range []*fp.Element{&out[i].X.A0, &out[i].X.A1, &out[i].Y.A0, &out[i].Y.A1} {
				if err := lem(e, buf[32*j:]); err != nil {
					return nil, err
				}
			}
			if out[i].IsInfinity() || !out[i].IsOnCurve() || !out[i].IsInSubGroup() {
				return nil, fmt.Errorf("ptau: section %d point %d is infinity or not in G2", id, i)
			}
		}
		return out, nil
	}
	if srs.G1.Tau, err = readG1(secTauG1, 2*n-1); err != nil {
		return nil, err
	}
	if srs.G1.AlphaTau, err = readG1(secAlpha, n); err != nil {
		return nil, err
	}
	if srs.G1.BetaTau, err = readG1(secBeta, n); err != nil {
		return nil, err
	}
	if srs.G2.Tau, err = readG2(secTauG2, n); err != nil {
		return nil, err
	}
	b, err := readG2(secBetaG2, 1)
	if err != nil {
		return nil, err
	}
	srs.G2.Beta = b[0]
	return srs, nil
}

// lem decodes a little-endian Montgomery coordinate, refusing values >= p.
func lem(e *fp.Element, b []byte) error {
	for i := 0; i < 4; i++ {
		e[i] = binary.LittleEndian.Uint64(b[8*i:])
	}
	// Montgomery form of a canonical value is itself below p.
	raw := new(big.Int).SetBytes(reverse(append([]byte(nil), b[:32]...)))
	if raw.Cmp(fp.Modulus()) >= 0 {
		return errors.New("ptau: coordinate out of range")
	}
	return nil
}

func reverse(b []byte) []byte {
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}
	return b
}

// CheckSRS verifies that an SRS is a consistent powers-of-tau sequence for
// one (τ, α, β): every vector is successive powers of the same τ, the
// generators come first, and α, β match across groups. It uses random
// linear combinations, so one pairing check covers a whole vector. It does
// not (cannot) check who contributed; the public ceremony's transcript
// covers that.
func CheckSRS(s *mpcsetup.SrsCommons) error {
	n := len(s.G1.AlphaTau)
	if n < 2 || len(s.G1.Tau) != 2*n-1 || len(s.G1.BetaTau) != n || len(s.G2.Tau) != n {
		return errors.New("srs: inconsistent lengths")
	}
	_, _, g1, g2 := curve.Generators()
	if !s.G1.Tau[0].Equal(&g1) || !s.G2.Tau[0].Equal(&g2) {
		return errors.New("srs: does not start with the generators")
	}
	// Degenerate secrets: τ, α or β of 0 makes points infinity, and τ = ±1
	// makes the powers repeat. Every ratio check would still pass.
	var negG1 curve.G1Affine
	negG1.Neg(&g1)
	for _, p := range [][]curve.G1Affine{s.G1.Tau, s.G1.AlphaTau, s.G1.BetaTau} {
		for i := range p {
			if p[i].IsInfinity() {
				return errors.New("srs: contains the point at infinity (a zero secret)")
			}
		}
	}
	// A τ of small multiplicative order (a root of unity) makes the powers
	// cycle back to the generator; every ratio check would still pass.
	for i := 1; i < len(s.G1.Tau); i++ {
		if s.G1.Tau[i].Equal(&g1) {
			return errors.New("srs: tau has small order (powers repeat)")
		}
	}
	for i := range s.G2.Tau {
		if s.G2.Tau[i].IsInfinity() {
			return errors.New("srs: contains the point at infinity (a zero secret)")
		}
	}
	if s.G2.Beta.IsInfinity() {
		return errors.New("srs: beta is zero")
	}
	if s.G1.Tau[1].Equal(&g1) || s.G1.Tau[1].Equal(&negG1) {
		return errors.New("srs: tau is ±1")
	}
	tau2 := s.G2.Tau[1]
	// sameRatioG1 checks v[i+1] = τ·v[i] for all i via Σrᵢv[i+1] vs Σrᵢv[i].
	sameRatioG1 := func(v []curve.G1Affine, name string) error {
		r := randScalars(len(v) - 1)
		var hi, lo curve.G1Affine
		if _, err := hi.MultiExp(v[1:], r, ecc.MultiExpConfig{}); err != nil {
			return err
		}
		if _, err := lo.MultiExp(v[:len(v)-1], r, ecc.MultiExpConfig{}); err != nil {
			return err
		}
		var neg curve.G1Affine
		neg.Neg(&lo)
		ok, err := curve.PairingCheck([]curve.G1Affine{hi, neg}, []curve.G2Affine{g2, tau2})
		if err != nil || !ok {
			return fmt.Errorf("srs: %s is not a powers-of-tau sequence", name)
		}
		return nil
	}
	if err := sameRatioG1(s.G1.Tau, "tauG1"); err != nil {
		return err
	}
	if err := sameRatioG1(s.G1.AlphaTau, "alphaTauG1"); err != nil {
		return err
	}
	if err := sameRatioG1(s.G1.BetaTau, "betaTauG1"); err != nil {
		return err
	}
	// tauG2: e(τ₁, Σrᵢv[i]) = e(g1, Σrᵢv[i+1]).
	r := randScalars(n - 1)
	var hi, lo curve.G2Affine
	if _, err := hi.MultiExp(s.G2.Tau[1:], r, ecc.MultiExpConfig{}); err != nil {
		return err
	}
	if _, err := lo.MultiExp(s.G2.Tau[:n-1], r, ecc.MultiExpConfig{}); err != nil {
		return err
	}
	var negT curve.G1Affine
	negT.Neg(&s.G1.Tau[1])
	if ok, err := curve.PairingCheck([]curve.G1Affine{negT, g1}, []curve.G2Affine{lo, hi}); err != nil || !ok {
		return errors.New("srs: tauG2 is not a powers-of-tau sequence")
	}
	// β in G1 and G2 agree: e(βτ⁰₁, g2) = e(g1, β₂).
	var negB curve.G1Affine
	negB.Neg(&s.G1.BetaTau[0])
	if ok, err := curve.PairingCheck([]curve.G1Affine{negB, g1}, []curve.G2Affine{g2, s.G2.Beta}); err != nil || !ok {
		return errors.New("srs: beta differs between G1 and G2")
	}
	return nil
}

func randScalars(n int) []fr.Element {
	out := make([]fr.Element, n)
	for i := range out {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			panic("srs: no randomness: " + err.Error())
		}
		out[i].SetBytes(b[:]) // 128-bit challenges
	}
	return out
}

// WritePtau writes an SRS as a .ptau file (header and sections 2..6), for
// tests and for exporting this project's own phase 1.
func WritePtau(path string, s *mpcsetup.SrsCommons) error {
	n := uint64(len(s.G1.AlphaTau))
	power := uint32(0)
	for uint64(1)<<power < n {
		power++
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	le := func(v any) { binary.Write(w, binary.LittleEndian, v) }
	putFp := func(e *fp.Element) {
		for i := 0; i < 4; i++ {
			le(e[i])
		}
	}
	w.WriteString("ptau")
	le(uint32(1))
	le(uint32(6))
	q := reverse(fp.Modulus().FillBytes(make([]byte, 32)))
	le(uint32(secHeader))
	le(uint64(4 + 32 + 4 + 4))
	le(uint32(32))
	w.Write(q)
	le(power)
	le(power)
	g1s := func(id uint32, v []curve.G1Affine) {
		le(id)
		le(uint64(len(v) * 64))
		for i := range v {
			putFp(&v[i].X)
			putFp(&v[i].Y)
		}
	}
	g2s := func(id uint32, v []curve.G2Affine) {
		le(id)
		le(uint64(len(v) * 128))
		for i := range v {
			putFp(&v[i].X.A0)
			putFp(&v[i].X.A1)
			putFp(&v[i].Y.A0)
			putFp(&v[i].Y.A1)
		}
	}
	g1s(secTauG1, s.G1.Tau)
	g2s(secTauG2, s.G2.Tau)
	g1s(secAlpha, s.G1.AlphaTau)
	g1s(secBeta, s.G1.BetaTau)
	g2s(secBetaG2, []curve.G2Affine{s.G2.Beta})
	return w.Flush()
}
