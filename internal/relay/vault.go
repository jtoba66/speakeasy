package relay

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/gnolang/gno/tm2/pkg/crypto"

	"github.com/speakeasy-gno/speakeasy/internal/adapter"
	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// VaultPool is what the vault relayer needs from the chain.
type VaultPool interface {
	IsKnownRoot(fr.Element) (bool, error)
	IsSpentDirect(fr.Element) (bool, error)
	IsSpent(fr.Element) (bool, error)
	Transact(chain.TransactArgs, chain.Guard) (*chain.TxResult, error)
	FeeEstimate(gas int64) (int64, error)
	LabelMode() (bool, error)
	ProtocolFee() (int64, string, error)
	Swap(adapterPath, dir string, w, d chain.TransactArgs, minOut int64, surplusTo string, guard chain.Guard) (*chain.TxResult, error)
}

// VaultRequest is the body of POST /v1/vault/transact: a private transfer
// (ext_amount 0) or withdrawal (ext_amount < 0). Deposits are sent by the
// depositor's own wallet, never through a relayer.
type VaultRequest struct {
	Proof      string    `json:"proof"`
	Root       string    `json:"root"`
	Nullifiers [2]string `json:"nullifiers"`
	Outputs    [2]string `json:"outputs"`
	ExtAmount  int64     `json:"ext_amount"`
	Fee        int64     `json:"fee"`
	Recipient  string    `json:"recipient"`
	Enc        [2]string `json:"enc"` // base64, shielded.CipherSize bytes each
	// AssocRoot is the association set a withdrawal proves against (hex),
	// while the vault's provider is active; empty means none.
	AssocRoot string `json:"assoc_root,omitempty"`
}

// Vault transactions measured on gnodev: ~15M gas, and ~700 bytes of
// storage (two hex nullifiers and their log entries, two queued outputs,
// two outputs-log entries with 160-byte proved ciphertexts).
const (
	vaultGas     = 18_000_000
	vaultStorage = 760 * 100
	// A private swap is two vault transactions plus an AMM trade in one
	// transaction (spend, swap, re-shield deposit).
	swapGas     = 50_000_000
	swapStorage = 2 * vaultStorage
)

// VaultServer relays vault transactions. It shares the submission lock with
// the pool server when both use one key.
type VaultServer struct {
	Client  VaultPool
	Info    Info
	MinFee  int64 // fixed fee (token base units for a token vault); 0 prices from gas
	Pricing TokenPricing
	// Adapters are the adapter realms (path -> address) this relayer submits
	// private swaps to (POST /v1/vault/swap).
	Adapters map[string]string
	// FeeBps is the relayer's share of a withdrawal, in basis points of the
	// amount leaving (Info.FeeBps; private transfers and merges pay none,
	// their amounts are hidden).
	FeeBps int64
	VK     groth16.VerifyingKey
	Limit  *Server // rate limiting and submission lock shared with the pool server

	quoteMu sync.Mutex
	quoteAt time.Time
	quote   vaultQuote
}

// vaultQuote is what the vault server reads from the chain, re-read at
// most every few seconds so neither the info endpoint nor requests that
// have not yet passed proof verification can flood the node.
type vaultQuote struct {
	fee, swap int64 // fees quoted (grossed up for the protocol fee); swap is 0 without adapters
	pbps      int64 // the vault's protocol fee, which it also takes from relayer fees
	labelMode bool
}

func (s *VaultServer) cachedQuote() (vaultQuote, error) {
	s.quoteMu.Lock()
	defer s.quoteMu.Unlock()
	if time.Since(s.quoteAt) < 5*time.Second {
		return s.quote, nil
	}
	var q vaultQuote
	var err error
	if q.pbps, _, err = s.Client.ProtocolFee(); err != nil {
		return q, err
	}
	if q.labelMode, err = s.Client.LabelMode(); err != nil {
		return q, err
	}
	f, err := s.fee()
	if err != nil {
		return q, err
	}
	q.fee = GrossUp(f, q.pbps)
	if len(s.Adapters) > 0 {
		if f, err = s.swapFee(); err != nil {
			return q, err
		}
		q.swap = GrossUp(f, q.pbps)
	}
	s.quote, s.quoteAt = q, time.Now()
	return q, nil
}

