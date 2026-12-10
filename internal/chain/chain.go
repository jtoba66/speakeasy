// Package chain talks to a gno.land node: realm queries, tree sync, and the
// transactions the CLI and relayer send to the pool and vault.
package chain

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
	"strconv"
	"strings"
	"sync"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/gnolang/gno/gno.land/pkg/gnoclient"
	"github.com/gnolang/gno/gno.land/pkg/sdk/vm"
	"github.com/gnolang/gno/gnovm/pkg/gnolang"
	"github.com/gnolang/gno/tm2/pkg/amino"
	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/client"
	"github.com/gnolang/gno/tm2/pkg/crypto"
	"github.com/gnolang/gno/tm2/pkg/std"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
)

// DefaultPool is the realm path used when none is given.
const DefaultPool = "gno.land/r/speakeasy/pool"

// DefaultDenomination is the note size of a pool deployed without -denom.
const DefaultDenomination = 1_000_000

// Config selects a node, chain and pool.
type Config struct {
	RPC     string
	ChainID string
	Pool    string
	GasFee  string // e.g. "1000000ugnot", or "auto" (or empty) to price from the chain
	// GasWanted caps gas per tx; 0 means simulate and add a margin.
	GasWanted int64
}

// Client is a gnoclient plus pool helpers. Signer may be nil for read-only use.
type Client struct {
	cfg    Config
	gc     *gnoclient.Client
	leaves LeafCache
	denom  int64 // cached NoteSize()
	fee    int64 // cached InsertReward(), valid when feeOK
	feeOK  bool
	asset  AssetInfo // cached Asset()
	// The spent-nullifier log downloaded so far (IsSpent); a relayer
	// calls it from concurrent requests.
	nullMu  sync.Mutex
	nulls   []fr.Element
	nullSet map[fr.Element]bool
}

// Dial connects to cfg.RPC: one node, or several separated by commas that
// it fails over between (see failoverCaller).
func Dial(cfg Config, signer gnoclient.Signer) (*Client, error) {
	if cfg.Pool == "" {
		cfg.Pool = DefaultPool
	}
	urls := splitRPC(cfg.RPC)
	if len(urls) == 0 {
		return nil, errors.New("chain: no node RPC address")
	}
	fc, err := newFailoverCaller(urls)
	if err != nil {
		return nil, err
	}
	// A signature over the wrong chain id only fails later as a generic
	// "signature verification failed", so every node that answers must
	// serve cfg.ChainID. A node that is down now is kept as a fallback.
	reached := 0
	for i, u := range urls {
		st, err := rpcclient.NewRPCClient(fc.callers[i]).Status(context.Background(), nil)
		if err != nil {
			continue
		}
		reached++
		if got := st.NodeInfo.Network; cfg.ChainID != "" && got != cfg.ChainID {
			return nil, fmt.Errorf("chain: node %s serves chain %q, not %q", u, got, cfg.ChainID)
		}
	}
	if reached == 0 {
		return nil, fmt.Errorf("chain: cannot reach %s", cfg.RPC)
	}
	rpc := rpcclient.NewRPCClient(fc)
	return &Client{cfg: cfg, gc: &gnoclient.Client{Signer: signer, RPCClient: rpc}}, nil
}

// CheckVK compares a verifying key digest with the one compiled into the
// deployed realm. Proving with mismatched keys only fails on-chain as
// "invalid proof", so clients call this once at startup.
func (c *Client) CheckVK(circuit, localDigest string) error {
	out, err := c.qeval(fmt.Sprintf("VKDigest(%q)", circuit))
	if err != nil {
		return err
	}
	deployed, err := parseString(out)
	if err != nil {
		return err
	}
	if deployed == "" {
		return fmt.Errorf("chain: %s has no %s verifying key; is it the right kind of realm (pool or vault)?", c.cfg.Pool, circuit)
	}
	if deployed != localDigest {
		short := func(s string) string {
			if len(s) > 12 {
				return s[:12]
			}
			return s
		}
		return fmt.Errorf("chain: local %s keys do not match the pool at %s (deployed vk %s…, local %s…); use the keys the pool was deployed with", circuit, c.cfg.Pool, short(deployed), short(localDigest))
	}
	return nil
}

// Address returns the signer's address.
func (c *Client) Address() (crypto.Address, error) {
	if c.gc.Signer == nil {
		return crypto.Address{}, errors.New("chain: no signer")
	}
	info, err := c.gc.Signer.Info()
	if err != nil {
		return crypto.Address{}, err
	}
	return info.GetAddress(), nil
}

func (c *Client) qeval(expr string) (string, error) {
	out, _, err := c.gc.QEval(c.cfg.Pool, expr)
	return out, err
}

// parseString reads the first `("..." string)` value from qeval output.
func parseString(out string) (string, error) {
	// An empty string renders as "( string)" (no quotes).
	if strings.TrimSpace(out) == "( string)" {
		return "", nil
	}
	i := strings.Index(out, `("`)
	j := strings.LastIndex(out, `" string)`)
	if i < 0 || j < i+2 {
		return "", fmt.Errorf("chain: unexpected qeval output %q", out)
	}
	return strconv.Unquote(out[i+1 : j+1])
}

