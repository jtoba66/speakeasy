package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/gnolang/gno/gnovm/pkg/gnolang"
	"github.com/gnolang/gno/tm2/pkg/std"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/gnolang/gno/tm2/pkg/crypto"

	"github.com/speakeasy-gno/speakeasy/internal/asp"
	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/note"
	"github.com/speakeasy-gno/speakeasy/internal/relay"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
	"github.com/speakeasy-gno/speakeasy/internal/wallet"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

func cmdStatus(args []string) error {
	var cf chainFlags
	fs := newFlags("status")
	cf.register(fs)
	fs.Parse(args)
	c, err := cf.dial(false)
	if err != nil {
		return err
	}
	root, err := c.Root()
	if err != nil {
		return err
	}
	n, err := c.NextIndex()
	if err != nil {
		return err
	}
	gp, err := c.GasPrice()
	if err != nil {
		return err
	}
	bal, err := c.PoolBalance()
	if err != nil {
		return err
	}
	denom, err := c.Denomination()
	if err != nil {
		return err
	}
	asset, err := assetOf(c)
	if err != nil {
		return err
	}
	if asset.IsToken() {
		fmt.Printf("pool:      %s\nasset:     %s (%s, %d decimals)\nnote size: %s\nroot:      %s\ndeposits:  %d\nbalance:   %s\ngas price: %s\n", cf.pool, asset.Symbol, asset.Key, asset.Decimals, amt(asset, denom), chain.ElemHex(root), n, amt(asset, bal), gp)
		return nil
	}
	fmt.Printf("pool:      %s\nnote size: %d ugnot\nroot:      %s\ndeposits:  %d\nbalance:   %d ugnot\ngas price: %s\n", cf.pool, denom, chain.ElemHex(root), n, bal, gp)
	return nil
}

func cmdDeposit(args []string) error {
	var cf chainFlags
	fs := newFlags("deposit")
	cf.register(fs)
	count := fs.Int("n", 1, "number of notes to deposit into -pool")
	amount := fs.String("amount", "", "total GNOT to deposit, split across -pools (largest notes first)")
	pools := fs.String("pools", "", "comma-separated pool paths of different note sizes, for -amount")
	insertNow := fs.Bool("insert", false, "also run Insert yourself instead of waiting for a relayer")
	random := fs.Bool("random", false, "use independent random notes (each needs its own backup) instead of notes derived from your shielded account key")
	fs.Parse(args)
	randomNotes = *random

	if *amount != "" {
		return depositAmount(&cf, *amount, *pools, *insertNow)
	}
	c, err := cf.dial(true)
	if err != nil {
		return err
	}
	w, err := cf.openWallet(c)
	if err != nil {
		return err
	}
	defer w.Close()
	return depositNotes(&cf, c, w, *count, *insertNow)
}

// randomNotes makes deposits use independent random notes (-random).
var randomNotes bool

// depositNotes deposits count notes into c's pool. Notes are derived from
// the shielded account key (one backup recovers them all) unless -random.
func depositNotes(cf *chainFlags, c *chain.Client, w *wallet.Wallet, count int, insertNow bool) error {
	var acct *shielded.Account
	var has func(fr.Element) bool
	var next uint64
	if !randomNotes {
		var err error
		if acct, err = poolAccount(w, cf.chainID, true); err != nil {
			return err
		}
		if has, _, err = poolContents(c); err != nil {
			return err
		}
		next = w.NextCounter(cf.chainID, c.Pool())
	}
	for i := 0; i < count; i++ {
		var n note.Note
		var ctr *uint64
		if acct != nil {
			// Skip counters already used on chain (another device restored
			// from the same key), so a note is never deposited twice.
			k := note.NextFree(acct.SK, cf.chainID, c.Pool(), next, has)
			next = k + 1
			n, ctr = note.Derive(acct.SK, cf.chainID, c.Pool(), k), &k
		} else {
			var err error
			if n, err = note.New(); err != nil {
				return err
			}
		}
		// Save the note before any coins move, and never delete it after:
		// a broadcast can fail on our side (timeout) yet still land, and
		// for random notes this file is the only copy of the secret.
		w.Notes = append(w.Notes, wallet.Entry{Note: n.String(), Pool: c.Pool(), ChainID: cf.chainID, Created: time.Now().UTC(), Pending: true, Counter: ctr})
		e := &w.Notes[len(w.Notes)-1]
		if err := w.Save(); err != nil {
			return err
		}
		res, err := c.Deposit(n.Commitment())
		if err != nil {
			var notSent chain.ErrNotBroadcast
			if errors.As(err, &notSent) {
				// Nothing reached the network: the note can go.
				w.Remove(len(w.Notes) - 1)
				w.Save()
				return err
			}
			return fmt.Errorf("%w\nthe note is kept as pending in %s; run `speakeasy notes -sync` to see whether the deposit landed", err, cf.wallet)
		}
		e.DepositTx = res.Hash
		if err := w.Save(); err != nil {
			return err
		}
		fmt.Printf("deposited note %d (tx %s, gas %d); it enters the tree at the next Insert\n", len(w.Notes)-1, res.Hash, res.GasUsed)
	}
	if insertNow {
		ins, err := cf.loadKeys(c, zk.Insert)
		if err != nil {
			return err
		}
		n, res, err := relay.InsertOnce(c, ins)
		if err != nil {
			return err
		}
		if n > 0 {
			fmt.Printf("inserted %d queued deposit(s) (tx %s, gas %d)\n", n, res.Hash, res.GasUsed)
		}
		pc := *cf
		pc.pool = c.Pool()
		if err := syncNotes(&pc, w); err != nil {
			return err
		}
	}
	return nil
}

