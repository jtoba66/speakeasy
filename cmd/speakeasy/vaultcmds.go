package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"io"
	"os"
	"strings"
	"time"

	"github.com/speakeasy-gno/speakeasy/internal/asp"
	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/relay"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
	"github.com/speakeasy-gno/speakeasy/internal/vault"
	"github.com/speakeasy-gno/speakeasy/internal/wallet"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

const defaultVault = "gno.land/r/speakeasy/vault"

const vaultUsage = `usage: speakeasy vault <command> [flags]

  init       create a shielded account (prints its Secret Recovery Key)
  address    print your speakeasy1 address
  balance    scan the vault for your notes
  deposit    move GNOT in (-amount 2.5)
  send       pay a speakeasy1 address privately (-to ADDR -amount 1)
  swap       swap privately between vaults through an adapter (-to-vault PATH -amount 2 -relayer URL)
  withdraw   move value out to a public address (-to g1... -amount 1); in a token vault, -gas 0.5 also sends GNOT for gas to it
  merge      combine your two smallest notes
  ragequit   take your own deposit back out publicly, to the address you
             deposited from, even if the association-set provider excluded it
             (vaults with a provider only; gives up privacy, never the funds)
  insert     move queued notes into the tree (relayers do this)
  viewkey    print a viewing key (sees everything, cannot spend)
  audit      an account's transactions and balance from its viewing key (-view KEY [-json] [-csv FILE])
  status     vault root, note count and balance
  import     restore an account from its Secret Recovery Key (-backup ...)

send, withdraw and merge go through -relayer when set (recommended).`

type vaultEnv struct {
	cf   chainFlags
	c    *chain.Client
	w    *wallet.Wallet
	acct *shielded.Account
	// shared: no account of its own for this vault, so the main vault's
	// account (same key) is used.
	shared bool
}

// scan scans this vault for the account, bound to this deployment (proofs
// commit to the vault's address and the chain id).
func (e *vaultEnv) scan() (*vault.State, error) {
	st, err := vault.Scan(e.c, e.acct)
	if err != nil {
		return nil, err
	}
	return st.Bind(chain.RealmAddress(e.cf.pool), e.cf.chainID), nil
}

func (e *vaultEnv) close() {
	if e.w != nil {
		e.w.Close()
	}
}

func accountKey(cf *chainFlags) string { return cf.chainID + "|" + cf.pool }

// openVault dials the vault and loads the account (unless needAcct is false).
func openVault(args []string, extra func(*flagSetT)) (*vaultEnv, error) {
	e := &vaultEnv{}
	fs := newFlags("vault")
	e.cf.register(fs)
	if extra != nil {
		extra(fs)
	}
	fs.Parse(args)
	if e.cf.pool == chain.DefaultPool {
		e.cf.pool = defaultVault
	}
	var err error
	if e.w, err = wallet.Open(e.cf.wallet); err != nil {
		return nil, err
	}
	k, ok := e.w.Accounts[accountKey(&e.cf)]
	if !ok {
		// One account works in every vault: fall back to this chain's main
		// vault account, so token vaults need no separate key.
		if k, ok = e.w.Accounts[e.cf.chainID+"|"+defaultVault]; ok {
			e.shared = true
		}
	}
	if ok {
		if e.acct, err = shielded.ParseKey(k); err != nil {
			e.close()
			return nil, err
		}
	}
	return e, nil
}

func (e *vaultEnv) dial(signer bool) error {
	c, err := e.cf.dial(signer)
	if err != nil {
		return err
	}
	c.SetLeafCache(wallet.FileLeafCache{Path: wallet.LeafCachePath(e.cf.wallet, e.cf.chainID, e.cf.pool)})
	e.c = c
	return nil
}

func (e *vaultEnv) needAccount() error {
	if e.acct == nil {
		return fmt.Errorf("no shielded account for %s on %s; run speakeasy vault init", e.cf.pool, e.cf.chainID)
	}
	return nil
}

