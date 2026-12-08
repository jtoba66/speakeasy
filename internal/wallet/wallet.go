// Package wallet stores a user's notes on disk. The file is the only copy of
// the spending secrets: lose it and the funds are gone, leak it and anyone
// can withdraw them.
package wallet

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Entry is one note and what is known about it.
type Entry struct {
	Note      string    `json:"note"`
	Index     uint64    `json:"index"`
	Pool      string    `json:"pool"`
	ChainID   string    `json:"chain_id"`
	DepositTx string    `json:"deposit_tx"`
	Created   time.Time `json:"created"`
	// Pending means the deposit's outcome is unknown (e.g. a broadcast
	// timeout). The note is kept; `speakeasy notes -sync` resolves it.
	Pending bool   `json:"pending,omitempty"`
	Spent   bool   `json:"spent"`
	SpendTx string `json:"spend_tx,omitempty"`
	// Counter is set for notes derived from the shielded account key
	// (note.Derive): the account's backup key recovers them.
	Counter *uint64 `json:"counter,omitempty"`
}

// Wallet is the on-disk note list. Open takes an exclusive lock on
// <path>.lock that Close releases, so two CLI runs on one wallet cannot
// overwrite each other's notes.
type Wallet struct {
	path  string
	lock  *os.File
	Notes []Entry `json:"notes"`
	// Accounts holds vault spending keys by "<chain id>|<vault path>".
	Accounts map[string]string `json:"accounts,omitempty"`
	// Deposits records public vault deposits (amount, time, source
	// address), so withdrawals can warn when they would be linkable.
	Deposits []Deposit `json:"deposits,omitempty"`
}

// Deposit is one public vault deposit made from this wallet.
type Deposit struct {
	Vault  string `json:"vault"` // "<chain id>|<vault path>"
	Amount int64  `json:"amount"`
	From   string `json:"from"`
	Time   int64  `json:"time"` // unix seconds
}

// DefaultPath is ~/.speakeasy/wallet.json.
func DefaultPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".speakeasy", "wallet.json")
}

// Open loads a wallet (empty if the file does not exist) and locks it.
// Call Close when done.
func Open(path string) (*Wallet, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("wallet %s is in use by another speakeasy process", path)
	}
	w := &Wallet{path: path, lock: lock}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return w, nil
	}
	if err != nil {
		w.Close()
		return nil, err
	}
	if err := json.Unmarshal(raw, w); err != nil {
		w.Close()
		return nil, fmt.Errorf("wallet %s is corrupt: %w (restore from backup)", path, err)
	}
	return w, nil
}

// Close releases the lock.
func (w *Wallet) Close() error {
	if w.lock == nil {
		return nil
	}
	err := w.lock.Close()
	w.lock = nil
	return err
}

// Remove deletes the entry at index i.
func (w *Wallet) Remove(i int) { w.Notes = append(w.Notes[:i], w.Notes[i+1:]...) }

// Save writes the wallet atomically with owner-only permissions.
func (w *Wallet) Save() error {
	if err := os.MkdirAll(filepath.Dir(w.path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return err
	}
	tmp := w.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, w.path)
}

// Unspent returns entries not yet withdrawn for a pool and chain.
func (w *Wallet) Unspent(pool, chainID string) []*Entry {
	var out []*Entry
	for i := range w.Notes {
		e := &w.Notes[i]
		if !e.Spent && !e.Pending && e.Pool == pool && e.ChainID == chainID {
			out = append(out, e)
		}
	}
	return out
}

// NextCounter is one past the highest derived-note counter this wallet
// used on a chain and pool.
func (w *Wallet) NextCounter(chainID, pool string) uint64 {
	var next uint64
	for _, e := range w.Notes {
		if e.Counter != nil && e.ChainID == chainID && e.Pool == pool && *e.Counter+1 > next {
			next = *e.Counter + 1
		}
	}
	return next
}

// HasNote reports whether the wallet already holds note (its string form).
func (w *Wallet) HasNote(n string) bool {
	for _, e := range w.Notes {
		if e.Note == n {
			return true
		}
	}
	return false
}