// splitAmount breaks ugnot into notes, largest denominations first.
func splitAmount(ugnot int64, denoms []int64) (map[int64]int, error) {
	ds := append([]int64(nil), denoms...)
	sort.Slice(ds, func(i, j int) bool { return ds[i] > ds[j] })
	out := map[int64]int{}
	left := ugnot
	for _, d := range ds {
		out[d] = int(left / d)
		left %= d
	}
	if left != 0 {
		return nil, fmt.Errorf("amount is not a multiple of the smallest note size (%d ugnot)", ds[len(ds)-1])
	}
	return out, nil
}

// depositAmount splits an amount across pools of different note sizes.
func depositAmount(cf *chainFlags, amount, poolList string, insertNow bool) error {
	paths := strings.Split(poolList, ",")
	if poolList == "" {
		paths = []string{cf.pool}
	}
	clients := map[int64]*chain.Client{}
	var denoms []int64
	var asset chain.AssetInfo
	for i, p := range paths {
		pc := *cf
		pc.pool = strings.TrimSpace(p)
		c, err := pc.dial(true)
		if err != nil {
			return err
		}
		d, err := c.Denomination()
		if err != nil {
			return fmt.Errorf("%s: %w", pc.pool, err)
		}
		a, err := assetOf(c)
		if err != nil {
			return fmt.Errorf("%s: %w", pc.pool, err)
		}
		if i == 0 {
			asset = a
		} else if a.Key != asset.Key {
			return fmt.Errorf("%s holds %s, not %s: split an amount across pools of one asset", pc.pool, a.Symbol, asset.Symbol)
		}
		if _, dup := clients[d]; dup {
			return fmt.Errorf("two pools with the same note size (%s)", amt(asset, d))
		}
		clients[d] = c
		denoms = append(denoms, d)
	}
	ugnot, err := parseAmt(asset, amount)
	if err != nil {
		return err
	}
	plan, err := splitAmount(ugnot, denoms)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "note: deposits made together can be linked by timing and total; for privacy, spread them out and withdraw at different times")
	w, err := wallet.Open(cf.wallet)
	if err != nil {
		return err
	}
	defer w.Close()
	for _, d := range denoms {
		if plan[d] == 0 {
			continue
		}
		c := clients[d]
		c.SetLeafCache(wallet.FileLeafCache{Path: wallet.LeafCachePath(cf.wallet, cf.chainID, c.Pool())})
		fmt.Printf("%s: %d note(s) of %s\n", c.Pool(), plan[d], amt(asset, d))
		if err := depositNotes(cf, c, w, plan[d], insertNow); err != nil {
			return err
		}
	}
	return nil
}

func cmdInsert(args []string) error {
	var cf chainFlags
	fs := newFlags("insert")
	cf.register(fs)
	fs.Parse(args)
	c, err := cf.dial(true)
	if err != nil {
		return err
	}
	w, err := cf.openWallet(c) // for the leaf cache
	if err != nil {
		return err
	}
	defer w.Close()
	ins, err := cf.loadKeys(c, zk.Insert)
	if err != nil {
		return err
	}
	total := 0
	for {
		n, res, err := relay.InsertOnce(c, ins)
		if err != nil {
			return err
		}
		if n == 0 {
			break
		}
		total += n
		fmt.Printf("inserted %d queued deposit(s) (tx %s, gas %d)\n", n, res.Hash, res.GasUsed)
	}
	if total == 0 {
		fmt.Println("queue is empty")
	}
	return nil
}

