//go:build js && wasm

package main

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"syscall/js"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/gnolang/gno/tm2/pkg/crypto"

	"github.com/speakeasy-gno/speakeasy/internal/adapter"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/note"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
	"github.com/speakeasy-gno/speakeasy/internal/vault"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// Vault state: the account, its own note tree (separate from the pool's)
// and the result of the last scan. Pages fetch outputs and leaves, check
// nullifiers through the shard query, and hand everything in here.
var (
	vAcct    *shielded.Account
	vTree    = merkle.New()
	vOutputs []shielded.Output
	vNulls   []fr.Element
	vState   *vault.State
	// The last deposit proved, for a private swap's re-shield.
	vLastDeposit *shielded.TransactArgs
)

func registerVault(api js.Value) {
	api.Set("vaultAccount", fn(vaultAccount))
	api.Set("vaultAccountFromSignature", fn(vaultAccountFromSignature))
	api.Set("vaultSyncLeaves", fn(vaultSyncLeaves))
	api.Set("vaultAddOutputs", fn(vaultAddOutputs))
	api.Set("vaultScan", fn(vaultScan))
	api.Set("vaultAddNullifiers", fn(vaultAddNullifiers))
	api.Set("vaultProve", fn(vaultProve))
	api.Set("vaultRules", fn(vaultRules))
	// vaultSwapCall(dir, minOut, surplusTo) encodes the adapter call for a
	// private swap whose re-shield is the last deposit proved.
	api.Set("vaultSwapCall", fn(func(a []js.Value) (map[string]any, error) {
		if vLastDeposit == nil {
			return nil, errors.New("prove the re-shield deposit first")
		}
		call, err := adapter.SwapCall(a[0].String(), int64(a[1].Float()), a[2].String(), *vLastDeposit)
		if err != nil {
			return nil, err
		}
		return map[string]any{"call": base64.StdEncoding.EncodeToString(call)}, nil
	}))
	api.Set("vaultViewingKey", fn(func([]js.Value) (map[string]any, error) {
		if err := needAcct(); err != nil {
			return nil, err
		}
		return map[string]any{"key": vAcct.ViewingKey().String()}, nil
	}))
	api.Set("vaultReset", fn(func([]js.Value) (map[string]any, error) {
		vTree, vOutputs, vNulls, vState = merkle.New(), nil, nil, nil
		return map[string]any{}, nil
	}))
	// vaultForget drops the account and everything scanned or proved for
	// it (the page forgets the account).
	api.Set("vaultForget", fn(func([]js.Value) (map[string]any, error) {
		vAcct, vState, vLastDeposit = nil, nil, nil
		vTree, vOutputs, vNulls = merkle.New(), nil, nil
		return map[string]any{}, nil
	}))
	// deriveNote(chainId, pool, counter): the pool note the account's key
	// derives for that counter (note.Derive), so its Secret Recovery Key restores it.
	api.Set("deriveNote", fn(func(a []js.Value) (map[string]any, error) {
		if err := needAcct(); err != nil {
			return nil, err
		}
		n := note.Derive(vAcct.SK, a[0].String(), a[1].String(), uint64(a[2].Int()))
		info := noteInfo(n)
		info["counter"] = a[2].Int()
		return info, nil
	}))
	// vaultAudit(viewingKey, deposits[]) builds the audit report from the
	// downloaded logs: for a pasted viewing key, or this account when the
	// key is empty. deposits are the vault's "label:amount:depositor"
	// records. Returns {address, json} (json: vault.Audit).
	api.Set("vaultAudit", fn(func(a []js.Value) (map[string]any, error) {
		var v shielded.Viewer
		var addr string
		if k := a[0].String(); k != "" {
			vk, err := shielded.ParseViewingKey(k)
			if err != nil {
				return nil, err
			}
			v, addr = vk, vk.Address().String()
		} else {
			if err := needAcct(); err != nil {
				return nil, err
			}
			v, addr = vAcct, vAcct.Address().String()
		}
		var deps []vault.DepositRecord
		for i := 0; i < a[1].Length(); i++ {
			parts := strings.SplitN(a[1].Index(i).String(), ":", 3)
			if len(parts) != 3 {
				return nil, errors.New("bad deposit record")
			}
			amt, err := strconv.ParseUint(parts[1], 10, 64)
			if err != nil {
				return nil, errors.New("bad deposit record")
			}
			deps = append(deps, vault.DepositRecord{Label: strings.ToLower(parts[0]), Depositor: strings.TrimSpace(parts[2]), Amount: amt})
		}
		rep, err := vault.BuildAudit(localChain{}, v, addr, deps)
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(rep)
		if err != nil {
			return nil, err
		}
		return map[string]any{"address": addr, "json": string(b)}, nil
	}))
	// realmAddress(path) is a realm's address (gnolang.DerivePkgCryptoAddr):
	// the spender a token deposit approves.
	api.Set("realmAddress", fn(func(a []js.Value) (map[string]any, error) {
		p := a[0].String()
		if !strings.HasPrefix(p, "gno.land/r/") {
			return nil, errors.New("not a realm path")
		}
		return map[string]any{"address": crypto.AddressFromPreimage([]byte("pkgPath:" + p)).String()}, nil
	}))
	api.Set("vaultCheckAddress", fn(func(a []js.Value) (map[string]any, error) {
		if _, err := shielded.ParseAddress(a[0].String()); err != nil {
			return nil, err
		}
		return map[string]any{}, nil
	}))
}