// fee is what a vault transaction must leave the relayer after the
// protocol fee: MinFee, or an estimate from gas price.
func (s *VaultServer) fee() (int64, error) {
	if s.MinFee > 0 {
		return s.MinFee, nil
	}
	g, err := s.Client.FeeEstimate(vaultGas)
	if err != nil {
		return 0, err
	}
	f := s.Pricing.fromUgnot(g*3/2 + vaultStorage*11/10)
	if f <= 0 {
		return 0, errors.New("token vault: set a fixed -fee or a -token-rate")
	}
	return f, nil
}

// Register mounts the vault routes on mux.
func (s *VaultServer) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/vault/info", func(w http.ResponseWriter, r *http.Request) {
		if s.Limit != nil && !s.Limit.allow(r) {
			fail(w, http.StatusTooManyRequests, "too many requests; try again in a minute")
			return
		}
		info := s.Info
		q, err := s.cachedQuote()
		if err != nil {
			log.Printf("relay: cannot price vault fee: %v", err)
			fail(w, http.StatusServiceUnavailable, "cannot price fee")
			return
		}
		info.Fee, info.ProtocolFeeBps = q.fee, q.pbps
		info.FeeBps = s.FeeBps
		if len(s.Adapters) > 0 {
			info.SwapFee = q.swap
			for p := range s.Adapters {
				info.Adapters = append(info.Adapters, p)
			}
			sort.Strings(info.Adapters)
		}
		writeJSON(w, http.StatusOK, info)
	})
	mux.HandleFunc("POST /v1/vault/transact", s.transact)
	mux.HandleFunc("POST /v1/vault/swap", s.swap)
}

func (s *VaultServer) transact(w http.ResponseWriter, r *http.Request) {
	if s.Limit != nil && !s.Limit.allow(r) {
		fail(w, http.StatusTooManyRequests, "too many requests; try again in a minute")
		return
	}
	var req VaultRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "malformed request")
		return
	}
	args, err := s.validate(req)
	if err != nil {
		failCheck(w, err)
		return
	}
	guard := s.guard(req.Fee, vaultStorage)
	release, err := reserve(args.Nullifiers[0], args.Nullifiers[1])
	if err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	defer release()
	res, err := s.submitChecked(r, w, args, func() (*chain.TxResult, error) { return s.Client.Transact(args, guard) })
	if err != nil {
		failSubmit(w, "vault", err)
		return
	}
	if res == nil {
		return // refused by the chain checks
	}
	log.Printf("relay: vault tx=%s fee=%d gas=%d", res.Hash, req.Fee, res.GasUsed)
	submitted("vault", 1, req.Fee, res.GasUsed)
	writeJSON(w, http.StatusOK, Response{TxHash: res.Hash, Height: res.Height, GasUsed: res.GasUsed})
}

// guard refuses, after simulation, to broadcast when what the fee leaves
// the relayer after the protocol fee no longer pays for gas and storage.
func (s *VaultServer) guard(fee, storage int64) chain.Guard {
	return func(gasWanted, gasFee int64) error {
		q, err := s.cachedQuote()
		if err != nil {
			return errUpstream{err}
		}
		if net := NetOf(fee, q.pbps); !s.Pricing.covers(net, gasFee+storage) {
			return fmt.Errorf("fee %d (%d after the protocol fee) no longer covers gas (%d ugnot); request a new quote", fee, net, gasFee+storage)
		}
		return nil
	}
}

// submitChecked submits run after the chain checks on a's notes: at once,
// or with mixing inside the round, after refusing notes the local copy of
// the nullifier log already shows spent. It answers a failed check itself
// and returns nil, nil.
func (s *VaultServer) submitChecked(r *http.Request, w http.ResponseWriter, a chain.TransactArgs, run func() (*chain.TxResult, error)) (*chain.TxResult, error) {
	check := func() error { return s.chainChecks(a) }
	if !mixing() {
		if err := check(); err != nil {
			failCheck(w, err)
			return nil, nil
		}
		check = func() error { return nil }
	} else if err := localSpent(s.Client, a.Nullifiers[0], a.Nullifiers[1]); err != nil {
		failCheck(w, err)
		return nil, nil
	}
	client := ""
	if s.Limit != nil {
		client = s.Limit.clientKey(r)
	}
	return submit(client, func() (*chain.TxResult, error) {
		if err := check(); err != nil {
			return nil, err
		}
		return run()
	})
}

func (s *VaultServer) validate(req VaultRequest) (chain.TransactArgs, error) {
	return s.validateCall(req, nil)
}