func cmdNotes(args []string) error {
	var cf chainFlags
	fs := newFlags("notes")
	cf.register(fs)
	sync := fs.Bool("sync", false, "check every note against the chain (resolves pending deposits)")
	prune := fs.Bool("prune", false, "with -sync: forget pending notes whose deposit never landed")
	recover := fs.Bool("recover", false, "find this pool's notes derived from your shielded account key (after speakeasy vault import -backup KEY)")
	fs.Parse(args)
	w, err := wallet.Open(cf.wallet)
	if err != nil {
		return err
	}
	defer w.Close()
	if *recover {
		c, err := cf.dial(false)
		if err != nil {
			return err
		}
		c.SetLeafCache(wallet.FileLeafCache{Path: wallet.LeafCachePath(cf.wallet, cf.chainID, cf.pool)})
		n, err := recoverNotes(&cf, c, w)
		if err != nil {
			return err
		}
		fmt.Printf("recovered %d note(s) from your account key\n", n)
		*sync = true
	}
	if *sync {
		if err := syncNotes(&cf, w); err != nil {
			return err
		}
		if *prune {
			kept := w.Notes[:0]
			dropped := 0
			for _, e := range w.Notes {
				if e.Pending && e.Pool == cf.pool && e.ChainID == cf.chainID {
					dropped++
					continue
				}
				kept = append(kept, e)
			}
			w.Notes = kept
			if err := w.Save(); err != nil {
				return err
			}
			fmt.Printf("pruned %d pending note(s)\n", dropped)
		}
	}
	unspent := 0
	for i, e := range w.Notes {
		state := "unspent"
		switch {
		case e.Spent:
			state = "spent"
		case e.Pending:
			state = "pending"
		default:
			unspent++
		}
		fmt.Printf("%3d  index=%-6d %-7s %s %s\n", i, e.Index, state, e.ChainID, e.Pool)
	}
	fmt.Printf("%d unspent note(s)\n", unspent)
	return nil
}

// syncNotes updates this pool's notes from the chain: pending deposits
// that landed become unspent (with their index), spent notes are marked.
func syncNotes(cf *chainFlags, w *wallet.Wallet) error {
	c, err := cf.dial(false)
	if err != nil {
		return err
	}
	c.SetLeafCache(wallet.FileLeafCache{Path: wallet.LeafCachePath(cf.wallet, cf.chainID, cf.pool)})
	t, err := c.SyncTree()
	if err != nil {
		return err
	}
	queue, err := c.Pending()
	if err != nil {
		return err
	}
	queued := map[fr.Element]bool{}
	for _, q := range queue {
		queued[q] = true
	}
	for i := range w.Notes {
		e := &w.Notes[i]
		if e.Pool != cf.pool || e.ChainID != cf.chainID || e.Spent {
			continue
		}
		n, err := note.Parse(e.Note)
		if err != nil {
			return err
		}
		if idx, ok := chain.FindLeaf(t, n.Commitment()); ok {
			e.Index, e.Pending = idx, false
		} else if queued[n.Commitment()] {
			e.Pending = true // deposited, awaiting insertion: keep
		}
		if spent, err := c.IsSpent(n.NullifierHash()); err != nil {
			return err
		} else if spent {
			e.Spent = true
		}
	}
	return w.Save()
}