func cmdVault(args []string) error {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, vaultUsage)
		os.Exit(2)
	}
	sub, rest := args[0], args[1:]
	if sub == "withdraw" {
		// -gas: first withdraw that much GNOT from the GNOT vault to the
		// same address, so a fresh address receiving tokens can pay gas.
		gas, gasVault := splitFlag(rest, "gas"), splitFlag(rest, "gas-vault")
		others := dropFlag(dropFlag(rest, "gas"), "gas-vault")
		if gas != "" {
			if gasVault == "" {
				gasVault = defaultVault
			}
			if splitFlag(others, "pool") == gasVault || splitFlag(others, "pool") == "" {
				return errors.New("-gas is for token vaults: name the token vault with -pool")
			}
			ga := setFlag(setFlag(dropFlag(others, "max-fee"), "pool", gasVault), "amount", gas)
			fmt.Printf("first: %s GNOT for gas from %s to the same address\n", gas, gasVault)
			if err := cmdVault(append([]string{"withdraw"}, ga...)); err != nil {
				return fmt.Errorf("gas withdrawal (nothing left the token vault): %w", err)
			}
			fmt.Println("then: the token withdrawal")
		}
		rest = others
	}
	switch sub {
	case "init", "import":
		var key *string
		e, err := openVault(rest, func(fs *flagSetT) {
			key = fs.String("backup", "", "Secret Recovery Key to import; - reads it from stdin (keeps it out of the process list and shell history)")
		})
		if err != nil {
			return err
		}
		defer e.close()
		if e.acct != nil && !e.shared {
			return errors.New("an account already exists for this vault; refusing to overwrite it")
		}
		var acct *shielded.Account
		if e.shared && sub == "init" {
			acct = e.acct // same account as your main vault, same Secret Recovery Key
			fmt.Fprintln(os.Stderr, "using your existing shielded account (same Secret Recovery Key)")
		} else if sub == "import" {
			if *key == "-" {
				if *key, err = readLine(os.Stdin); err != nil {
					return fmt.Errorf("reading the Secret Recovery Key from stdin: %w", err)
				}
			}
			if acct, err = shielded.ParseKey(*key); err != nil {
				return err
			}
		} else if acct, err = shielded.NewAccount(); err != nil {
			return err
		}
		if e.w.Accounts == nil {
			e.w.Accounts = map[string]string{}
		}
		e.w.Accounts[accountKey(&e.cf)] = acct.Key()
		if err := e.w.Save(); err != nil {
			return err
		}
		fmt.Printf("address: %s\n", acct.Address())
		if sub == "init" && !e.shared {
			fmt.Printf("Secret Recovery Key (recovers your private balance and pool notes; anyone with it can spend them):\n%s\n", acct.Key())
		}
		return nil
	case "viewkey":
		e, err := openVault(rest, nil)
		if err != nil {
			return err
		}
		defer e.close()
		if err := e.needAccount(); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "this key shows your whole vault history (balance, incoming notes, spends) but cannot spend; share it only with someone you want to see everything")
		fmt.Println(e.acct.ViewingKey().String())
		return nil
	case "swap":
		return vaultSwap(rest)
	case "audit":
		var viewKey, csvOut *string
		var asJSON *bool
		e, err := openVault(rest, func(fs *flagSetT) {
			viewKey = fs.String("view", "", "viewing key to audit (speakeasy-view-v1-…); empty audits this wallet's account")
			asJSON = fs.Bool("json", false, "print the full report as JSON")
			csvOut = fs.String("csv", "", "also write the transactions as CSV to this file")
		})
		if err != nil {
			return err
		}
		defer e.close()
		var viewer shielded.Viewer
		var addr string
		if *viewKey != "" {
			vk, err := shielded.ParseViewingKey(*viewKey)
			if err != nil {
				return err
			}
			viewer, addr = vk, vk.Address().String()
		} else {
			if err := e.needAccount(); err != nil {
				return err
			}
			viewer, addr = e.acct, e.acct.Address().String()
		}
		if err := e.dial(false); err != nil {
			return err
		}
		deps, err := e.c.VaultDeposits()
		if err != nil {
			return err
		}
		recs := make([]vault.DepositRecord, len(deps))
		for i, d := range deps {
			l := d.Label.Bytes()
			recs[i] = vault.DepositRecord{Label: fmt.Sprintf("%x", l), Depositor: d.From, Amount: uint64(d.Amount)}
		}
		asset, err := assetOf(e.c)
		if err != nil {
			return err
		}
		rep, err := vault.BuildAudit(e.c, viewer, addr, recs)
		if err != nil {
			return err
		}
		rep.Unit, rep.Decimals = asset.Symbol, asset.Decimals
		if *csvOut != "" {
			f, err := os.Create(*csvOut)
			if err != nil {
				return err
			}
			if err := rep.WriteCSV(f); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		}
		if *asJSON {
			b, _ := json.MarshalIndent(rep, "", "  ")
			fmt.Println(string(b))
			return nil
		}
		fmt.Printf("address:  %s\n", rep.Address)
		for _, t := range rep.Txs {
			status := ""
			if t.Pending {
				status = "  (awaiting insertion)"
			}
			if t.Origin != "" {
				status += "  deposit by " + t.Origin
			}
			fmt.Printf("  #%-5d %-20s %+14d  in %d  out %d%s\n", t.Seq, vault.KindLabel(t.Kind), t.Net, t.In, t.Out, status)
		}
		if asset.IsToken() {
			fmt.Printf("amounts in base units of %s (%d decimals)\n", asset.Symbol, asset.Decimals)
		}
		fmt.Printf("received: %d %s, spent %d %s\n", rep.TotalIn, unitWord(asset), rep.TotalOut, unitWord(asset))
		fmt.Printf("balance:  %d %s spendable, %d %s incoming\n", rep.Balance, unitWord(asset), rep.Incoming, unitWord(asset))
		return nil
	case "insert":
		e, err := openVault(rest, nil)
		if err != nil {
			return err
		}
		defer e.close()
		if err := e.dial(true); err != nil {
			return err
		}
		return insertAll(&e.cf, e.c)
	case "status":
		e, err := openVault(rest, nil)
		if err != nil {
			return err
		}
		defer e.close()
		if err := e.dial(false); err != nil {
			return err
		}
		root, err := e.c.Root()
		if err != nil {
			return err
		}
		n, err := e.c.NextIndex()
		if err != nil {
			return err
		}
		pend, err := e.c.Pending()
		if err != nil {
			return err
		}
		acc, err := e.c.VaultAccounted()
		if err != nil {
			return err
		}
		bal, err := e.c.PoolBalance()
		if err != nil {
			return err
		}
		asset, err := assetOf(e.c)
		if err != nil {
			return err
		}
		fmt.Printf("vault:     %s\nasset:     %s\nroot:      %s\nnotes:     %d (+%d queued)\naccounted: %s\nbalance:   %s\n", e.cf.pool, asset.Key, chain.ElemHex(root), n, len(pend), amt(asset, acc), amt(asset, bal))
		return nil
	case "address":
		e, err := openVault(rest, nil)
		if err != nil {
			return err
		}
		defer e.close()
		if err := e.needAccount(); err != nil {
			return err
		}
		fmt.Println(e.acct.Address())
		return nil
	case "balance":
		e, err := openVault(rest, nil)
		if err != nil {
			return err
		}
		defer e.close()
		if err := e.needAccount(); err != nil {
			return err
		}
		if err := e.dial(false); err != nil {
			return err
		}
		asset, err := assetOf(e.c)
		if err != nil {
			return err
		}
		st, err := e.scan()
		if err != nil {
			return err
		}
		for _, n := range st.Notes {
			state := "spendable"
			switch {
			case n.Spent:
				state = "spent"
			case !n.InTree:
				state = "awaiting insertion"
			}
			fmt.Printf("  %16s  %s\n", amt(asset, int64(n.Note.Amount)), state)
		}
		fmt.Printf("balance: %s spendable, %s incoming\n", amt(asset, int64(st.Balance())), amt(asset, int64(st.Incoming())))
		return nil
	case "deposit":
		var amount *string
		var insert *bool
		e, err := openVault(rest, func(fs *flagSetT) {
			amount = fs.String("amount", "", "amount to deposit, in GNOT (or the vault's token)")
			insert = fs.Bool("insert", false, "also insert the new note yourself instead of waiting for a relayer")
		})
		if err != nil {
			return err
		}
		defer e.close()
		if err := e.needAccount(); err != nil {
			return err
		}
		if err := e.dial(true); err != nil {
			return err
		}
		asset, err := assetOf(e.c)
		if err != nil {
			return err
		}
		u, err := parseAmt(asset, *amount)
		if err != nil || u == 0 {
			return fmt.Errorf("-amount must be a positive %s amount", asset.Symbol)
		}
		tk, err := e.cf.loadKeys(e.c, zk.Transact)
		if err != nil {
			return err
		}
		st, err := e.scan()
		if err != nil {
			return err
		}
		if st.LabelMode, err = e.c.LabelMode(); err != nil {
			return err
		}
		from, err := e.c.Address()
		if err != nil {
			return err
		}
		tx, err := vault.Deposit(tk, st, e.acct, uint64(u), from.String())
		if err != nil {
			return err
		}
		res, err := e.c.Transact(tx.Args, nil)
		if err != nil {
			return err
		}
		fmt.Printf("deposited %s (tx %s, gas %d)\n", amt(asset, u), res.Hash, res.GasUsed)
		if from, err := e.c.Address(); err == nil {
			e.w.Deposits = append(e.w.Deposits, wallet.Deposit{Vault: accountKey(&e.cf), Amount: u, From: from.String(), Time: time.Now().Unix()})
			if err := e.w.Save(); err != nil {
				fmt.Fprintln(os.Stderr, "warning: could not record the deposit:", err)
			}
		}
		if u%100_000 != 0 {
			fmt.Fprintln(os.Stderr, "note: unusual amounts are easy to match to a later withdrawal; round amounts blend in")
		}
		if *insert {
			return insertAll(&e.cf, e.c)
		}
		return nil
	case "ragequit":
		var labelHex *string
		e, err := openVault(rest, func(fs *flagSetT) {
			labelHex = fs.String("label", "", "deposit label (hex) to take back; default: each of your deposits with notes left")
		})
		if err != nil {
			return err
		}
		defer e.close()
		if err := e.needAccount(); err != nil {
			return err
		}
		if err := e.dial(true); err != nil {
			return err
		}
		st, err := e.scan()
		if err != nil {
			return err
		}
		if st.LabelMode, err = e.c.LabelMode(); err != nil {
			return err
		}
		if !st.LabelMode {
			return errors.New("this vault has no association-set provider, so nothing can be excluded: use speakeasy vault withdraw")
		}
		from, err := e.c.Address()
		if err != nil {
			return err
		}
		deps, err := e.c.VaultDeposits()
		if err != nil {
			return err
		}
		// The signer's own deposits that this account still holds notes from.
		held := map[fr.Element]uint64{}
		for _, n := range st.Notes {
			if n.InTree && !n.Spent {
				held[n.Note.Label] += n.Note.Amount
			}
		}
		var labels []fr.Element
		for _, d := range deps {
			if d.From != from.String() || held[d.Label] == 0 {
				continue
			}
			if *labelHex != "" && !strings.EqualFold(strings.TrimPrefix(*labelHex, "0x"), fmt.Sprintf("%x", d.Label.Bytes())) {
				continue
			}
			labels = append(labels, d.Label)
		}
		if len(labels) == 0 {
			return fmt.Errorf("no spendable notes from deposits made by %s in this account (ragequit pays only the address that deposited, and must be signed by it)", from)
		}
		tk, err := e.cf.loadKeys(e.c, zk.Transact)
		if err != nil {
			return err
		}
		ik, err := e.cf.loadKeys(e.c, zk.Insert)
		if err != nil {
			return err
		}
		asset, err := assetOf(e.c)
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "note: a ragequit is public: it shows this deposit's value going back to the address that made it")
		for _, l := range labels {
			for {
				tx, err := vault.Ragequit(tk, ik, st, e.acct, l, from.String())
				if errors.Is(err, vault.ErrNoRagequitNotes) {
					break
				}
				if err != nil {
					return err
				}
				res, err := e.c.Ragequit(tx.Args, nil)
				if err != nil {
					return err
				}
				fmt.Printf("ragequit: %s back to %s (tx %s, gas %d)\n", amt(asset, -tx.Args.ExtAmount), from, res.Hash, res.GasUsed)
				for _, o := range tx.Owned {
					for i := range st.Notes {
						if st.Notes[i].Commitment == o.Commitment {
							st.Notes[i].Spent = true
						}
					}
				}
			}
		}
		return nil
	case "send", "withdraw", "merge":
		var to, amount, relayURL, aspSet *string
		var maxFee *int64
		var wait *time.Duration
		e, err := openVault(rest, func(fs *flagSetT) {
			aspSet = fs.String("asp-set", "", "association set file or URL (vaults with a provider; default: the URI it published)")
			to = fs.String("to", "", "recipient: speakeasy1 address (send) or g1 address (withdraw)")
			amount = fs.String("amount", "", "amount to send or withdraw, in GNOT (or the vault's token)")
			relayURL = fs.String("relayer", "", "relayer URL, or several comma-separated (the cheapest is used, the others take over if it fails); empty submits from your own key (links you)")
			maxFee = fs.Int64("max-fee", -1, "refuse a relayer fee above this, in base units (default: a gas allowance of 250000 ugnot, or 1% of -amount for a token vault, plus 1% of a withdrawal)")
			wait = fs.Duration("wait", 0, "wait up to this long for incoming notes to be inserted")
		})
		if err != nil {
			return err
		}
		defer e.close()
		if err := e.needAccount(); err != nil {
			return err
		}
		if err := e.cf.network(true, *relayURL, *aspSet); err != nil {
			return err
		}
		if err := e.dial(*relayURL == ""); err != nil {
			return err
		}
		asset, err := assetOf(e.c)
		if err != nil {
			return err
		}
		// What leaves the vault, for the relayer's percentage share (a
		// withdrawal's amount is public; a transfer's is not and pays none).
		var outAmt int64
		if sub == "withdraw" {
			outAmt, _ = parseAmt(asset, *amount)
		}
		if *maxFee < 0 {
			// Default cap: a gas allowance plus 1% of what is withdrawn.
			// A token has no GNOT price, so its gas allowance is 1% of the amount.
			*maxFee = 250_000
			if asset.IsToken() {
				u, err := parseAmt(asset, *amount)
				if err != nil || u <= 0 {
					return fmt.Errorf("set -max-fee (in %s base units) for this token vault", asset.Symbol)
				}
				*maxFee = relay.PctOf(u, 100)
			}
			*maxFee += relay.PctOf(outAmt, 100)
		}
		pbps, _, err := e.c.ProtocolFee()
		if err != nil {
			return err
		}
		var cands []relay.Candidate
		if *relayURL != "" {
			info := func(u string) (relay.Info, error) {
				return (&relay.VaultHTTPClient{HTTPClient: relay.HTTPClient{URL: u}}).Info()
			}
			ok := func(in relay.Info) error {
				if in.Pool != e.cf.pool || in.ChainID != e.cf.chainID {
					return fmt.Errorf("serves %s on %s", in.Pool, in.ChainID)
				}
				if !strings.HasPrefix(in.Address, "g1") {
					return fmt.Errorf("reported an invalid address %q", in.Address)
				}
				if asset.IsToken() && in.Asset != asset.Key {
					return fmt.Errorf("prices in %q, not %s", in.Asset, asset.Key)
				}
				return nil
			}
			var bad []error
			// Gas fee, plus the relayer's share of a withdrawal, grossed up
			// for the vault's protocol fee on relayer fees (the gas fee is
			// quoted grossed up already).
			feeOf := func(in relay.Info) int64 {
				return in.Fee + relay.GrossUp(relay.PctOf(outAmt, in.FeeBps), min(in.ProtocolFeeBps, 100))
			}
			cands, bad = relay.Choose(relay.SplitURLs(*relayURL), info, feeOf, ok, *maxFee)
			for _, e := range bad {
				fmt.Fprintln(os.Stderr, "skipping relayer", e)
			}
			if len(cands) == 0 {
				return fmt.Errorf("no relayer is usable (see above); try others or raise -max-fee (%d)", *maxFee)
			}
			fmt.Printf("relayer fee %s (%s", amt(asset, cands[0].Fee), cands[0].URL)
			if len(cands) > 1 {
				fmt.Printf("; %d more on standby", len(cands)-1)
			}
			fmt.Println(")")
		}
		if sub == "withdraw" && pbps > 0 && outAmt > 0 {
			p := relay.ProtocolFee(outAmt, pbps)
			fmt.Printf("protocol fee %s (%d.%02d%%); the recipient receives %s\n", amt(asset, p), pbps/100, pbps%100, amt(asset, outAmt-p))
		}
		if *relayURL == "" {
			fmt.Fprintln(os.Stderr, "warning: self-submitting links this transaction to your public key; use -relayer for privacy")
		}
		relayed := len(cands) > 0
		tk, err := e.cf.loadKeys(e.c, zk.Transact)
		if err != nil {
			return err
		}
		deadline := time.Now().Add(*wait)
		var st *vault.State
		for {
			if st, err = e.scan(); err != nil {
				return err
			}
			if st.Incoming() == 0 || time.Now().After(deadline) {
				break
			}
			time.Sleep(3 * time.Second)
		}
		// Value leaves through a withdrawal or a relayer's fee.
		if err := vaultRules(e, st, sub == "withdraw" || relayed, *aspSet); err != nil {
			return err
		}
		if st.LabelMode && sub == "send" {
			fmt.Fprintln(os.Stderr, "note: this vault has an association-set provider, so the recipient can see which deposit funded this payment")
		}
		build := func(relayer string, fee int64, warn bool) (*vault.Tx, error) {
			var tx *vault.Tx
			var err error
			switch sub {
			case "send":
				addr, err := shielded.ParseAddress(*to)
				if err != nil {
					return nil, err
				}
				u, err := parseAmt(asset, *amount)
				if err != nil || u == 0 {
					return nil, fmt.Errorf("-amount must be a positive %s amount", asset.Symbol)
				}
				tx, err = vault.Send(tk, st, e.acct, addr, uint64(u), relayer, fee)
				if err != nil {
					return nil, err
				}
			case "withdraw":
				if full, err := e.c.VaultFull(); err != nil {
					return nil, err
				} else if full {
					fmt.Fprintln(os.Stderr, "the vault is full and only accepts whole-note withdrawals; withdrawing your largest notes in full (-amount ignored)")
					if !strings.HasPrefix(*to, "g1") {
						return nil, errors.New("-to must be a g1 address (use a fresh one)")
					}
					if tx, err = vault.Drain(tk, st, e.acct, *to, relayer, fee); err != nil {
						return nil, err
					}
					break
				}
				u, err := parseAmt(asset, *amount)
				if err != nil || u == 0 {
					return nil, fmt.Errorf("-amount must be a positive %s amount", asset.Symbol)
				}
				if !strings.HasPrefix(*to, "g1") {
					return nil, errors.New("-to must be a g1 address (use a fresh one)")
				}
				if warn {
					for _, w := range withdrawWarnings(e, *to, u, fee) {
						fmt.Fprintln(os.Stderr, "privacy warning:", w)
					}
				}
				tx, err = vault.Withdraw(tk, st, e.acct, *to, uint64(u), relayer, fee)
				if err != nil {
					return nil, err
				}
			case "merge":
				if tx, err = vault.Merge(tk, st, e.acct, relayer, fee); err != nil {
					return nil, err
				}
			}
			return tx, nil
		}
		var hash string
		var gas int64
		if !relayed {
			tx, err := build("", 0, true)
			if err != nil {
				return err
			}
			res, err := e.c.Transact(tx.Args, nil)
			if err != nil {
				return err
			}
			hash, gas = res.Hash, res.GasUsed
		}
		agreed := int64(0)
		if relayed {
			agreed = cands[0].Fee
		}
		for i, cd := range cands {
			if !relay.WithinFailover(agreed, cd.Fee) {
				return fmt.Errorf("relayers failed and the next (%s) asks %s, more than 10%% above the %s agreed; rerun to accept it", cd.URL, amt(asset, cd.Fee), amt(asset, agreed))
			}
			tx, err := build(cd.Info.Address, cd.Fee, i == 0)
			if err != nil {
				return err
			}
			a := tx.Args
			rc := &relay.VaultHTTPClient{HTTPClient: relay.HTTPClient{URL: cd.URL}}
			res, err := rc.Transact(relay.VaultRequest{
				Proof: base64.StdEncoding.EncodeToString(a.Proof), Root: chain.ElemHex(a.Root),
				Nullifiers: [2]string{chain.ElemHex(a.Nullifiers[0]), chain.ElemHex(a.Nullifiers[1])},
				Outputs:    [2]string{chain.ElemHex(a.Outputs[0]), chain.ElemHex(a.Outputs[1])},
				ExtAmount:  a.ExtAmount, Fee: a.Fee, Recipient: a.Recipient,
				Enc:       [2]string{base64.StdEncoding.EncodeToString(a.Enc[0]), base64.StdEncoding.EncodeToString(a.Enc[1])},
				AssocRoot: chain.ElemHex(a.AssocRoot),
			})
			if err == nil {
				hash, gas = res.TxHash, res.GasUsed
				break
			}
			if !relay.Retryable(err) || i == len(cands)-1 {
				return err
			}
			fmt.Fprintf(os.Stderr, "relayer %s failed (%v); trying %s\n", cd.URL, err, cands[i+1].URL)
		}
		fmt.Printf("%s done (tx %s, gas %d)\n", sub, hash, gas)
		return nil
	default:
		fmt.Fprintln(os.Stderr, vaultUsage)
		os.Exit(2)
	}
	return nil
}