func parseScalar(out, typ string) (string, error) {
	out = strings.TrimSpace(out)
	suffix := " " + typ + ")"
	if !strings.HasPrefix(out, "(") || !strings.HasSuffix(out, suffix) {
		return "", fmt.Errorf("chain: unexpected qeval output %q", out)
	}
	return strings.TrimSuffix(strings.TrimPrefix(out, "("), suffix), nil
}

// Denomination returns the pool's note size in ugnot (queried once).
func (c *Client) Denomination() (int64, error) {
	if c.denom > 0 {
		return c.denom, nil
	}
	out, err := c.qeval("NoteSize()")
	if err != nil {
		return 0, err
	}
	v, err := parseScalar(out, "int64")
	if err != nil {
		return 0, err
	}
	d, err := strconv.ParseInt(v, 10, 64)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("chain: bad note size %q", v)
	}
	c.denom = d
	return d, nil
}

// DepositFee returns the extra ugnot a deposit pays for its inserter.
func (c *Client) DepositFee() (int64, error) {
	if c.feeOK {
		return c.fee, nil
	}
	out, err := c.qeval("InsertReward()")
	if err != nil {
		return 0, err
	}
	v, err := parseScalar(out, "int64")
	if err != nil {
		return 0, err
	}
	f, err := strconv.ParseInt(v, 10, 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("chain: bad deposit fee %q", v)
	}
	c.fee, c.feeOK = f, true
	return f, nil
}

// Pool returns the realm path this client talks to.
func (c *Client) Pool() string { return c.cfg.Pool }

// Root returns the pool's current root.
func (c *Client) Root() (fr.Element, error) {
	out, err := c.qeval("Root()")
	if err != nil {
		return fr.Element{}, err
	}
	h, err := parseString(out)
	if err != nil {
		return fr.Element{}, err
	}
	return hexElem(h)
}

// NextIndex returns the pool's next leaf index.
func (c *Client) NextIndex() (uint64, error) {
	out, err := c.qeval("NextIndex()")
	if err != nil {
		return 0, err
	}
	s, err := parseScalar(out, "uint64")
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(s, 10, 64)
}

func (c *Client) boolQuery(expr string) (bool, error) {
	out, err := c.qeval(expr)
	if err != nil {
		return false, err
	}
	s, err := parseScalar(out, "bool")
	return s == "true", err
}

// PoolBalance returns what the pool realm holds, in its asset's base unit.
func (c *Client) PoolBalance() (int64, error) {
	if a, err := c.Asset(); err != nil {
		return 0, err
	} else if a.IsToken() {
		return c.TokenBalance(a.Key, gnolang.DerivePkgCryptoAddr(c.cfg.Pool).String())
	}
	coins, _, err := c.gc.QueryBalance(gnolang.DerivePkgCryptoAddr(c.cfg.Pool))
	if err != nil {
		return 0, err
	}
	return coins.AmountOf("ugnot"), nil
}

// AssociationProvider returns the pool's association-set provider ("" if none).
func (c *Client) AssociationProvider() (string, error) {
	out, err := c.qeval("AssociationProvider()")
	if err != nil {
		return "", err
	}
	return parseString(out)
}

// VaultDeposit is one entry of the vault's deposit log.
type VaultDeposit struct {
	Label  fr.Element
	Amount int64
	From   string
}

// VaultDeposits fetches the vault's whole deposit log (for providers
// building association sets, and for counting real deposits in a set).
func (c *Client) VaultDeposits() ([]VaultDeposit, error) {
	var out []VaultDeposit
	for {
		res, err := c.qeval(fmt.Sprintf("Deposits(%d, 512)", len(out)))
		if err != nil {
			return nil, err
		}
		page, err := parseString(res)
		if err != nil {
			return nil, err
		}
		if page == "" {
			return out, nil
		}
		for _, e := range strings.Split(page, ",") {
			f := strings.SplitN(e, ":", 3)
			if len(f) != 3 {
				return nil, errors.New("chain: bad deposit entry")
			}
			l, err := ParseElemHex(f[0])
			if err != nil {
				return nil, err
			}
			amt, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				return nil, err
			}
			out = append(out, VaultDeposit{Label: l, Amount: amt, From: f[2]})
		}
	}
}

// LabelMode reports whether the vault keeps value from different deposits
// apart (it has an association-set provider).
func (c *Client) LabelMode() (bool, error) { return c.boolQuery("LabelMode()") }

// AssociationActive reports whether withdrawals currently need a provider
// set (false with no provider, or after it went silent).
func (c *Client) AssociationActive() (bool, error) { return c.boolQuery("AssociationActive()") }

// AssociationURI returns where the latest association set is published.
func (c *Client) AssociationURI() (string, error) {
	out, err := c.qeval("AssociationURI()")
	if err != nil {
		return "", err
	}
	return parseString(out)
}