func cmdWithdraw(args []string) error {
	var cf chainFlags
	fs := newFlags("withdraw")
	cf.register(fs)
	to := fs.String("to", "", "recipient address (use a fresh one), or one per note, comma-separated")
	relayURL := fs.String("relayer", "", "relayer URL, or several comma-separated (the cheapest is used, the others take over if it fails); empty submits from your own key")
	which := fs.Int("note", -1, "wallet note number to spend (default: oldest unspent)")
	list := fs.String("notes", "", "several wallet note numbers, comma-separated, withdrawn together in one transaction")
	count := fs.Int("n", 1, "withdraw this many of the oldest unspent notes together in one transaction")
	maxFee := fs.Int64("max-fee", 0, "refuse a relayer fee per note above this, in base units (0: 1% of the note plus a gas allowance of 0.1 GNOT, or another 1% for a token pool)")
	aspSet := fs.String("asp-set", "", "association set file or URL (pools with a provider; default: the URI it published)")
	fs.Parse(args)
	if *to == "" {
		return errors.New("-to is required")
	}

	w, err := wallet.Open(cf.wallet)
	if err != nil {
		return err
	}
	defer w.Close()
	entries, err := pickNotes(w, &cf, *which, *list, *count)
	if err != nil {
		return err
	}
	recips := strings.Split(*to, ",")
	for i := range recips {
		recips[i] = strings.TrimSpace(recips[i])
	}
	if len(recips) == 1 {
		for len(recips) < len(entries) {
			recips = append(recips, recips[0])
		}
	}
	if len(recips) != len(entries) {
		return fmt.Errorf("-to lists %d addresses for %d notes: give one, or one per note", len(recips), len(entries))
	}
	if len(entries) > 1 && recips[0] == recips[1] {
		fmt.Fprintln(os.Stderr, "warning: these notes all go to one address, which shows they belong together; use one fresh address per note for more privacy")
	}
	notes := make([]note.Note, len(entries))
	for i, e := range entries {
		if notes[i], err = note.Parse(e.Note); err != nil {
			return err
		}
	}

	if err := cf.network(true, *relayURL, *aspSet); err != nil {
		return err
	}
	// Relayers: every one listed is asked for a quote; the cheapest is used
	// and the others take over, re-proved, if it fails on its side.
	var cands []relay.Candidate
	var denom int64
	if *relayURL != "" {
		batch := len(entries) > 1
		feeOf := func(in relay.Info) int64 {
			if batch {
				return in.BatchFee
			}
			return in.Fee
		}
		ok := func(in relay.Info) error {
			if in.Pool != cf.pool || in.ChainID != cf.chainID {
				return fmt.Errorf("serves %s on %s", in.Pool, in.ChainID)
			}
			if in.Denomination <= 0 {
				return errors.New("reported no note size")
			}
			if batch && in.MaxBatch < len(entries) {
				return fmt.Errorf("takes batches of up to %d notes", in.MaxBatch)
			}
			if _, err := crypto.AddressFromBech32(in.Address); err != nil {
				return fmt.Errorf("reported an invalid address %q", in.Address)
			}
			return nil
		}
		info := func(u string) (relay.Info, error) { return (&relay.HTTPClient{URL: u}).Info() }
		limit := *maxFee
		if limit == 0 {
			limit = 1 << 62 // set from the note size below
		}
		var bad []error
		cands, bad = relay.Choose(relay.SplitURLs(*relayURL), info, feeOf, ok, limit)
		for _, e := range bad {
			fmt.Fprintln(os.Stderr, "skipping relayer", e)
		}
		if len(cands) == 0 {
			return errors.New("no relayer is usable (see above); try others or raise -max-fee")
		}
		denom = cands[0].Info.Denomination
		ra := relayAsset(cands[0].Info)
		if *maxFee == 0 {
			// 1% of the note for the relayer's share, plus a gas allowance.
			gasAllow := int64(100_000)
			if ra.IsToken() {
				gasAllow = relay.PctOf(denom, 100) // no GNOT price for a token
			}
			*maxFee = relay.PctOf(denom, 100) + gasAllow
		}
		if cands[0].Fee > *maxFee {
			return fmt.Errorf("the cheapest relayer asks %s per note, above -max-fee %d; use another relayer or raise -max-fee", amt(ra, cands[0].Fee), *maxFee)
		}
		pf := relay.ProtocolFee(denom, cands[0].Info.ProtocolFeeBps) // the realm's fee, as the relayer reports it
		pnote := ""
		if pf > 0 {
			pnote = fmt.Sprintf(" and a %s protocol fee", amt(ra, pf))
		}
		fmt.Printf("relayer %s (%s), fee %s per note%s; recipients receive %s each", cands[0].URL, cands[0].Info.Address, amt(ra, cands[0].Fee), pnote, amt(ra, denom-cands[0].Fee-pf))
		if len(cands) > 1 {
			fmt.Printf("; %d more on standby", len(cands)-1)
		}
		fmt.Println()
	}

	c, err := cf.dial(len(cands) == 0)
	if err != nil {
		return err
	}
	c.SetLeafCache(wallet.FileLeafCache{Path: wallet.LeafCachePath(cf.wallet, cf.chainID, cf.pool)})
	for i, n := range notes {
		if spent, err := c.IsSpent(n.NullifierHash()); err != nil {
			return err
		} else if spent {
			entries[i].Spent = true
			w.Save()
			return errors.New("a note was already spent; wallet updated")
		}
	}
	t, err := c.SyncTree()
	if err != nil {
		return err
	}
	wd, err := cf.loadKeys(c, zk.Withdraw)
	if err != nil {
		return err
	}
	// Locate each leaf from the chain rather than trusting the stored index.
	for i, n := range notes {
		idx, ok := chain.FindLeaf(t, n.Commitment())
		if !ok {
			return errors.New("a note's deposit is not in the pool (if it is pending, run speakeasy notes -sync)")
		}
		entries[i].Index, entries[i].Pending = idx, false
	}
	assocs := make([]*zk.Assoc, len(notes))
	for i, n := range notes {
		if assocs[i], err = loadAssoc(c, t, n, *aspSet); err != nil {
			return err
		}
	}
	prove := func(relayer string, fee int64, self bool) ([]relay.Request, []chain.WithdrawArgs, error) {
		reqs := make([]relay.Request, len(notes))
		wargs := make([]chain.WithdrawArgs, len(notes))
		for i, n := range notes {
			r := relayer
			if self {
				r = recips[i]
			}
			if len(notes) > 1 {
				fmt.Printf("proving note %d of %d\n", i+1, len(notes))
			}
			pub, proof, err := zk.ProveWithdraw(wd, t, n, entries[i].Index, recips[i], r, fee, assocs[i])
			if err != nil {
				return nil, nil, fmt.Errorf("proving failed (is this note really at index %d?): %w", entries[i].Index, err)
			}
			reqs[i] = relay.Request{
				Proof: b64(proof), Root: chain.ElemHex(pub.Root), NullifierHash: chain.ElemHex(pub.NullifierHash),
				Recipient: recips[i], Fee: fee, AssocRoot: chain.ElemHex(pub.AssocRoot),
			}
			wargs[i] = chain.WithdrawArgs{Proof: proof, Root: pub.Root, NullifierHash: pub.NullifierHash, Recipient: recips[i], Relayer: r, Fee: fee, AssocRoot: pub.AssocRoot}
		}
		return reqs, wargs, nil
	}

	var txHash string
	var gas, fee int64
	if len(cands) == 0 {
		fmt.Fprintln(os.Stderr, "warning: self-submitting links this withdrawal to your signing key; use -relayer for privacy")
		_, wargs, err := prove("", 0, true)
		if err != nil {
			return err
		}
		res, err := c.WithdrawBatchGuarded(wargs, nil)
		if err != nil {
			return err
		}
		txHash, gas = res.Hash, res.GasUsed
	} else {
		agreed := cands[0].Fee
		for i, cd := range cands {
			if !relay.WithinFailover(agreed, cd.Fee) {
				return fmt.Errorf("relayers failed and the next (%s) asks %d ugnot, more than 10%% above the %d agreed; rerun to accept it", cd.URL, cd.Fee, agreed)
			}
			reqs, _, err := prove(cd.Info.Address, cd.Fee, false)
			if err != nil {
				return err
			}
			rc := &relay.HTTPClient{URL: cd.URL}
			var res relay.Response
			if len(reqs) == 1 {
				res, err = rc.Withdraw(reqs[0])
			} else {
				res, err = rc.WithdrawBatch(reqs)
			}
			if err == nil {
				txHash, gas, fee = res.TxHash, res.GasUsed, cd.Fee
				break
			}
			if !relay.Retryable(err) || i == len(cands)-1 {
				return err
			}
			fmt.Fprintf(os.Stderr, "relayer %s failed (%v); trying %s\n", cd.URL, err, cands[i+1].URL)
		}
	}
	for _, e := range entries {
		e.Spent, e.SpendTx = true, txHash
	}
	if err := w.Save(); err != nil {
		return err
	}
	if denom == 0 {
		if denom, err = c.Denomination(); err != nil {
			return err
		}
	}
	wa, err := assetOf(c)
	if err != nil {
		wa = gnotAsset
	}
	// The realm's protocol fee (if any) also comes out of each note.
	pbps, _, err := c.ProtocolFee()
	if err != nil {
		pbps = 0
	}
	pfee := relay.ProtocolFee(denom, pbps)
	pnote := ""
	if pfee > 0 {
		pnote = fmt.Sprintf(", protocol fee %d", pfee)
	}
	if len(entries) == 1 {
		fmt.Printf("withdrew %s to %s (fee %d%s, tx %s, gas %d)\n", amt(wa, denom-fee-pfee), recips[0], fee, pnote, txHash, gas)
	} else {
		fmt.Printf("withdrew %d notes, %s each after a %d fee%s, in one transaction (tx %s, gas %d)\n", len(entries), amt(wa, denom-fee-pfee), fee, pnote, txHash, gas)
	}
	return nil
}

