package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/note"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
	"github.com/speakeasy-gno/speakeasy/internal/wallet"
)

// poolAccount returns the shielded account whose key derives this
// wallet's pool notes on the chain: the account of the default vault if
// there is one, else any vault account on the chain, else a new account
// saved under the default vault. Vault and pools then share one key, so
// one backup restores both.
func poolAccount(w *wallet.Wallet, chainID string, create bool) (*shielded.Account, error) {
	if k, ok := w.Accounts[chainID+"|"+defaultVault]; ok {
		return shielded.ParseKey(k)
	}
	var keys []string
	for k := range w.Accounts {
		if strings.HasPrefix(k, chainID+"|") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) > 0 {
		return shielded.ParseKey(w.Accounts[keys[0]])
	}
	if !create {
		return nil, fmt.Errorf("no shielded account for chain %s: import one with speakeasy vault import -backup KEY (your Secret Recovery Key)", chainID)
	}
	acct, err := shielded.NewAccount()
	if err != nil {
		return nil, err
	}
	if w.Accounts == nil {
		w.Accounts = map[string]string{}
	}
	w.Accounts[chainID+"|"+defaultVault] = acct.Key()
	if err := w.Save(); err != nil {
		return nil, err
	}
	fmt.Printf("created a shielded account; its Secret Recovery Key recovers your pool notes and private balance\n(anyone with it can spend them; keep it safe):\n%s\n", acct.Key())
	return acct, nil
}

// poolContents returns a membership test over the pool's inserted and
// queued commitments, and the tree.
func poolContents(c *chain.Client) (func(fr.Element) bool, map[fr.Element]bool, error) {
	t, err := c.SyncTree()
	if err != nil {
		return nil, nil, err
	}
	queue, err := c.Pending()
	if err != nil {
		return nil, nil, err
	}
	in := map[fr.Element]bool{}
	for i := uint64(0); i < t.NextIndex(); i++ {
		in[t.Leaf(i)] = true
	}
	queued := map[fr.Element]bool{}
	for _, q := range queue {
		queued[q] = true
	}
	return func(cm fr.Element) bool { return in[cm] || queued[cm] }, queued, nil
}

// recoverNotes adds derived notes found in the pool that the wallet does
// not hold yet. It returns how many it added.
func recoverNotes(cf *chainFlags, c *chain.Client, w *wallet.Wallet) (int, error) {
	acct, err := poolAccount(w, cf.chainID, false)
	if err != nil {
		return 0, err
	}
	has, queued, err := poolContents(c)
	if err != nil {
		return 0, err
	}
	found, _ := note.Scan(acct.SK, cf.chainID, c.Pool(), has)
	added := 0
	for _, f := range found {
		s := f.Note.String()
		if w.HasNote(s) {
			continue
		}
		ctr := f.Counter
		w.Notes = append(w.Notes, wallet.Entry{Note: s, Pool: c.Pool(), ChainID: cf.chainID, Created: time.Now().UTC(), Pending: queued[f.Note.Commitment()], Counter: &ctr})
		added++
	}
	return added, w.Save()
}