// AssociationRoot returns the latest published association root as hex.
func (c *Client) AssociationRoot() (string, error) {
	out, err := c.qeval("AssociationRoot()")
	if err != nil {
		return "", err
	}
	return parseString(out)
}

// VaultFull reports whether the vault only accepts whole-note withdrawals.
func (c *Client) VaultFull() (bool, error) { return c.boolQuery("IsFull()") }

// VaultAccounted returns the vault's own record of the GNOT it holds.
func (c *Client) VaultAccounted() (int64, error) {
	out, err := c.qeval("Balance()")
	if err != nil {
		return 0, err
	}
	v, err := parseScalar(out, "int64")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(v, 10, 64)
}

// IsSpentDirect asks the realm about one nullifier hash. Cheap and exact,
// but it reveals the hash to the node; relayers (which submit it publicly
// anyway) use this, wallets use IsSpent.
func (c *Client) IsSpentDirect(nh fr.Element) (bool, error) {
	return c.boolQuery(fmt.Sprintf("IsSpent(%q)", ElemHex(nh)))
}

// IsSpent reports whether a nullifier hash was already used. It downloads
// the nullifier's whole shard and checks locally, so the node learns one
// byte of the nullifier, not all of it.
func (c *Client) IsSpent(nh fr.Element) (bool, error) {
	// Download the whole spent-nullifier log (incrementally) and check
	// locally: no query depends on which notes this wallet owns, so the
	// node cannot match a query to the withdrawal that follows it.
	c.nullMu.Lock()
	defer c.nullMu.Unlock()
	page, err := c.Nullifiers(len(c.nulls))
	if err != nil {
		return false, err
	}
	if c.nullSet == nil {
		c.nullSet = map[fr.Element]bool{}
	}
	for _, n := range page {
		c.nulls = append(c.nulls, n)
		c.nullSet[n] = true
	}
	return c.nullSet[nh], nil
}

// IsKnownRoot reports whether the pool still accepts proofs against root.
func (c *Client) IsKnownRoot(root fr.Element) (bool, error) {
	return c.boolQuery(fmt.Sprintf("IsKnownRoot(%q)", ElemHex(root)))
}

// LeafCache persists fetched commitments between runs so SyncTree only
// downloads new leaves. Nil means no cache.
type LeafCache interface {
	Load() ([]fr.Element, error)
	Save([]fr.Element) error
}

// SetLeafCache installs a cache for SyncTree.
func (c *Client) SetLeafCache(lc LeafCache) { c.leaves = lc }

// SyncTree rebuilds the note tree from the pool's stored commitments
// (continuing from the cache when one is set) and checks the result
// against the on-chain root, retrying once if a deposit landed mid-sync.
func (c *Client) SyncTree() (*merkle.Tree, error) {
	var cached []fr.Element
	if c.leaves != nil {
		var err error
		if cached, err = c.leaves.Load(); err != nil {
			return nil, err
		}
	}
	for attempt := 0; ; attempt++ {
		t := merkle.New()
		leaves := append([]fr.Element(nil), cached...)
		for _, e := range leaves {
			if _, err := t.Insert(e); err != nil {
				return nil, err
			}
		}
		for {
			out, err := c.qeval(fmt.Sprintf("Commitments(%d, 512)", t.NextIndex()))
			if err != nil {
				return nil, err
			}
			page, err := parseString(out)
			if err != nil {
				return nil, err
			}
			if page == "" {
				break
			}
			for _, h := range strings.Split(page, ",") {
				e, err := hexElem(h)
				if err != nil {
					return nil, err
				}
				if _, err := t.Insert(e); err != nil {
					return nil, err
				}
				leaves = append(leaves, e)
			}
		}
		root, err := c.Root()
		if err != nil {
			return nil, err
		}
		if t.Root() == root {
			if c.leaves != nil {
				if err := c.leaves.Save(leaves); err != nil {
					return nil, err
				}
			}
			return t, nil
		}
		if attempt == 1 {
			// Could also be a stale cache for a redeployed pool: drop it.
			cached = nil
		}
		if attempt >= 2 {
			return nil, errors.New("chain: synced tree does not match on-chain root")
		}
	}
}

// ErrNotBroadcast wraps failures that happened before anything was sent
// to the network (account lookup, signing, simulation), so callers know
// the transaction cannot have landed.
type ErrNotBroadcast struct{ Err error }

func (e ErrNotBroadcast) Error() string { return e.Err.Error() }
func (e ErrNotBroadcast) Unwrap() error { return e.Err }

// TxResult is the outcome of a broadcast.
type TxResult struct {
	Hash    string
	Height  int64
	GasUsed int64
}

func (c *Client) call(fn string, send std.Coins, args ...string) (*TxResult, error) {
	return c.CallPath(c.cfg.Pool, fn, send, args...)
}