// pickNotes returns the notes to withdraw: -note, -notes, or the -n oldest
// unspent notes of this pool and chain.
func pickNotes(w *wallet.Wallet, cf *chainFlags, which int, list string, count int) ([]*wallet.Entry, error) {
	var idx []int
	switch {
	case list != "":
		for _, f := range strings.Split(list, ",") {
			i, err := strconv.Atoi(strings.TrimSpace(f))
			if err != nil {
				return nil, fmt.Errorf("-notes: %q is not a note number", f)
			}
			idx = append(idx, i)
		}
	case which >= 0:
		idx = []int{which}
	default:
		u := w.Unspent(cf.pool, cf.chainID)
		if count < 1 {
			return nil, errors.New("-n must be at least 1")
		}
		if len(u) < count {
			return nil, fmt.Errorf("%d unspent notes for this pool and chain, %d requested", len(u), count)
		}
		return u[:count], nil
	}
	if len(idx) > relay.MaxBatch {
		return nil, fmt.Errorf("at most %d notes at a time", relay.MaxBatch)
	}
	seen := map[int]bool{}
	var out []*wallet.Entry
	for _, i := range idx {
		if i < 0 || i >= len(w.Notes) || w.Notes[i].Spent || seen[i] {
			return nil, fmt.Errorf("note %d is not an unspent note (or is listed twice)", i)
		}
		seen[i] = true
		e := &w.Notes[i]
		if e.Pool != cf.pool || e.ChainID != cf.chainID {
			return nil, fmt.Errorf("note %d belongs to %s on %s; pass -pool and -chainid to match", i, e.Pool, e.ChainID)
		}
		out = append(out, e)
	}
	return out, nil
}