// vaultAccount(key) loads the account from a Secret Recovery Key; an empty key
// creates a fresh one. Returns {key, address}.
func vaultAccount(a []js.Value) (map[string]any, error) {
	var acct *shielded.Account
	var err error
	if k := a[0].String(); k != "" {
		acct, err = shielded.ParseKey(k)
	} else {
		acct, err = shielded.NewAccount()
	}
	if err != nil {
		return nil, err
	}
	if vAcct == nil || vAcct.Key() != acct.Key() {
		vState = nil
	}
	vAcct = acct
	return map[string]any{"key": acct.Key(), "address": acct.Address().String()}, nil
}

// vaultAccountFromSignature(sigB64) loads the account derived from a
// wallet signature over the app's fixed message (see web/app.js).
func vaultAccountFromSignature(a []js.Value) (map[string]any, error) {
	sig, err := base64.StdEncoding.DecodeString(a[0].String())
	if err != nil {
		return nil, fmt.Errorf("bad signature: %w", err)
	}
	acct, err := shielded.AccountFromSignature(sig)
	if err != nil {
		return nil, err
	}
	if vAcct == nil || vAcct.Key() != acct.Key() {
		vState = nil
	}
	vAcct = acct
	return map[string]any{"key": acct.Key(), "address": acct.Address().String()}, nil
}

func parseElem(h string) (fr.Element, error) {
	var e fr.Element
	bz, err := hex.DecodeString(h)
	if err != nil || len(bz) != 32 {
		return e, fmt.Errorf("bad field element %q", h)
	}
	return e, e.SetBytesCanonical(bz)
}

// vaultSyncLeaves(hexLeaves[], total) mirrors syncLeaves for the vault tree.
func vaultSyncLeaves(a []js.Value) (map[string]any, error) {
	list, total := a[0], a[1].Int()
	if total < int(vTree.NextIndex()) {
		vTree, vOutputs, vNulls = merkle.New(), nil, nil
	}
	for i := 0; i < list.Length(); i++ {
		e, err := parseElem(list.Index(i).String())
		if err != nil {
			return nil, err
		}
		if _, err := vTree.Insert(e); err != nil {
			return nil, err
		}
	}
	r := vTree.Root()
	return map[string]any{"count": int(vTree.NextIndex()), "root": hexElem(r.Bytes())}, nil
}

