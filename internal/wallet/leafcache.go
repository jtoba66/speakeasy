package wallet

import (
	"bufio"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
)

// FileLeafCache stores a pool's commitments one hex line per leaf, so the
// CLI only downloads new deposits on each run.
type FileLeafCache struct{ Path string }

// LeafCachePath is <wallet dir>/leaves/<chain>/<pool path with / as _>.
func LeafCachePath(walletPath, chainID, pool string) string {
	return filepath.Join(filepath.Dir(walletPath), "leaves", chainID, strings.ReplaceAll(pool, "/", "_")+".txt")
}

func (f FileLeafCache) Load() ([]fr.Element, error) {
	file, err := os.Open(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var out []fr.Element
	sc := bufio.NewScanner(file)
	for sc.Scan() {
		bz, err := hex.DecodeString(strings.TrimSpace(sc.Text()))
		if err != nil || len(bz) != 32 {
			return nil, nil // corrupt cache: resync from scratch
		}
		var e fr.Element
		if err := e.SetBytesCanonical(bz); err != nil {
			return nil, nil
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

func (f FileLeafCache) Save(leaves []fr.Element) error {
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return err
	}
	var b strings.Builder
	for _, e := range leaves {
		bz := e.Bytes()
		b.WriteString(hex.EncodeToString(bz[:]))
		b.WriteByte('\n')
	}
	tmp := f.Path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.Path)
}