// loadAssoc returns the association set to prove against, or nil for a
// pool without a provider. The set must be the provider's latest and must
// contain the note's deposit.
func loadAssoc(c *chain.Client, pool *merkle.Tree, n note.Note, src string) (*zk.Assoc, error) {
	provider, err := c.AssociationProvider()
	if err != nil {
		return nil, err
	}
	if provider == "" {
		return nil, nil
	}
	active, err := c.AssociationActive()
	if err != nil {
		return nil, err
	}
	if !active {
		fmt.Println("the association-set provider has gone silent; withdrawing against the pool tree (fallback)")
		return nil, nil
	}
	if src == "" {
		if src, err = c.AssociationURI(); err != nil {
			return nil, err
		}
		// A URI from the chain is the provider's choice: only fetch it over
		// HTTP(S), never as a local path. Local files go through -asp-set.
		if !strings.HasPrefix(src, "https://") && !strings.HasPrefix(src, "http://") {
			return nil, fmt.Errorf("the provider published %q, not an http(s) URL; download the set and pass -asp-set", src)
		}
		fmt.Fprintln(os.Stderr, "note: fetching the set right before withdrawing shows the provider your IP and timing; download it earlier and pass -asp-set for more privacy")
	}
	set, err := asp.Load(src)
	if err != nil {
		return nil, err
	}
	latest, err := c.AssociationRoot()
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(set.Root, latest) {
		return nil, fmt.Errorf("association set %s is not the provider's latest (%s)", set.Root, latest)
	}
	t, err := set.Tree()
	if err != nil {
		return nil, err
	}
	idx, ok := chain.FindLeaf(t, n.Commitment())
	if !ok {
		return nil, errors.New("this note's deposit is not in the provider's association set, so it cannot be withdrawn until the provider includes it")
	}
	// Count only leaves that are real deposits: a provider could pad a tiny
	// set to look large, shrinking the crowd a withdrawal hides in.
	inPool := map[fr.Element]bool{}
	for i := uint64(0); i < pool.NextIndex(); i++ {
		inPool[pool.Leaf(i)] = true
	}
	real := 0
	for i := uint64(0); i < t.NextIndex(); i++ {
		if inPool[t.Leaf(i)] {
			real++
		}
	}
	fmt.Printf("association set: provider %s, %d approved deposits in the pool\n", provider, real)
	if real < 20 {
		fmt.Fprintf(os.Stderr, "privacy warning: the association set covers only %d deposits; your withdrawal hides among those alone\n", real)
	}
	return &zk.Assoc{Tree: t, Index: idx}, nil
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func cmdRelay(args []string) error {
	var cf chainFlags
	fs := newFlags("relay")
	cf.register(fs)
	listen := fs.String("listen", ":8545", "HTTP listen address")
	fee := fs.Int64("fee", 0, "fixed fee per withdrawal in ugnot, or in the token's base unit for a token pool (0: price from the chain's gas price)")
	vaultFee := fs.Int64("vault-fee", -1, "fixed fee per vault transaction, in the vault asset's base unit (default: -fee)")
	adapters := fs.String("swap-adapter", "", "adapter realms to submit private swaps to, comma-separated (e.g. gno.land/r/speakeasytest/swap)")
	feePct := fs.String("fee-percent", "0.25", "your share on top of gas, in percent of each withdrawal (private transfers pay gas only: their amount is hidden)")
	tokenRate := fs.Float64("token-rate", 0, "for token pools and vaults: ugnot one base unit of the token is worth to you, to price fees from gas (else set -fee)")
	perIP := fs.Int("rate", 30, "max requests per client IP per minute")
	noInsert := fs.Bool("no-insert", false, "do not run the inserter loop")
	trustProxy := fs.Bool("trust-proxy", false, "take client IPs from X-Forwarded-For (only behind a proxy that sets it)")
	vaultPath := fs.String("vault", "", "also relay for this vault realm (e.g. gno.land/r/speakeasy/vault)")
	noPool := fs.Bool("no-pool", false, "relay for the -vault only, where no pool is deployed")
	every := fs.Duration("insert-every", 5*time.Second, "how often the inserter checks the deposit queue")
	onionDir := fs.String("onion", "", "also serve as a Tor onion service, keeping its keys in this directory (needs the tor binary)")
	onionRate := fs.Int("onion-rate", 300, "max requests per minute through the onion service (shared: Tor hides client IPs)")
	mixEvery := fs.Duration("mix-every", 0, "timing mixing: submit requests in rounds this far apart, shuffled (e.g. 60s; max 90s; 0 submits at once)")
	minBalance := fs.Int64("min-balance", 2_000_000, "ugnot below which the relayer reports not ready and raises a low-balance alert")
	opsListen := fs.String("ops-listen", "", "serve /metrics and /status for the operator on this address (e.g. 127.0.0.1:9545; keep it private)")
	alertURL := fs.String("alert-webhook", "", "POST low-balance alerts as {\"text\": ...} to this URL (Slack, Mattermost, ...)")
	checkEvery := fs.Duration("check-every", time.Minute, "how often to run the health checks (node, verifying keys, balance)")
	fs.Parse(args)
	if *mixEvery > relay.MaxMixInterval {
		return fmt.Errorf("-mix-every must be at most %s", relay.MaxMixInterval)
	}
	relay.SetMixInterval(*mixEvery)
	cf.server = true
	cf.gasWanted = 0 // always simulate: never broadcast a withdrawal that would fail
	if *noPool && *vaultPath == "" {
		return errors.New("-no-pool needs -vault")
	}
	vk, err := zk.LoadVK(cf.keys, zk.Withdraw)
	if err != nil {
		return fmt.Errorf("relayer needs the withdraw verifying key: %w", err)
	}
	c, err := cf.dial(true)
	if err != nil {
		return err
	}
	// Without a pool, c only signs, reads the relayer's balance and
	// rate-limits for the vault; nothing reads the pool realm.
	var denom, pbps int64
	var asset chain.AssetInfo
	if !*noPool {
		if err := c.CheckVK(zk.Withdraw, zk.VKDigest(vk)); err != nil {
			return err
		}
		if denom, err = c.Denomination(); err != nil {
			return err
		}
		c.SetLeafCache(wallet.FileLeafCache{Path: wallet.LeafCachePath(cf.wallet, cf.chainID, cf.pool)})
		if asset, err = c.Asset(); err != nil {
			return err
		}
		if pbps, _, err = c.ProtocolFee(); err != nil {
			return err
		}
	}
	addr, err := c.Address()
	if err != nil {
		return err
	}
	feeBps, err := parseUnits(*feePct, 2)
	if err != nil || feeBps > 500 {
		return fmt.Errorf("-fee-percent must be a percentage from 0 to 5 with at most 2 decimals (clients refuse more than 1%% plus gas)")
	}
	if !*noPool && asset.IsToken() && *fee == 0 && *tokenRate <= 0 {
		return fmt.Errorf("pool %s holds %s (%s): set -fee in its base unit, or -token-rate to price fees from gas", cf.pool, asset.Symbol, asset.Key)
	}
	// The onion address is known before serving, so /v1/info can advertise it.
	var onionURL string
	var serveOnion func(http.Handler)
	if *onionDir != "" {
		if onionURL, serveOnion, err = startOnion(*onionDir); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "relayer onion address: %s\n", onionURL)
	}
	srv := &relay.Server{
		Client:         c,
		MinFee:         *fee,
		VK:             vk,
		PerIPPerMinute: *perIP,
		OnionPerMinute: *onionRate,
		TrustProxy:     *trustProxy,
		Info:           relay.Info{Address: addr.String(), Fee: *fee, Pool: cf.pool, ChainID: cf.chainID, Denomination: denom, Onion: onionURL},
		Pricing:        relay.TokenPricing{Token: !*noPool && asset.IsToken(), Rate: *tokenRate},
		FeeBps:         feeBps,
	}
	srv.Info.ProtocolFeeBps = pbps
	if !*noPool && asset.IsToken() {
		srv.Info.Asset, srv.Info.Symbol, srv.Info.Decimals = asset.Key, asset.Symbol, asset.Decimals
		fmt.Fprintf(os.Stderr, "pool %s holds %s: fees are in its base unit\n", cf.pool, asset.Symbol)
	}
	mux := http.NewServeMux()
	health := &relay.Health{Client: c, Address: addr.String(), MinBalance: *minBalance}
	if !*noPool {
		mux.Handle("/v1/info", srv.Handler())
		mux.Handle("/v1/withdraw", srv.Handler())
		mux.Handle("/v1/withdraw/batch", srv.Handler())
		health.VKs = []relay.VKCheck{{Client: c, Circuit: zk.Withdraw, Digest: zk.VKDigest(vk)}}
	}
	if *alertURL != "" {
		health.Alert = relay.WebhookAlert(*alertURL)
	}
	health.Register(mux)
	var vc *chain.Client
	if *vaultPath != "" {
		vcf := cf
		vcf.pool = *vaultPath
		if vc, err = vcf.dial(true); err != nil {
			return err
		}
		vc.SetLeafCache(wallet.FileLeafCache{Path: wallet.LeafCachePath(cf.wallet, cf.chainID, *vaultPath)})
		tvk, err := zk.LoadVK(cf.keys, zk.Transact)
		if err != nil {
			return fmt.Errorf("vault relaying needs the transact verifying key: %w", err)
		}
		if err := vc.CheckVK(zk.Transact, zk.VKDigest(tvk)); err != nil {
			return err
		}
		vasset, err := vc.Asset()
		if err != nil {
			return err
		}
		vfee := *fee
		if *vaultFee >= 0 {
			vfee = *vaultFee
		}
		if vasset.IsToken() && vfee == 0 && *tokenRate <= 0 {
			return fmt.Errorf("vault %s holds %s (%s): set -vault-fee in its base unit, or -token-rate", *vaultPath, vasset.Symbol, vasset.Key)
		}
		vpbps, _, err := vc.ProtocolFee()
		if err != nil {
			return err
		}
		vs := &relay.VaultServer{Client: vc, MinFee: vfee, VK: tvk, Limit: srv, FeeBps: feeBps,
			Pricing: relay.TokenPricing{Token: vasset.IsToken(), Rate: *tokenRate},
			Info:    relay.Info{Address: addr.String(), Pool: *vaultPath, ChainID: cf.chainID, Onion: onionURL, ProtocolFeeBps: vpbps}}
		if vasset.IsToken() {
			vs.Info.Asset, vs.Info.Symbol, vs.Info.Decimals = vasset.Key, vasset.Symbol, vasset.Decimals
		}
		if *adapters != "" {
			// A fixed token fee cannot be checked against gas, and a swap
			// costs several times a transaction: insist on a rate.
			if vasset.IsToken() && *tokenRate <= 0 {
				return fmt.Errorf("vault %s holds %s: private swaps need -token-rate, so their fees follow gas", *vaultPath, vasset.Symbol)
			}
			vs.Adapters = map[string]string{}
			for _, p := range strings.Split(*adapters, ",") {
				if p = strings.TrimSpace(p); p != "" {
					vs.Adapters[p] = gnolang.DerivePkgCryptoAddr(p).String()
				}
			}
			fmt.Fprintf(os.Stderr, "submitting private swaps to %s\n", *adapters)
		}
		vs.Register(mux)
		health.VKs = append(health.VKs, relay.VKCheck{Client: vc, Circuit: zk.Transact, Digest: zk.VKDigest(tvk)})
		fmt.Fprintf(os.Stderr, "relaying for vault %s\n", *vaultPath)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if !*noInsert {
		// The insert key must match the realm it inserts into.
		check := c
		if *noPool {
			check = vc
		}
		ins, err := cf.loadKeys(check, zk.Insert)
		if err != nil {
			return fmt.Errorf("inserter needs the insert proving key (or pass -no-insert): %w", err)
		}
		if !*noPool {
			go relay.RunInserter(ctx, c, ins, *every)
		}
		if vc != nil {
			go relay.RunInserter(ctx, vc, ins, *every)
		}
	}
	go health.Watch(ctx, *checkEvery)
	if serveOnion != nil {
		serveOnion(relay.Instrument(relay.Onion(relay.CORS(mux))))
	}
	pub := relay.NewHTTPServer(relay.Instrument(relay.CORS(mux)))
	pub.Addr = *listen
	servers := []*http.Server{pub}
	if *opsListen != "" {
		ops := relay.NewHTTPServer(relay.OpsHandler(health))
		ops.Addr = *opsListen
		servers = append(servers, ops)
		fmt.Fprintf(os.Stderr, "operator endpoints (/metrics, /status) on %s\n", *opsListen)
	}
	fmt.Fprintf(os.Stderr, "relayer %s listening on %s\n", addr, *listen)
	// On SIGTERM: stop taking requests, let in-flight ones (and a waiting
	// mixing round) finish, then stop the inserter.
	return relay.Serve(servers, relay.MaxMixInterval+time.Minute, cancel)
}

func cmdAddress(args []string) error {
	var cf chainFlags
	fs := newFlags("address")
	cf.register(fs)
	realmPath := fs.String("realm", "", "print this realm's address instead of the signing key's")
	fs.Parse(args)
	if *realmPath != "" {
		fmt.Println(gnolang.DerivePkgCryptoAddr(*realmPath).String())
		return nil
	}
	signer, err := cf.signer() // no network needed
	if err != nil {
		return err
	}
	info, err := signer.Info()
	if err != nil {
		return err
	}
	fmt.Println(info.GetAddress().String())
	return nil
}

// cmdCall calls any crossing realm function with the signing key, e.g. to
// approve a token or use a test faucet. Arguments follow the flags.
func cmdCall(args []string) error {
	var cf chainFlags
	fs := newFlags("call")
	cf.register(fs)
	path := fs.String("path", "", "realm path, e.g. gno.land/r/demo/defi/foo20")
	fn := fs.String("func", "", "function name")
	send := fs.String("send", "", "coins to attach, e.g. 1000000ugnot")
	fs.Parse(args)
	if *path == "" || *fn == "" {
		return errors.New("-path and -func are required")
	}
	if err := cf.network(true); err != nil {
		return err
	}
	var coins std.Coins
	if *send != "" {
		var err error
		if coins, err = std.ParseCoins(*send); err != nil {
			return err
		}
	}
	c, err := cf.dial(true)
	if err != nil {
		return err
	}
	res, err := c.CallPath(*path, *fn, coins, fs.Args()...)
	if err != nil {
		return err
	}
	fmt.Printf("called %s.%s (tx %s, gas %d)\n", *path, *fn, res.Hash, res.GasUsed)
	return nil
}