// vaultAddOutputs(entries[]) appends outputs-log entries (208 hex chars:
// commitment then ciphertext) beyond those already held. Returns {count}.
func vaultAddOutputs(a []js.Value) (map[string]any, error) {
	list := a[0]
	for i := 0; i < list.Length(); i++ {
		raw, err := hex.DecodeString(list.Index(i).String())
		if err != nil || len(raw) != 32+shielded.CipherSize {
			return nil, errors.New("bad output entry")
		}
		var cm fr.Element
		if err := cm.SetBytesCanonical(raw[:32]); err != nil {
			return nil, err
		}
		vOutputs = append(vOutputs, shielded.Output{Commitment: cm, Cipher: raw[32:]})
	}
	return map[string]any{"count": len(vOutputs)}, nil
}

// vaultAddNullifiers(hex) appends a page of the spent-nullifier log
// (concatenated hex, 64 chars each). Returns {count}.
func vaultAddNullifiers(a []js.Value) (map[string]any, error) {
	raw, err := hex.DecodeString(a[0].String())
	if err != nil || len(raw)%32 != 0 {
		return nil, errors.New("bad nullifier page")
	}
	for i := 0; i < len(raw); i += 32 {
		var e fr.Element
		if err := e.SetBytesCanonical(raw[i : i+32]); err != nil {
			return nil, err
		}
		vNulls = append(vNulls, e)
	}
	return map[string]any{"count": len(vNulls)}, nil
}

// localChain serves vault.Scan from what the page downloaded: the whole
// tree, outputs log and nullifier log, so the node never learns which
// notes are this wallet's.
type localChain struct{}

func (localChain) SyncTree() (*merkle.Tree, error)        { return vTree, nil }
func (localChain) Outputs(int) ([]shielded.Output, error) { return vOutputs, nil }
func (localChain) Nullifiers(int) ([]fr.Element, error)   { return vNulls, nil }

func needAcct() error {
	if vAcct == nil {
		return errors.New("no shielded account loaded")
	}
	return nil
}

// vaultScan(vaultPath, chainId) trial-decrypts the outputs and returns the
// account's notes and balances: {balance, incoming, notes: [{amount,
// commitment, index, inTree, spent}]}. Proofs built from the scan are bound
// to that vault and chain.
func vaultScan(a []js.Value) (map[string]any, error) {
	if err := needAcct(); err != nil {
		return nil, err
	}
	if len(a) < 2 || !strings.HasPrefix(a[0].String(), "gno.land/r/") || a[1].String() == "" {
		return nil, errors.New("vaultScan needs the vault path and chain id")
	}
	st, err := vault.Scan(localChain{}, vAcct)
	if err != nil {
		return nil, err
	}
	st.Bind(crypto.AddressFromPreimage([]byte("pkgPath:"+a[0].String())).String(), a[1].String())
	vState = st
	return map[string]any{
		"balance":  float64(st.Balance()),
		"incoming": float64(st.Incoming()),
		"notes":    notesJS(),
	}, nil
}

func notesJS() []any {
	var out []any
	for _, n := range vState.Notes {
		m := map[string]any{
			"amount":     float64(n.Note.Amount),
			"commitment": hexElem(n.Commitment.Bytes()),
			"inTree":     n.InTree,
			"spent":      n.Spent,
		}
		if n.InTree {
			m["index"] = int(n.Index)
		}
		{
			l := n.Note.Label.Bytes()
			m["label"] = hexElem(l)
		}
		out = append(out, m)
	}
	return out
}