// insertAll drains the insertion queue with this client's key.
func insertAll(cf *chainFlags, c *chain.Client) error {
	ins, err := cf.loadKeys(c, zk.Insert)
	if err != nil {
		return err
	}
	for {
		n, res, err := relay.InsertOnce(c, ins)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		fmt.Printf("inserted %d queued note(s) (tx %s, gas %d)\n", n, res.Hash, res.GasUsed)
	}
}

// withdrawWarnings lists what would let an observer link a withdrawal to
// this wallet's deposits despite the proof.
func withdrawWarnings(e *vaultEnv, to string, amount, fee int64) []string {
	var out []string
	key := accountKey(&e.cf)
	now := time.Now().Unix()
	for _, d := range e.w.Deposits {
		if d.Vault != key {
			continue
		}
		if d.From == to {
			out = append(out, "you deposited from "+to+"; withdrawing to it links the two directly (use a fresh address)")
		}
		if diff := d.Amount - amount; diff >= -fee && diff <= fee {
			out = append(out, fmt.Sprintf("the amount matches your %d ugnot deposit; observers can link them (withdraw a different amount, or in parts)", d.Amount))
		}
		if now-d.Time < 3600 {
			out = append(out, fmt.Sprintf("you deposited %d min ago; waiting longer makes timing analysis harder", (now-d.Time)/60+1))
		}
	}
	if amount%100_000 != 0 {
		out = append(out, "unusual amounts stand out; round amounts blend in")
	}
	if e.c != nil {
		if n, err := e.c.NextIndex(); err == nil && n < 20 {
			out = append(out, fmt.Sprintf("only %d notes in the vault so far: the crowd you hide in is small", n))
		}
	}
	return dedupe(out)
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// vaultRules fills in the vault's rules on a scanned state: label mode,
// and for withdrawals while a provider is active, its association set.
func vaultRules(e *vaultEnv, st *vault.State, withdrawal bool, src string) error {
	var err error
	if st.LabelMode, err = e.c.LabelMode(); err != nil {
		return err
	}
	if !withdrawal || !st.LabelMode {
		return nil
	}
	active, err := e.c.AssociationActive()
	if err != nil {
		return err
	}
	if !active {
		fmt.Println("the vault's association-set provider has gone silent; withdrawing without a set (fallback)")
		return nil
	}
	if src == "" {
		if src, err = e.c.AssociationURI(); err != nil {
			return err
		}
		if !strings.HasPrefix(src, "https://") && !strings.HasPrefix(src, "http://") {
			return fmt.Errorf("the provider published %q, not an http(s) URL; download the set and pass -asp-set", src)
		}
		fmt.Fprintln(os.Stderr, "note: fetching the set right before withdrawing shows the provider your IP and timing; download it earlier and pass -asp-set for more privacy")
	}
	set, err := asp.Load(src)
	if err != nil {
		return err
	}
	latest, err := e.c.AssociationRoot()
	if err != nil {
		return err
	}
	if !strings.EqualFold(set.Root, latest) {
		return fmt.Errorf("association set %s is not the provider's latest (%s)", set.Root, latest)
	}
	t, err := set.Tree()
	if err != nil {
		return err
	}
	deps, err := e.c.VaultDeposits()
	if err != nil {
		return err
	}
	known := map[fr.Element]bool{}
	for _, d := range deps {
		known[d.Label] = true
	}
	real := 0
	for i := uint64(0); i < t.NextIndex(); i++ {
		if known[t.Leaf(i)] {
			real++
		}
	}
	fmt.Printf("association set: %d approved deposits\n", real)
	if real < 20 {
		fmt.Fprintf(os.Stderr, "privacy warning: the association set covers only %d deposits; your withdrawal hides among those alone\n", real)
	}
	st.Assoc = t
	return nil
}

// splitFlag returns the value of -name (or --name) in args, "" if absent.
func splitFlag(args []string, name string) string {
	for i, a := range args {
		k, v, eq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "-") || k != name {
			continue
		}
		if eq {
			return v
		}
		if i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// dropFlag removes -name and its value from args.
func dropFlag(args []string, name string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		k, _, eq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if strings.HasPrefix(a, "-") && k == name {
			if !eq {
				i++
			}
			continue
		}
		out = append(out, a)
	}
	return out
}

// setFlag replaces (or adds) -name value in args.
func setFlag(args []string, name, value string) []string {
	return append(dropFlag(args, name), "-"+name, value)
}

// readLine reads one line (a secret passed on stdin), without its newline.
func readLine(r io.Reader) (string, error) {
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && (err != io.EOF || line == "") {
		return "", err
	}
	return strings.TrimSpace(line), nil
}