// validateCall checks a request whose proof also commits to call data
// (a withdrawal to an adapter).
func (s *VaultServer) validateCall(req VaultRequest, call []byte) (chain.TransactArgs, error) {
	var a chain.TransactArgs
	q, err := s.cachedQuote()
	if err != nil {
		return a, errUpstream{err}
	}
	min := NetOf(q.fee, q.pbps)
	if call != nil {
		min = NetOf(q.swap, q.pbps)
	}
	share := int64(0)
	if req.ExtAmount < 0 {
		share = PctOf(-req.ExtAmount, s.FeeBps)
	}
	if err := s.checkFee(req.Fee, min, share, q.pbps, call != nil); err != nil {
		return a, err
	}
	if req.ExtAmount > 0 {
		return a, errors.New("deposits are not relayed; send them from your own wallet")
	}
	if req.ExtAmount < 0 {
		if _, err := crypto.AddressFromBech32(req.Recipient); err != nil {
			return a, errors.New("invalid recipient address")
		}
	} else if req.Recipient != "" {
		return a, errors.New("a private transfer has no recipient address")
	}
	proof, err := base64.StdEncoding.DecodeString(req.Proof)
	if err != nil || len(proof) != 256 {
		return a, errors.New("proof must be 256 bytes, base64")
	}
	if a.Root, err = chain.ParseElemHex(req.Root); err != nil {
		return a, err
	}
	for i := 0; i < 2; i++ {
		if a.Nullifiers[i], err = chain.ParseElemHex(req.Nullifiers[i]); err != nil {
			return a, err
		}
		if a.Outputs[i], err = chain.ParseElemHex(req.Outputs[i]); err != nil {
			return a, err
		}
		if a.Enc[i], err = base64.StdEncoding.DecodeString(req.Enc[i]); err != nil || len(a.Enc[i]) != shielded.CipherSize {
			return a, fmt.Errorf("encrypted output %d must be %d bytes, base64", i, shielded.CipherSize)
		}
	}
	if a.Nullifiers[0] == a.Nullifiers[1] {
		return a, errors.New("duplicate nullifier")
	}
	if req.AssocRoot != "" {
		if a.AssocRoot, err = chain.ParseElemHex(req.AssocRoot); err != nil {
			return a, err
		}
	}
	mode := q.labelMode
	ext := shielded.ExtData{Vault: chain.RealmAddress(s.Info.Pool), ChainID: s.Info.ChainID, Recipient: req.Recipient, Relayer: s.Info.Address, ExtAmount: req.ExtAmount, Fee: req.Fee, Enc: a.Enc, Call: call}
	if err := ext.Validate(); err != nil {
		return a, err
	}
	if s.VK == nil {
		return a, errors.New("relayer misconfigured: no verifying key")
	}
	pub := zk.TransactPublic{
		Root: a.Root, PublicAmount: ext.PublicAmount(), ExtDataHash: ext.Hash(),
		InNullifier: a.Nullifiers, OutCommitment: a.Outputs,
		LabelMode: mode, AssocRoot: a.AssocRoot,
	}
	for i := range a.Enc {
		// The outputs' encryptions are proof inputs too (the circuit proves
		// them), so they must be canonical field elements.
		if pub.OutCipher[i], err = shielded.ParseCipher(a.Enc[i]); err != nil {
			return a, fmt.Errorf("encrypted output %d: %v", i, err)
		}
	}
	if err := zk.VerifyTransact(s.VK, proof, pub); err != nil {
		return a, errors.New("invalid proof for this relayer, amount and fee")
	}
	a.Proof, a.ExtAmount, a.Fee, a.Recipient, a.Relayer, a.Call = proof, req.ExtAmount, req.Fee, req.Recipient, s.Info.Address, call
	return a, nil
}

// checkFee checks a fee against the gas part min (which may lag the
// current price by 1/6) plus the share, both as what the relayer must keep
// after the protocol fee.
func (s *VaultServer) checkFee(fee, min, share, pbps int64, swap bool) error {
	if fee >= GrossUp(min*5/6+share, pbps) {
		return nil
	}
	what, of := "fee", "the withdrawal"
	if swap {
		what, of = "a private swap's fee", "the amount"
	}
	return fmt.Errorf("%s must be at least %d (%d plus %d.%02d%% of %s, and the protocol fee on both)", what, GrossUp(min+share, pbps), GrossUp(min, pbps), s.FeeBps/100, s.FeeBps%100, of)
}