// vaultProve(kind, to, amount, relayer, fee) proves a deposit, send,
// withdraw or merge against the last scan. amount and fee are ugnot.
// Returns the realm call arguments, base64 for bytes and hex for field
// elements, ready for the relayer or a wallet MsgCall.
func vaultProve(a []js.Value) (map[string]any, error) {
	if err := needAcct(); err != nil {
		return nil, err
	}
	if vState == nil {
		return nil, errors.New("scan first")
	}
	k, err := key(zk.Transact)
	if err != nil {
		return nil, err
	}
	kind, to := a[0].String(), a[1].String()
	for _, v := range []js.Value{a[2], a[4]} {
		if f := v.Float(); f < 0 || f > 1<<53 || f != math.Trunc(f) {
			return nil, errors.New("amounts must be whole ugnot")
		}
	}
	amount, relayer, fee := uint64(a[2].Float()), a[3].String(), int64(a[4].Float())
	var tx *vault.Tx
	switch kind {
	case "deposit":
		// a[5]: the depositor's g1 address (the label is bound to it).
		if len(a) < 6 || a[5].String() == "" {
			return nil, errors.New("deposit needs the depositor's address")
		}
		tx, err = vault.Deposit(k, vState, vAcct, amount, a[5].String())
	case "send":
		var addr shielded.Address
		if addr, err = shielded.ParseAddress(to); err == nil {
			tx, err = vault.Send(k, vState, vAcct, addr, amount, relayer, fee)
		}
	case "withdrawcall":
		// a[5]: the adapter call (base64) the withdrawal is bound to; to is
		// the adapter realm's address, the only caller that can collect it.
		var call []byte
		if len(a) > 5 {
			call, err = base64.StdEncoding.DecodeString(a[5].String())
		}
		if err == nil && len(call) == 0 {
			err = errors.New("a bound withdrawal needs its call")
		}
		if err == nil {
			if _, err = crypto.AddressFromBech32(to); err != nil {
				err = errors.New("recipient must be a valid g1 address")
			}
		}
		if err == nil {
			tx, err = vault.WithdrawCall(k, vState, vAcct, to, amount, relayer, fee, call)
		}
	case "withdraw", "drain":
		if _, err := crypto.AddressFromBech32(to); err != nil {
			return nil, errors.New("recipient must be a valid g1 address")
		}
		if kind == "drain" {
			tx, err = vault.Drain(k, vState, vAcct, to, relayer, fee)
		} else {
			tx, err = vault.Withdraw(k, vState, vAcct, to, amount, relayer, fee)
		}
	case "merge":
		tx, err = vault.Merge(k, vState, vAcct, relayer, fee)
	case "merge-largest":
		tx, err = vault.MergeLargest(k, vState, vAcct, relayer, fee)
	default:
		err = fmt.Errorf("unknown vault action %q", kind)
	}
	if err != nil {
		return nil, err
	}
	x := tx.Args
	if kind == "deposit" {
		vLastDeposit = &x
	}
	b64 := base64.StdEncoding.EncodeToString
	elem := func(e fr.Element) string { return hexElem(e.Bytes()) }
	return map[string]any{
		"proof":        b64(x.Proof),
		"root":         elem(x.Root),
		"nullifiers":   []any{elem(x.Nullifiers[0]), elem(x.Nullifiers[1])},
		"outputs":      []any{elem(x.Outputs[0]), elem(x.Outputs[1])},
		"extAmount":    float64(x.ExtAmount),
		"fee":          float64(x.Fee),
		"recipient":    x.Recipient,
		"relayer":      x.Relayer,
		"enc":          []any{b64(x.Enc[0]), b64(x.Enc[1])},
		"depositLabel": elem(x.DepositLabel),
		"depositNonce": b64(nonceOrZero(x.DepositNonce)),
		"assocRoot":    elem(x.AssocRoot),
	}, nil
}

// vaultRules(labelMode, assocLeaves|null) sets the vault's rules for the
// next proof: label mode (the vault has a provider) and, for withdrawals
// while the provider is active, its association set (label hex list).
func vaultRules(a []js.Value) (map[string]any, error) {
	if vState == nil {
		return nil, errors.New("scan first")
	}
	vState.LabelMode = a[0].Bool()
	vState.Assoc = nil
	if len(a) > 1 && a[1].Truthy() {
		t := merkle.New()
		for i := 0; i < a[1].Length(); i++ {
			e, err := parseElem(a[1].Index(i).String())
			if err != nil {
				return nil, err
			}
			if _, err := t.Insert(e); err != nil {
				return nil, err
			}
		}
		vState.Assoc = t
		r := t.Root()
		return map[string]any{"assocRoot": hexElem(r.Bytes())}, nil
	}
	return map[string]any{}, nil
}

func nonceOrZero(n []byte) []byte {
	if len(n) == 32 {
		return n
	}
	return make([]byte, 32)
}