// CallPath invokes a crossing function on any realm path.
func (c *Client) CallPath(path, fn string, send std.Coins, args ...string) (*TxResult, error) {
	addr, err := c.Address()
	if err != nil {
		return nil, err
	}
	msg := vm.MsgCall{Caller: addr, Send: send, PkgPath: path, Func: fn, Args: args}
	return c.broadcast(fn, func(cfg gnoclient.BaseTxCfg) (*std.Tx, error) { return gnoclient.NewCallTx(cfg, msg) })
}

// broadcast simulates (for gas and to catch failures for free), prices the
// fee, signs and submits the transaction that build produces.
func (c *Client) broadcast(what string, build func(gnoclient.BaseTxCfg) (*std.Tx, error)) (*TxResult, error) {
	return c.broadcastGuarded(what, build, nil)
}

// Guard can veto a transaction after simulation, given the gas it will
// request and the fee in ugnot it will pay.
type Guard func(gasWanted, feeUgnot int64) error

func (c *Client) broadcastGuarded(what string, build func(gnoclient.BaseTxCfg) (*std.Tx, error), guard Guard) (*TxResult, error) {
	res, err := c.prepareAndSend(what, build, guard)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (c *Client) prepareAndSend(what string, build func(gnoclient.BaseTxCfg) (*std.Tx, error), guard Guard) (*TxResult, error) {
	notSent := func(err error) (*TxResult, error) { return nil, ErrNotBroadcast{err} }
	addr, err := c.Address()
	if err != nil {
		return notSent(err)
	}
	acc, _, err := c.gc.QueryAccount(addr)
	if err != nil {
		return notSent(fmt.Errorf("chain: query account %s: %w", addr, err))
	}
	cfg := gnoclient.BaseTxCfg{
		GasFee: c.cfg.GasFee, GasWanted: c.cfg.GasWanted,
		AccountNumber: acc.AccountNumber, SequenceNumber: acc.Sequence,
	}
	auto := cfg.GasFee == "" || cfg.GasFee == "auto"
	if cfg.GasWanted == 0 {
		// Simulate with the block ceiling for gas but a nominal fee: the
		// ante handler deducts the fee even in simulation, so pricing the
		// ceiling would refuse accounts that can afford the real fee. The
		// minimum-fee check only runs at CheckTx.
		cfg.GasWanted = 100_000_000
		if strings.HasPrefix(what, "add package ") {
			// A realm's init allocates its storage shards: deploys are larger.
			cfg.GasWanted = 500_000_000
		}
		cfg.GasFee = "1ugnot"
		tx, err := build(cfg)
		if err != nil {
			return notSent(err)
		}
		signed, err := c.gc.SignTx(*tx, acc.AccountNumber, acc.Sequence)
		if err != nil {
			return notSent(err)
		}
		res, err := c.gc.Simulate(signed)
		if err != nil {
			return notSent(err)
		}
		if res.IsErr() {
			return notSent(fmt.Errorf("chain: %s would fail: %s", what, res.Log))
		}
		cfg.GasWanted = res.GasUsed*13/10 + 100_000
		cfg.GasFee = c.cfg.GasFee
	}
	if auto {
		if cfg.GasFee, err = c.feeFor(cfg.GasWanted); err != nil {
			return notSent(err)
		}
	}
	if guard != nil {
		fee, err := std.ParseCoins(cfg.GasFee)
		if err != nil {
			return notSent(err)
		}
		if err := guard(cfg.GasWanted, fee.AmountOf("ugnot")); err != nil {
			return notSent(err)
		}
	}
	tx, err := build(cfg)
	if err != nil {
		return notSent(err)
	}
	signed, err := c.gc.SignTx(*tx, acc.AccountNumber, acc.Sequence)
	if err != nil {
		return notSent(err)
	}
	res, err := c.gc.BroadcastTxCommit(signed)
	if err != nil {
		return nil, err
	}
	if res.CheckTx.IsErr() {
		return nil, fmt.Errorf("chain: %s rejected: %s", what, res.CheckTx.Log)
	}
	if res.DeliverTx.IsErr() {
		return nil, fmt.Errorf("chain: %s failed: %s", what, res.DeliverTx.Log)
	}
	return &TxResult{Hash: hex.EncodeToString(res.Hash), Height: res.Height, GasUsed: res.DeliverTx.GasUsed}, nil
}

// AddPackage deploys files as the package at path.
func (c *Client) AddPackage(path string, files []*std.MemFile) (*TxResult, error) {
	addr, err := c.Address()
	if err != nil {
		return nil, err
	}
	msg := vm.NewMsgAddPackage(addr, path, files)
	return c.broadcast("add package "+path, func(cfg gnoclient.BaseTxCfg) (*std.Tx, error) {
		return gnoclient.NewAddPackageTx(cfg, msg)
	})
}

// Call invokes any crossing function on the configured pool path.
func (c *Client) Call(fn string, send std.Coins, args ...string) (*TxResult, error) {
	return c.call(fn, send, args...)
}

// Deposit queues a commitment with one note's worth of ugnot attached.
func (c *Client) Deposit(commitment fr.Element) (*TxResult, error) {
	d, err := c.Denomination()
	if err != nil {
		return nil, ErrNotBroadcast{err}
	}
	f, err := c.DepositFee()
	if err != nil {
		return nil, ErrNotBroadcast{err}
	}
	return c.payIn(d+f, "Deposit", b64(elemBytes(commitment)))
}

// payIn calls fn on the pool or vault with amount of its asset paid in:
// attached as coins for GNOT, or, for a GRC20 token, approved on the token
// realm in a first message of the same transaction (the realm pulls it
// through the allowance, all or nothing).
func (c *Client) payIn(amount int64, fn string, args ...string) (*TxResult, error) {
	return c.payInGuarded(amount, fn, nil, args...)
}

func (c *Client) payInGuarded(amount int64, fn string, guard Guard, args ...string) (*TxResult, error) {
	addr, err := c.Address()
	if err != nil {
		return nil, ErrNotBroadcast{err}
	}
	a, err := c.Asset()
	if err != nil {
		return nil, ErrNotBroadcast{err}
	}
	call := vm.MsgCall{Caller: addr, PkgPath: c.cfg.Pool, Func: fn, Args: args}
	msgs := []vm.MsgCall{call}
	if amount > 0 {
		if a.IsToken() {
			approve := vm.MsgCall{Caller: addr, PkgPath: TokenRealm(a.Key), Func: "Approve",
				Args: []string{gnolang.DerivePkgCryptoAddr(c.cfg.Pool).String(), strconv.FormatInt(amount, 10)}}
			msgs = []vm.MsgCall{approve, call}
		} else {
			msgs[0].Send = std.Coins{{Denom: "ugnot", Amount: amount}}
		}
	}
	return c.broadcastGuarded(fn, func(cfg gnoclient.BaseTxCfg) (*std.Tx, error) { return gnoclient.NewCallTx(cfg, msgs...) }, guard)
}

// TokenRealm is the realm a GRC20 registry key belongs to ("<path>.<slug>"
// or "<path>"): where users call Approve and Transfer.
func TokenRealm(key string) string {
	if i := strings.LastIndex(key, "."); i > strings.LastIndex(key, "/") {
		return key[:i]
	}
	return key
}

// Output is one entry of the vault's outputs log.
type Output = shielded.Output

// Outputs fetches the vault's outputs log from start onward.
func (c *Client) Outputs(start int) ([]Output, error) {
	var out []Output
	for {
		res, err := c.qeval(fmt.Sprintf("Outputs(%d, 512)", start+len(out)))
		if err != nil {
			return nil, err
		}
		page, err := parseString(res)
		if err != nil {
			return nil, err
		}
		if page == "" {
			return out, nil
		}
		for _, h := range strings.Split(page, ",") {
			raw, err := hex.DecodeString(h)
			if err != nil || len(raw) != 32+shielded.CipherSize {
				return nil, fmt.Errorf("chain: bad output entry")
			}
			var cm fr.Element
			if err := cm.SetBytesCanonical(raw[:32]); err != nil {
				return nil, err
			}
			out = append(out, Output{Commitment: cm, Cipher: raw[32:]})
		}
	}
}

// Nullifiers fetches the vault's spent-nullifier log from start onward.
func (c *Client) Nullifiers(start int) ([]fr.Element, error) {
	var out []fr.Element
	for {
		res, err := c.qeval(fmt.Sprintf("Nullifiers(%d, 512)", start+len(out)))
		if err != nil {
			return nil, err
		}
		page, err := parseString(res)
		if err != nil {
			return nil, err
		}
		if page == "" {
			return out, nil
		}
		raw, err := hex.DecodeString(page)
		if err != nil || len(raw)%32 != 0 {
			return nil, fmt.Errorf("chain: bad nullifier page")
		}
		for i := 0; i < len(raw); i += 32 {
			var e fr.Element
			if err := e.SetBytesCanonical(raw[i : i+32]); err != nil {
				return nil, err
			}
			out = append(out, e)
		}
	}
}

// TransactArgs are a vault transaction's public values and proof.
type TransactArgs = shielded.TransactArgs

func transactMsgArgs(a TransactArgs) []string {
	return []string{
		b64(a.Proof), b64(elemBytes(a.Root)), b64(elemBytes(a.AssocRoot)),
		b64(elemBytes(a.Nullifiers[0])), b64(elemBytes(a.Nullifiers[1])),
		b64(elemBytes(a.Outputs[0])), b64(elemBytes(a.Outputs[1])), b64(nonce32(a.DepositNonce)),
		strconv.FormatInt(a.ExtAmount, 10), strconv.FormatInt(a.Fee, 10),
		a.Recipient, a.Relayer, b64(a.Enc[0]), b64(a.Enc[1]),
	}
}

// nonce32 is a deposit nonce, or 32 zero bytes for non-deposits.
func nonce32(n []byte) []byte {
	if len(n) == 32 {
		return n
	}
	return make([]byte, 32)
}

// Transact submits a vault transaction from this client's key, attaching
// ExtAmount ugnot when it is a deposit.
func (c *Client) Transact(a TransactArgs, guard Guard) (*TxResult, error) {
	var in int64
	if a.ExtAmount > 0 {
		in = a.ExtAmount
	}
	return c.payInGuarded(in, "Transact", guard, transactMsgArgs(a)...)
}

// Ragequit submits the vault's Ragequit from this client's key, which must
// be the address that made the deposit: a public withdrawal of that
// deposit's notes back to it, approved by the provider or not.
func (c *Client) Ragequit(a TransactArgs, guard Guard) (*TxResult, error) {
	r := a.Ragequit
	if r == nil {
		return nil, fmt.Errorf("chain: not a ragequit transaction")
	}
	return c.payInGuarded(0, "Ragequit", guard,
		b64(elemBytes(r.Label)), b64(elemBytes(r.LabelRoot)), b64(r.LabelProof),
		b64(a.Proof), b64(elemBytes(a.Root)),
		b64(elemBytes(a.Nullifiers[0])), b64(elemBytes(a.Nullifiers[1])),
		b64(elemBytes(a.Outputs[0])), b64(elemBytes(a.Outputs[1])),
		strconv.FormatInt(a.ExtAmount, 10), b64(a.Enc[0]), b64(a.Enc[1]))
}

// Insert submits a batch insertion proof for the oldest queued commitments.
func (c *Client) Insert(newRoot fr.Element, proof []byte) (*TxResult, error) {
	return c.call("Insert", nil, b64(elemBytes(newRoot)), b64(proof))
}

// Pending returns the queued commitments, oldest first.
func (c *Client) Pending() ([]fr.Element, error) {
	out, err := c.qeval("Pending()")
	if err != nil {
		return nil, err
	}
	list, err := parseString(out)
	if err != nil || list == "" {
		return nil, err
	}
	var leaves []fr.Element
	for _, h := range strings.Split(list, ",") {
		e, err := hexElem(h)
		if err != nil {
			return nil, err
		}
		leaves = append(leaves, e)
	}
	return leaves, nil
}

// WithdrawArgs are the public values of a withdrawal plus its proof.
type WithdrawArgs struct {
	Proof         []byte
	Root          fr.Element
	NullifierHash fr.Element
	Recipient     string
	Relayer       string
	Fee           int64
	AssocRoot     fr.Element // equals Root when the pool has no provider
}

// Withdraw submits a withdrawal signed by this client's key.
func (c *Client) Withdraw(a WithdrawArgs) (*TxResult, error) { return c.WithdrawGuarded(a, nil) }

// WithdrawGuarded is Withdraw with a Guard run after simulation.
func (c *Client) WithdrawGuarded(a WithdrawArgs, guard Guard) (*TxResult, error) {
	return c.WithdrawBatchGuarded([]WithdrawArgs{a}, guard)
}

// WithdrawBatchGuarded submits several withdrawals as one transaction, one
// Withdraw call each. A transaction is atomic: if any withdrawal fails,
// none happens. The Guard sees the gas and fee of the whole transaction.
func (c *Client) WithdrawBatchGuarded(as []WithdrawArgs, guard Guard) (*TxResult, error) {
	if len(as) == 0 {
		return nil, ErrNotBroadcast{errors.New("chain: empty withdrawal batch")}
	}
	addr, err := c.Address()
	if err != nil {
		return nil, err
	}
	msgs := make([]vm.MsgCall, len(as))
	for i, a := range as {
		msgs[i] = vm.MsgCall{Caller: addr, PkgPath: c.cfg.Pool, Func: "Withdraw", Args: []string{
			b64(a.Proof), b64(elemBytes(a.Root)), b64(elemBytes(a.AssocRoot)), b64(elemBytes(a.NullifierHash)),
			a.Recipient, a.Relayer, strconv.FormatInt(a.Fee, 10),
		}}
	}
	what := "Withdraw"
	if len(as) > 1 {
		what = fmt.Sprintf("batch of %d withdrawals", len(as))
	}
	return c.broadcastGuarded(what, func(cfg gnoclient.BaseTxCfg) (*std.Tx, error) { return gnoclient.NewCallTx(cfg, msgs...) }, guard)
}

// FindLeaf returns the index of a commitment in t, if present.
func FindLeaf(t *merkle.Tree, cm fr.Element) (uint64, bool) {
	for i := uint64(0); i < t.NextIndex(); i++ {
		if t.Leaf(i) == cm {
			return i, true
		}
	}
	return 0, false
}

// feeFor prices gasWanted at the chain's last gas price plus 10%, as
// gnokey does. A chain that reports no price gets a 1ugnot fee.
func (c *Client) feeFor(gasWanted int64) (string, error) {
	qres, err := c.gc.RPCClient.ABCIQuery(context.Background(), "auth/gasprice", nil)
	if err != nil {
		return "", fmt.Errorf("chain: query gas price: %w", err)
	}
	var gp std.GasPrice
	if err := amino.UnmarshalJSON(qres.Response.Data, &gp); err != nil {
		return "", fmt.Errorf("chain: decode gas price: %w", err)
	}
	if gp.Gas == 0 || gp.Price.Amount == 0 {
		return "1ugnot", nil
	}
	fee := (gasWanted/gp.Gas + 1) * gp.Price.Amount
	fee += fee / 10
	return fmt.Sprintf("%d%s", fee, gp.Price.Denom), nil
}

// FeeEstimate prices gas units at the chain's current gas price (+10%).
func (c *Client) FeeEstimate(gas int64) (int64, error) {
	fee, err := c.feeFor(gas)
	if err != nil {
		return 0, err
	}
	coins, err := std.ParseCoins(fee)
	if err != nil {
		return 0, err
	}
	return coins.AmountOf("ugnot"), nil
}

// GasPrice returns the chain's last gas price as "<amount><denom>/<gas>".
func (c *Client) GasPrice() (string, error) {
	qres, err := c.gc.RPCClient.ABCIQuery(context.Background(), "auth/gasprice", nil)
	if err != nil {
		return "", err
	}
	var gp std.GasPrice
	if err := amino.UnmarshalJSON(qres.Response.Data, &gp); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d%s per %d gas", gp.Price.Amount, gp.Price.Denom, gp.Gas), nil
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func elemBytes(e fr.Element) []byte { b := e.Bytes(); return b[:] }

// ElemHex hex-encodes a field element as 32 big-endian bytes.
func ElemHex(e fr.Element) string { return hex.EncodeToString(elemBytes(e)) }

func hexElem(h string) (fr.Element, error) {
	var e fr.Element
	bz, err := hex.DecodeString(h)
	if err != nil || len(bz) != 32 {
		return e, fmt.Errorf("chain: %q is not 32 hex-encoded bytes", h)
	}
	if err := e.SetBytesCanonical(bz); err != nil {
		return e, fmt.Errorf("chain: %q is not a canonical field element", h)
	}
	return e, nil
}

// ParseElemHex is the inverse of ElemHex.
func ParseElemHex(h string) (fr.Element, error) { return hexElem(h) }

// Ping checks the node answers and still serves the configured chain.
func (c *Client) Ping() error {
	st, err := c.gc.RPCClient.Status(context.Background(), nil)
	if err != nil {
		return fmt.Errorf("chain: cannot reach %s: %w", c.cfg.RPC, err)
	}
	if got := st.NodeInfo.Network; c.cfg.ChainID != "" && got != c.cfg.ChainID {
		return fmt.Errorf("chain: node serves chain %q, not %q", got, c.cfg.ChainID)
	}
	return nil
}

// AccountBalance returns an address's ugnot balance.
func (c *Client) AccountBalance(addr string) (int64, error) {
	qres, err := c.gc.RPCClient.ABCIQuery(context.Background(), "bank/balances/"+addr, nil)
	if err != nil {
		return 0, fmt.Errorf("chain: query balance: %w", err)
	}
	if qres.Response.Error != nil {
		return 0, fmt.Errorf("chain: query balance: %v", qres.Response.Error)
	}
	var s string
	if err := amino.UnmarshalJSON(qres.Response.Data, &s); err != nil {
		return 0, fmt.Errorf("chain: decode balance: %w", err)
	}
	if s == "" {
		return 0, nil
	}
	coins, err := std.ParseCoins(s)
	if err != nil {
		return 0, fmt.Errorf("chain: decode balance %q: %w", s, err)
	}
	return coins.AmountOf("ugnot"), nil
}

// GRC20Registry is the realm that maps token keys to GRC20 tokens.
const GRC20Registry = "gno.land/r/nt/grc20reg/v0"

// TokenInfo reads a registered GRC20 token's symbol and decimals.
func (c *Client) TokenInfo(key string) (symbol string, decimals int, err error) {
	out, _, err := c.gc.QEval(GRC20Registry, fmt.Sprintf("MustGet(%q).GetSymbol()", key))
	if err != nil {
		return "", 0, fmt.Errorf("chain: token %s: %w", key, err)
	}
	if symbol, err = parseString(out); err != nil {
		return "", 0, err
	}
	out, _, err = c.gc.QEval(GRC20Registry, fmt.Sprintf("MustGet(%q).GetDecimals()", key))
	if err != nil {
		return "", 0, fmt.Errorf("chain: token %s: %w", key, err)
	}
	d, err := parseInt(out, "int")
	if err != nil {
		return "", 0, err
	}
	return symbol, int(d), nil
}

// TokenBalance reads an address's balance of a registered GRC20 token.
func (c *Client) TokenBalance(key, addr string) (int64, error) {
	out, _, err := c.gc.QEval(GRC20Registry, fmt.Sprintf("MustGet(%q).BalanceOf(address(%q))", key, addr))
	if err != nil {
		return 0, fmt.Errorf("chain: token %s balance: %w", key, err)
	}
	return parseInt(out, "int64")
}

func parseInt(out, typ string) (int64, error) {
	v, err := parseScalar(out, typ)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("chain: bad %s %q", typ, v)
	}
	return n, nil
}

// AssetInfo describes what a pool or vault holds.
type AssetInfo struct {
	Key      string // "ugnot", or a GRC20 registry key
	Symbol   string // GNOT, FOO, ...
	Decimals int
}

// IsToken reports whether the realm holds a GRC20 token rather than GNOT.
func (a AssetInfo) IsToken() bool { return a.Key != "ugnot" }

// Asset returns what the realm holds (queried once).
func (c *Client) Asset() (AssetInfo, error) {
	if c.asset.Key != "" {
		return c.asset, nil
	}
	out, err := c.qeval("Asset()")
	if err != nil {
		return AssetInfo{}, err
	}
	key, err := parseString(out)
	if err != nil {
		return AssetInfo{}, err
	}
	a := AssetInfo{Key: key, Symbol: "GNOT", Decimals: 6}
	if a.IsToken() {
		if a.Symbol, a.Decimals, err = c.TokenInfo(key); err != nil {
			return AssetInfo{}, err
		}
	}
	c.asset = a
	return a, nil
}

// Call is one realm call in a multi-message transaction.
type Call struct {
	Path, Func string
	Send       std.Coins
	Args       []string
}

// CallMany sends several calls as one transaction: all land, or none.
func (c *Client) CallMany(calls []Call) (*TxResult, error) {
	addr, err := c.Address()
	if err != nil {
		return nil, err
	}
	msgs := make([]vm.MsgCall, len(calls))
	names := make([]string, len(calls))
	for i, k := range calls {
		msgs[i] = vm.MsgCall{Caller: addr, Send: k.Send, PkgPath: k.Path, Func: k.Func, Args: k.Args}
		names[i] = k.Func
	}
	return c.broadcast(strings.Join(names, "+"), func(cfg gnoclient.BaseTxCfg) (*std.Tx, error) { return gnoclient.NewCallTx(cfg, msgs...) })
}

// ProtocolFee returns the realm's protocol fee on withdrawals in basis
// points, and its treasury (0 and "" when it has none).
func (c *Client) ProtocolFee() (int64, string, error) {
	out, err := c.qeval("ProtocolFee()")
	if err != nil {
		return 0, "", err
	}
	bps, err := parseInt(out, "int64")
	if err != nil {
		return 0, "", err
	}
	if bps == 0 {
		return 0, "", nil
	}
	out, err = c.qeval("TreasuryAddress()")
	if err != nil {
		return 0, "", err
	}
	t, err := parseString(out)
	return bps, t, err
}

// Swap submits a private swap to an adapter realm (realm/r/speakeasytest/swap):
// w is the owner's withdrawal to the adapter (with its call data), d the
// deposit that re-shields minOut in the other vault.
func (c *Client) Swap(adapterPath, dir string, w, d TransactArgs, minOut int64, surplusTo string, guard Guard) (*TxResult, error) {
	addr, err := c.Address()
	if err != nil {
		return nil, ErrNotBroadcast{err}
	}
	args := []string{dir,
		b64(w.Proof), b64(elemBytes(w.Root)), b64(elemBytes(w.AssocRoot)),
		b64(elemBytes(w.Nullifiers[0])), b64(elemBytes(w.Nullifiers[1])),
		b64(elemBytes(w.Outputs[0])), b64(elemBytes(w.Outputs[1])),
		strconv.FormatInt(w.ExtAmount, 10), strconv.FormatInt(w.Fee, 10), w.Relayer, b64(w.Enc[0]), b64(w.Enc[1]),
		b64(d.Proof), b64(elemBytes(d.Root)), b64(elemBytes(d.AssocRoot)),
		b64(elemBytes(d.Nullifiers[0])), b64(elemBytes(d.Nullifiers[1])),
		b64(elemBytes(d.Outputs[0])), b64(elemBytes(d.Outputs[1])), b64(nonce32(d.DepositNonce)),
		b64(d.Enc[0]), b64(d.Enc[1]),
		strconv.FormatInt(minOut, 10), surplusTo,
	}
	msg := vm.MsgCall{Caller: addr, PkgPath: adapterPath, Func: "Swap", Args: args}
	return c.broadcastGuarded("Swap", func(cfg gnoclient.BaseTxCfg) (*std.Tx, error) { return gnoclient.NewCallTx(cfg, msg) }, guard)
}

// SignerAddress is the g1 address of the key this client signs with.
func (c *Client) SignerAddress() (string, error) {
	a, err := c.Address()
	if err != nil {
		return "", err
	}
	return a.String(), nil
}

// RealmAddress is the g1 address of the realm at path.
func RealmAddress(path string) string { return gnolang.DerivePkgCryptoAddr(path).String() }

// QEvalInt evaluates an int64 expression on any realm (e.g. an AMM quote).
func (c *Client) QEvalInt(path, expr string) (int64, error) {
	out, _, err := c.gc.QEval(path, expr)
	if err != nil {
		return 0, err
	}
	return parseInt(out, "int64")
}