// chainChecks asks the node whether the root is current and the notes
// unspent (at submission time when mixing, see Server.chainChecks).
func (s *VaultServer) chainChecks(a chain.TransactArgs) error {
	ok, err := s.Client.IsKnownRoot(a.Root)
	if err != nil {
		return errUpstream{err}
	}
	if !ok {
		return errRejected{"root unknown or expired; resync and prove again"}
	}
	for _, nf := range a.Nullifiers {
		spent, err := s.Client.IsSpentDirect(nf)
		if err != nil {
			return errUpstream{err}
		}
		if spent {
			return errRejected{"note already spent"}
		}
	}
	return nil
}

// VaultHTTPClient talks to a relayer's vault endpoints.
type VaultHTTPClient struct{ HTTPClient }

// Info fetches the relayer's vault address and fee.
func (c *VaultHTTPClient) Info() (Info, error) {
	var info Info
	resp, err := c.hc().Get(c.URL + "/v1/vault/info")
	if err != nil {
		return info, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return info, &HTTPError{Status: resp.StatusCode, Msg: fmt.Sprintf("vault info: HTTP %d", resp.StatusCode)}
	}
	return info, json.NewDecoder(resp.Body).Decode(&info)
}

// Transact submits a vault request.
func (c *VaultHTTPClient) Transact(req VaultRequest) (Response, error) {
	return c.post("/v1/vault/transact", req)
}

// Swap submits a private swap through the relayer.
func (c *VaultHTTPClient) Swap(req SwapRequest) (Response, error) {
	return c.post("/v1/vault/swap", req)
}

// VaultRequestOf renders transaction args as a relay request.
func VaultRequestOf(a chain.TransactArgs) VaultRequest {
	r := VaultRequest{
		Proof: base64.StdEncoding.EncodeToString(a.Proof), Root: chain.ElemHex(a.Root),
		Nullifiers: [2]string{chain.ElemHex(a.Nullifiers[0]), chain.ElemHex(a.Nullifiers[1])},
		Outputs:    [2]string{chain.ElemHex(a.Outputs[0]), chain.ElemHex(a.Outputs[1])},
		ExtAmount:  a.ExtAmount, Fee: a.Fee, Recipient: a.Recipient,
		Enc: [2]string{base64.StdEncoding.EncodeToString(a.Enc[0]), base64.StdEncoding.EncodeToString(a.Enc[1])},
	}
	var zero fr.Element
	if a.AssocRoot != zero {
		r.AssocRoot = chain.ElemHex(a.AssocRoot)
	}
	return r
}

// SwapDepositOf renders a deposit as the re-shield half of a swap request.
func SwapDepositOf(d chain.TransactArgs) SwapDepositIn {
	r := SwapDepositIn{
		Proof: base64.StdEncoding.EncodeToString(d.Proof), Root: chain.ElemHex(d.Root),
		Nullifiers: [2]string{chain.ElemHex(d.Nullifiers[0]), chain.ElemHex(d.Nullifiers[1])},
		Outputs:    [2]string{chain.ElemHex(d.Outputs[0]), chain.ElemHex(d.Outputs[1])},
		Nonce:      hex.EncodeToString(d.DepositNonce),
		Enc:        [2]string{base64.StdEncoding.EncodeToString(d.Enc[0]), base64.StdEncoding.EncodeToString(d.Enc[1])},
	}
	var zero fr.Element
	if d.AssocRoot != zero {
		r.AssocRoot = chain.ElemHex(d.AssocRoot)
	}
	return r
}

// swapDir is the only swap direction this vault can pay for: out of its
// own asset.
func (s *VaultServer) swapDir() string {
	if s.Info.Asset != "" && s.Info.Asset != "ugnot" {
		return adapter.TokenToGnot
	}
	return adapter.GnotToToken
}

// swapFee is the gas fee for a private swap (MinFee scaled up for the
// larger transaction when the fee is fixed).
func (s *VaultServer) swapFee() (int64, error) {
	if s.MinFee > 0 {
		return s.MinFee * 3, nil
	}
	g, err := s.Client.FeeEstimate(swapGas)
	if err != nil {
		return 0, err
	}
	f := s.Pricing.fromUgnot(g*3/2 + swapStorage*11/10)
	if f <= 0 {
		return 0, errors.New("token vault: set a fixed -fee or a -token-rate")
	}
	return f, nil
}

// SwapRequest is the body of POST /v1/vault/swap: the owner's withdrawal
// to an adapter (Withdraw, whose proof commits to the call data), the
// deposit that re-shields MinOut in the other vault (Deposit), and where
// surplus goes. Everything is bound by the withdrawal proof; the relayer
// can only submit it.
type SwapRequest struct {
	Adapter   string        `json:"adapter"`
	Dir       string        `json:"dir"`
	MinOut    int64         `json:"min_out"`
	SurplusTo string        `json:"surplus_to"`
	Withdraw  VaultRequest  `json:"withdraw"`
	Deposit   SwapDepositIn `json:"deposit"`
}

// SwapDepositIn is a deposit transaction in request form (hex elements,
// base64 bytes).
type SwapDepositIn struct {
	Proof      string    `json:"proof"`
	Root       string    `json:"root"`
	AssocRoot  string    `json:"assoc_root,omitempty"`
	Nullifiers [2]string `json:"nullifiers"`
	Outputs    [2]string `json:"outputs"`
	Nonce      string    `json:"nonce"` // hex, 32 bytes
	Enc        [2]string `json:"enc"`
}

func (d SwapDepositIn) args(minOut int64) (chain.TransactArgs, error) {
	var a chain.TransactArgs
	var err error
	if a.Proof, err = base64.StdEncoding.DecodeString(d.Proof); err != nil || len(a.Proof) != 256 {
		return a, errors.New("deposit proof must be 256 bytes, base64")
	}
	if a.Root, err = chain.ParseElemHex(d.Root); err != nil {
		return a, err
	}
	if d.AssocRoot != "" {
		if a.AssocRoot, err = chain.ParseElemHex(d.AssocRoot); err != nil {
			return a, err
		}
	}
	for i := 0; i < 2; i++ {
		if a.Nullifiers[i], err = chain.ParseElemHex(d.Nullifiers[i]); err != nil {
			return a, err
		}
		if a.Outputs[i], err = chain.ParseElemHex(d.Outputs[i]); err != nil {
			return a, err
		}
		if a.Enc[i], err = base64.StdEncoding.DecodeString(d.Enc[i]); err != nil || len(a.Enc[i]) != shielded.CipherSize {
			return a, errors.New("deposit ciphertexts must be base64")
		}
	}
	if a.DepositNonce, err = hex.DecodeString(d.Nonce); err != nil || len(a.DepositNonce) != 32 {
		return a, errors.New("deposit nonce must be 32 bytes, hex")
	}
	a.ExtAmount = minOut
	return a, nil
}

func (s *VaultServer) swap(w http.ResponseWriter, r *http.Request) {
	if s.Limit != nil && !s.Limit.allow(r) {
		fail(w, http.StatusTooManyRequests, "too many requests; try again in a minute")
		return
	}
	var req SwapRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "malformed request")
		return
	}
	addr, ok := s.Adapters[req.Adapter]
	if !ok {
		fail(w, http.StatusBadRequest, "this relayer does not submit to that adapter")
		return
	}
	if req.Withdraw.Recipient != addr || req.Withdraw.ExtAmount >= 0 {
		fail(w, http.StatusBadRequest, "the withdrawal must pay the adapter")
		return
	}
	if _, err := crypto.AddressFromBech32(req.SurplusTo); err != nil {
		fail(w, http.StatusBadRequest, "invalid surplus address")
		return
	}
	// The withdrawal leaves this vault, so the swap must start from its asset.
	if want := s.swapDir(); req.Dir != want {
		fail(w, http.StatusBadRequest, fmt.Sprintf("this vault swaps in direction %q", want))
		return
	}
	d, err := req.Deposit.args(req.MinOut)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	call, err := adapter.SwapCall(req.Dir, req.MinOut, req.SurplusTo, d)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	wa, err := s.validateCall(req.Withdraw, call)
	if err != nil {
		failCheck(w, err)
		return
	}
	guard := s.guard(req.Withdraw.Fee, swapStorage)
	release, err := reserve(wa.Nullifiers[0], wa.Nullifiers[1])
	if err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	defer release()
	res, err := s.submitChecked(r, w, wa, func() (*chain.TxResult, error) {
		return s.Client.Swap(req.Adapter, req.Dir, wa, d, req.MinOut, req.SurplusTo, guard)
	})
	if err != nil {
		failSubmit(w, "swap", err)
		return
	}
	if res == nil {
		return
	}
	log.Printf("relay: private swap tx=%s fee=%d gas=%d", res.Hash, req.Withdraw.Fee, res.GasUsed)
	submitted("swap", 1, req.Withdraw.Fee, res.GasUsed)
	writeJSON(w, http.StatusOK, Response{TxHash: res.Hash, Height: res.Height, GasUsed: res.GasUsed})
}
