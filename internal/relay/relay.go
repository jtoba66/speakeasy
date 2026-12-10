// Package relay implements the relayer: an HTTP service that submits
// private transfers and withdrawals from its own funded key, is paid a fee
// out of the proof, and inserts queued notes into the tree. The recipient
// never needs gas from an account linked to the depositor.
//
// The relayer cannot steal or redirect funds: the proof binds recipient,
// relayer address and fee. It can only refuse service.
package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/gnolang/gno/tm2/pkg/crypto"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// Info is served at GET /v1/info. Clients need Address and Fee before
// proving, since both are bound into the proof.
type Info struct {
	Address string `json:"address"`
	Fee     int64  `json:"fee"`
	Pool    string `json:"pool"`
	ChainID string `json:"chain_id"`
	// Denomination is the pool's note size, in the asset's base unit.
	Denomination int64 `json:"denomination"`
	// Asset is what the realm holds and fees are paid in: empty or "ugnot"
	// for GNOT, else a GRC20 registry key (Symbol and Decimals describe it).
	Asset string `json:"asset,omitempty"`
	// FeeBps (vault) is the relayer's share of a withdrawal on top of Fee,
	// in basis points of the amount withdrawn: a withdrawal of x pays
	// Fee + x*FeeBps/10000. Pool fees already include the share.
	FeeBps int64 `json:"fee_bps,omitempty"`
	// SwapFee (vault) is the gas fee for a private swap through one of
	// Adapters (POST /v1/vault/swap), plus FeeBps of the amount swapped.
	SwapFee  int64    `json:"swap_fee,omitempty"`
	Adapters []string `json:"adapters,omitempty"`
	// ProtocolFeeBps is the realm's own fee on withdrawals, paid to its
	// treasury (from the chain; shown for information).
	ProtocolFeeBps int64  `json:"protocol_fee_bps,omitempty"`
	Symbol         string `json:"symbol,omitempty"`
	Decimals       int    `json:"decimals,omitempty"`
	// Onion is the relayer's onion address (http://….onion), when it runs one.
	Onion string `json:"onion,omitempty"`
	// BatchFee is the fee per withdrawal sent together in one batch
	// (POST /v1/withdraw/batch), up to MaxBatch at a time.
	BatchFee int64 `json:"batch_fee,omitempty"`
	MaxBatch int   `json:"max_batch,omitempty"`
}

// BatchRequest is the body of POST /v1/withdraw/batch: withdrawals that
// land in one transaction, all or none. Each is proved for this relayer
// with Info.BatchFee (or more) as its fee.
type BatchRequest struct {
	Withdrawals []Request `json:"withdrawals"`
}

// MaxBatch bounds one batch: 8 withdrawals are ~100M gas, well inside a
// block, and the request stays small.
const MaxBatch = 8

// Request is the body of POST /v1/withdraw.
type Request struct {
	Proof         string `json:"proof"`          // base64, 256 bytes
	Root          string `json:"root"`           // hex
	NullifierHash string `json:"nullifier_hash"` // hex
	Recipient     string `json:"recipient"`      // bech32
	Fee           int64  `json:"fee"`
	// AssocRoot is the association set proved against (hex); empty means
	// the pool tree itself, as in pools without a provider.
	AssocRoot string `json:"assoc_root,omitempty"`
}

// Response is returned on success.
type Response struct {
	TxHash  string `json:"tx_hash"`
	Height  int64  `json:"height"`
	GasUsed int64  `json:"gas_used"`
}

// Pool is what the relayer needs from the chain; *chain.Client implements it.
type Pool interface {
	IsKnownRoot(fr.Element) (bool, error)
	IsSpentDirect(fr.Element) (bool, error)
	// IsSpent checks against a local copy of the spent-nullifier log,
	// without telling the node which nullifier is asked about.
	IsSpent(fr.Element) (bool, error)
	WithdrawBatchGuarded([]chain.WithdrawArgs, chain.Guard) (*chain.TxResult, error)
	FeeEstimate(gas int64) (int64, error)
}

// Server relays withdrawals for one pool.
type Server struct {
	Client Pool
	Info   Info
	// MinFee is a fixed fee; 0 prices each quote from the chain's gas price.
	// For a token pool it is in the token's base unit.
	MinFee int64
	// Pricing converts gas costs for a pool that holds a GRC20 token.
	Pricing TokenPricing
	// FeeBps is the relayer's share on top of gas, in basis points of the
	// note (25 = 0.25%).
	FeeBps int64
	// VK is the withdraw verifying key. Proofs are checked off-chain (about
	// a millisecond) before anything touches the chain, so junk requests
	// cannot queue behind the submission lock or cost gas.
	VK groth16.VerifyingKey
	// PerIPPerMinute caps requests per client address (0: 30).
	PerIPPerMinute int
	// TrustProxy reads the client address from X-Forwarded-For (set only
	// when a reverse proxy in front of the relayer overwrites that header).
	TrustProxy bool
	// OnionPerMinute caps requests arriving through the onion service
	// (0: 300). Tor hides client addresses, so they share one budget.
	OnionPerMinute int

	limitMu   sync.Mutex
	seen      map[string][]time.Time
	lastSweep time.Time
	quoteMu   sync.Mutex
	quoteAt   time.Time
	quote     int64
	batchQ    int64
}

// submitMu serializes submissions from the relayer key across the pool and
// vault servers and the inserter, keeping account sequence numbers valid.
var submitMu sync.Mutex

// inflight holds nullifiers of requests accepted but not yet submitted, so
// one valid proof cannot be queued many times to crowd out a mixing round.
var (
	inflightMu sync.Mutex
	inflight   = map[fr.Element]bool{}
)

// reserve claims nullifiers for the duration of a submission; the returned
// func releases them. It fails if any is already in flight.
func reserve(nhs ...fr.Element) (func(), error) {
	inflightMu.Lock()
	defer inflightMu.Unlock()
	for _, n := range nhs {
		if inflight[n] {
			return nil, errors.New("a transaction spending this note is already in progress")
		}
	}
	for _, n := range nhs {
		inflight[n] = true
	}
	return func() {
		inflightMu.Lock()
		for _, n := range nhs {
			delete(inflight, n)
		}
		inflightMu.Unlock()
	}, nil
}

// mixing reports whether submissions are delayed into rounds; chain checks
// then run inside the job, so the node sees a nullifier only at submission.
func mixing() bool {
	mix.mu.Lock()
	defer mix.mu.Unlock()
	return mix.every > 0
}

type onionKey struct{}

// Onion marks requests that arrived through the relayer's onion service.
// Tor connects from loopback, so without the mark every onion user would
// share the budget of one local client (and X-Forwarded-For, which anyone
// can send through Tor, must not be trusted on this path).
func Onion(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), onionKey{}, true)))
	})
}

// onionClient is the client key of all onion traffic; no IP or header
// value can equal it.
const onionClient = "\x00onion"

// maxClients bounds the rate limiter's table, so a flood of distinct
// addresses cannot grow it without limit; new clients are refused while
// it is full of active ones.
const maxClients = 50_000

// clientKey is what a request counts against: its IP, or with TrustProxy
// the rightmost X-Forwarded-For entry (the one the proxy appended; entries
// to its left are whatever the client sent). An IPv6 client counts by its
// /64, since one host usually holds a whole /64. Onion traffic shares one
// key.
func (s *Server) clientKey(r *http.Request) string {
	if r.Context().Value(onionKey{}) != nil {
		return onionClient
	}
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	if s.TrustProxy {
		if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
			parts := strings.Split(xff[len(xff)-1], ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				ip = last
			}
		}
	}
	if a := net.ParseIP(ip); a != nil && a.To4() == nil {
		return a.Mask(net.CIDRMask(64, 128)).String() + "/64"
	}
	return ip
}

// allow applies a sliding one-minute window per client, and one shared
// window to onion traffic.
func (s *Server) allow(r *http.Request) bool {
	ip := s.clientKey(r)
	limit := s.PerIPPerMinute
	if limit == 0 {
		limit = 30
	}
	if ip == onionClient {
		limit = s.OnionPerMinute
		if limit == 0 {
			limit = 300
		}
	}
	now := time.Now()
	s.limitMu.Lock()
	defer s.limitMu.Unlock()
	if s.seen == nil {
		s.seen = map[string][]time.Time{}
	}
	// Evict idle clients at most once a minute (once a second when the
	// table is full), so a large map never makes every request scan it.
	full := len(s.seen) >= maxClients
	if (len(s.seen) > 10_000 && now.Sub(s.lastSweep) > time.Minute) || (full && now.Sub(s.lastSweep) > time.Second) {
		s.lastSweep = now
		for k, ts := range s.seen {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) > time.Minute {
				delete(s.seen, k)
			}
		}
	}
	if _, known := s.seen[ip]; !known && len(s.seen) >= maxClients {
		return false
	}
	recent := s.seen[ip][:0]
	for _, t := range s.seen[ip] {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	if len(recent) >= limit {
		s.seen[ip] = recent
		return false
	}
	s.seen[ip] = append(recent, now)
	return true
}

// Withdrawal costs measured on gnodev: ~12M gas, plus ~190 bytes of
// storage deposit (100 ugnot/byte: the hex nullifier in its shard, the
// nullifier-log entry and object overhead).
// Quotes add 50% to gas (prices move) and 10% to storage (it is exact).
const (
	withdrawGas     = 16_000_000 // gas wanted: ~12M measured plus the client's 30% margin
	withdrawStorage = 200 * 100  // the hex nullifier in its shard plus the nullifier-log entry
	// withdrawBatchGas is the gas wanted per withdrawal inside a batch.
	// Measured on gnodev: a lone withdrawal uses ~11.9M gas, a batch of
	// three ~20.3M, i.e. ~7.8M of fixed overhead (signature, account,
	// loading the realm) paid once per transaction plus ~4.2M per
	// withdrawal. Priced for the worst case, a batch of two (~8.1M each,
	// plus the 30% simulation margin); larger batches cost less.
	withdrawBatchGas = 11_000_000
)

// cachedFee returns the single and per-batch-item fees, re-priced at most
// every few seconds, so the public info endpoint cannot be used to flood
// the node with gas-price queries.
func (s *Server) cachedFee() (int64, int64, error) {
	s.quoteMu.Lock()
	defer s.quoteMu.Unlock()
	if time.Since(s.quoteAt) < 5*time.Second {
		return s.quote, s.batchQ, nil
	}
	f, err := s.fee()
	if err != nil {
		return 0, 0, err
	}
	b, err := s.batchFee()
	if err != nil {
		return 0, 0, err
	}
	s.quote, s.batchQ, s.quoteAt = f, b, time.Now()
	return f, b, nil
}

// fee returns the current fee: MinFee, or an estimate from gas price.
func (s *Server) fee() (int64, error) { return s.withShare(s.priceFor(withdrawGas)) }

// batchFee is the fee per withdrawal inside a batch.
func (s *Server) batchFee() (int64, error) { return s.withShare(s.priceFor(withdrawBatchGas)) }

// share is the relayer's percentage of one note.
func (s *Server) share() int64 { return PctOf(s.Info.Denomination, s.FeeBps) }

func (s *Server) withShare(gas int64, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return gas + s.share(), nil
}

func (s *Server) priceFor(gas int64) (int64, error) {
	if s.MinFee > 0 {
		return s.MinFee, nil
	}
	gasFee, err := s.Client.FeeEstimate(gas)
	if err != nil {
		return 0, err
	}
	f := s.Pricing.fromUgnot(gasFee*3/2 + withdrawStorage*11/10)
	if f <= 0 {
		return 0, errors.New("token pool: set a fixed -fee or a -token-rate")
	}
	return f, nil
}

// Handler returns the HTTP routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", func(w http.ResponseWriter, r *http.Request) {
		if !s.allow(r) {
			fail(w, http.StatusTooManyRequests, "too many requests; try again in a minute")
			return
		}
		info := s.Info
		fee, batch, err := s.cachedFee()
		if err != nil {
			log.Printf("relay: cannot price fee: %v", err)
			fail(w, http.StatusServiceUnavailable, "cannot price fee")
			return
		}
		info.Fee, info.BatchFee, info.MaxBatch = fee, batch, MaxBatch
		writeJSON(w, http.StatusOK, info)
	})
	mux.HandleFunc("POST /v1/withdraw", s.withdraw)
	mux.HandleFunc("POST /v1/withdraw/batch", s.withdrawBatch)
	return cors(mux)
}

// CORS lets the web app call a relayer on another origin.
func CORS(h http.Handler) http.Handler { return cors(h) }

// cors lets the web app call a relayer on another origin.
func cors(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *Server) withdraw(w http.ResponseWriter, r *http.Request) {
	if !s.allow(r) {
		fail(w, http.StatusTooManyRequests, "too many requests; try again in a minute")
		return
	}
	var req Request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "malformed request")
		return
	}
	min, _, err := s.cachedFee()
	if err != nil {
		log.Printf("relay: node error: %v", err)
		fail(w, http.StatusServiceUnavailable, "node unavailable; try again shortly")
		return
	}
	args, err := s.validate(req, min)
	if err != nil {
		var up errUpstream
		if errors.As(err, &up) {
			log.Printf("relay: node error: %v", err)
			fail(w, http.StatusServiceUnavailable, "node unavailable; try again shortly")
			return
		}
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	// After simulation, refuse to broadcast if the real gas cost plus the
	// nullifier's storage deposit exceeds the fee: the relayer never pays
	// to submit a withdrawal at a loss (e.g. a large nullifier shard).
	guard := func(gasWanted, gasFee int64) error {
		if !s.Pricing.covers(req.Fee, gasFee+withdrawStorage) {
			return fmt.Errorf("fee %d no longer covers gas (%d ugnot for %d gas); request a new quote", req.Fee, gasFee+withdrawStorage, gasWanted)
		}
		return nil
	}
	release, err := reserve(args.NullifierHash)
	if err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	defer release()
	check := func() error { return s.chainChecks(args) }
	if !mixing() {
		if err := check(); err != nil {
			s.failCheck(w, err)
			return
		}
		check = func() error { return nil }
	} else if err := localSpent(s.Client, args.NullifierHash); err != nil {
		s.failCheck(w, err)
		return
	}
	run := func() (*chain.TxResult, error) {
		if err := check(); err != nil {
			return nil, err
		}
		return s.Client.WithdrawBatchGuarded([]chain.WithdrawArgs{args}, guard)
	}
	res, err := submitMergeable(s.clientKey(r), run, &mergeable{srv: s, args: []chain.WithdrawArgs{args}, check: check})
	if err != nil {
		failSubmit(w, "withdraw", err)
		return
	}
	// Do not log the recipient: the relayer host should not keep a record
	// linking withdrawals to addresses beyond what the chain already shows.
	log.Printf("relay: withdrawal tx=%s fee=%d gas=%d", res.Hash, req.Fee, res.GasUsed)
	submitted("withdraw", 1, req.Fee, res.GasUsed)
	writeJSON(w, http.StatusOK, Response{TxHash: res.Hash, Height: res.Height, GasUsed: res.GasUsed})
}

// withdrawBatch submits up to MaxBatch withdrawals as one transaction.
// All are checked (proof, fee, distinct notes) before anything touches the
// chain, and the transaction is atomic: every withdrawal lands or none.
func (s *Server) withdrawBatch(w http.ResponseWriter, r *http.Request) {
	if !s.allow(r) {
		fail(w, http.StatusTooManyRequests, "too many requests; try again in a minute")
		return
	}
	var req BatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096*MaxBatch)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "malformed request")
		return
	}
	n := len(req.Withdrawals)
	if n == 0 || n > MaxBatch {
		fail(w, http.StatusBadRequest, fmt.Sprintf("a batch holds 1 to %d withdrawals", MaxBatch))
		return
	}
	_, min, err := s.cachedFee()
	if err != nil {
		log.Printf("relay: node error: %v", err)
		fail(w, http.StatusServiceUnavailable, "node unavailable; try again shortly")
		return
	}
	args := make([]chain.WithdrawArgs, n)
	nhs := make([]fr.Element, n)
	var fees int64
	seen := map[fr.Element]bool{}
	for i, wr := range req.Withdrawals {
		a, err := s.validate(wr, min)
		if err != nil {
			fail(w, http.StatusBadRequest, fmt.Sprintf("withdrawal %d: %v", i+1, err))
			return
		}
		if seen[a.NullifierHash] {
			fail(w, http.StatusBadRequest, fmt.Sprintf("withdrawal %d spends the same note twice", i+1))
			return
		}
		seen[a.NullifierHash] = true
		args[i], nhs[i] = a, a.NullifierHash
		fees += a.Fee
	}
	guard := func(gasWanted, gasFee int64) error {
		if !s.Pricing.covers(fees, gasFee+int64(n)*withdrawStorage) {
			return fmt.Errorf("fees %d no longer cover gas (%d ugnot for %d gas); request a new quote", fees, gasFee+int64(n)*withdrawStorage, gasWanted)
		}
		return nil
	}
	release, err := reserve(nhs...)
	if err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	defer release()
	check := func() error {
		for _, a := range args {
			if err := s.chainChecks(a); err != nil {
				return err
			}
		}
		return nil
	}
	if !mixing() {
		if err := check(); err != nil {
			s.failCheck(w, err)
			return
		}
		check = func() error { return nil }
	} else if err := localSpent(s.Client, nhs...); err != nil {
		s.failCheck(w, err)
		return
	}
	run := func() (*chain.TxResult, error) {
		if err := check(); err != nil {
			return nil, err
		}
		return s.Client.WithdrawBatchGuarded(args, guard)
	}
	res, err := submitMergeable(s.clientKey(r), run, &mergeable{srv: s, args: args, check: check})
	if err != nil {
		failSubmit(w, "batch", err)
		return
	}
	log.Printf("relay: batch of %d withdrawals tx=%s fees=%d gas=%d", n, res.Hash, fees, res.GasUsed)
	submitted("batch", n, fees, res.GasUsed)
	writeJSON(w, http.StatusOK, Response{TxHash: res.Hash, Height: res.Height, GasUsed: res.GasUsed})
}

// failCheck reports a chain-check failure: node errors as 503, the rest as 400.
func (s *Server) failCheck(w http.ResponseWriter, err error) { failCheck(w, err) }

func failCheck(w http.ResponseWriter, err error) {
	var up errUpstream
	if errors.As(err, &up) {
		log.Printf("relay: node error: %v", err)
		fail(w, http.StatusServiceUnavailable, "node unavailable; try again shortly")
		return
	}
	fail(w, http.StatusBadRequest, err.Error())
}

// failSubmit reports a failed submission. Only a transaction that was
// never broadcast is safe to retry at another relayer: 502 (or 503/429
// when the mixing round is full). One that was broadcast and failed, or
// whose outcome is unknown, is 409, so the client does not re-prove the
// note elsewhere. Node logs stay in the relayer's log; the client gets a
// short reason.
func failSubmit(w http.ResponseWriter, kind string, err error) {
	var busy errBusy
	var rej errRejected
	var up errUpstream
	var notSent chain.ErrNotBroadcast
	switch {
	case errors.As(err, &busy):
		fail(w, busy.code, busy.msg)
	case errors.As(err, &rej):
		fail(w, http.StatusBadRequest, rej.Error())
	case errors.As(err, &up):
		log.Printf("relay: node error: %v", err)
		fail(w, http.StatusServiceUnavailable, "node unavailable; try again shortly")
	case errors.As(err, &notSent):
		log.Printf("relay: %s not sent: %v", kind, err)
		submitFailed(kind)
		fail(w, http.StatusBadGateway, "transaction not sent: "+publicReason(err))
	default:
		log.Printf("relay: %s failed: %v", kind, err)
		submitFailed(kind)
		fail(w, http.StatusConflict, "transaction failed on chain or its outcome is unknown; check the note before trying again")
	}
}

// knownReasons are realm and relayer messages a client may see; anything
// else from the node is summarized.
var knownReasons = []string{
	"no longer cover", "note already spent", "unknown or expired root", "invalid withdraw proof",
	"invalid transact proof", "duplicate nullifier", "queue is full", "vault is full", "deposit label already used",
}

func publicReason(err error) string {
	msg := err.Error()
	if strings.Contains(msg, "no longer cover") {
		return msg // the relayer's own fee guard
	}
	for _, k := range knownReasons {
		if strings.Contains(msg, k) {
			return k
		}
	}
	return "it would fail or the node refused it"
}

// localSpent refuses notes already spent according to the local copy of
// the nullifier log. With mixing on, it keeps replays of old (public)
// withdrawals from filling a round without asking the node about the
// nullifier before the round submits it.
func localSpent(c interface {
	IsSpent(fr.Element) (bool, error)
}, nhs ...fr.Element) error {
	for _, n := range nhs {
		spent, err := c.IsSpent(n)
		if err != nil {
			return errUpstream{err}
		}
		if spent {
			return errRejected{"note already spent"}
		}
	}
	return nil
}

// chainChecks asks the node whether the root is current and the note
// unspent. With mixing on it runs at submission time, inside the round, so
// the node first sees the nullifier when the transaction lands.
func (s *Server) chainChecks(a chain.WithdrawArgs) error {
	ok, err := s.Client.IsKnownRoot(a.Root)
	if err != nil {
		return errUpstream{err}
	}
	if !ok {
		return errRejected{"root unknown or expired; resync and prove again"}
	}
	spent, err := s.Client.IsSpentDirect(a.NullifierHash)
	if err != nil {
		return errUpstream{err}
	}
	if spent {
		return errRejected{"note already spent"}
	}
	return nil
}

// validate runs the cheap checks before anything costs gas. An invalid
// proof that survives these is caught by simulation, which is free.
func (s *Server) validate(req Request, min int64) (chain.WithdrawArgs, error) {
	var a chain.WithdrawArgs
	// Accept a quote that has since drifted up by up to 20%.
	denom := s.Info.Denomination
	if denom <= 0 {
		denom = chain.DefaultDenomination
	}
	// Gas drifts; the percentage share does not.
	share := s.share()
	if req.Fee < (min-share)*5/6+share || req.Fee > denom {
		return a, fmt.Errorf("fee must be between %d and %d ugnot", min, denom)
	}
	if _, err := crypto.AddressFromBech32(req.Recipient); err != nil {
		return a, errors.New("invalid recipient address")
	}
	proof, err := base64.StdEncoding.DecodeString(req.Proof)
	if err != nil || len(proof) != 256 {
		return a, errors.New("proof must be 256 bytes, base64")
	}
	root, err := chain.ParseElemHex(req.Root)
	if err != nil {
		return a, err
	}
	nh, err := chain.ParseElemHex(req.NullifierHash)
	if err != nil {
		return a, err
	}
	assoc := root
	if req.AssocRoot != "" {
		if assoc, err = chain.ParseElemHex(req.AssocRoot); err != nil {
			return a, err
		}
	}
	if s.VK == nil {
		return a, errors.New("relayer misconfigured: no verifying key")
	}
	if err := zk.VerifyWithdraw(s.VK, proof, zk.WithdrawPublic{
		Root: root, NullifierHash: nh, Recipient: req.Recipient, Relayer: s.Info.Address, Fee: req.Fee, AssocRoot: assoc,
	}); err != nil {
		return a, errors.New("invalid proof for this relayer, recipient and fee")
	}
	return chain.WithdrawArgs{Proof: proof, Root: root, NullifierHash: nh, Recipient: req.Recipient, Relayer: s.Info.Address, Fee: req.Fee, AssocRoot: assoc}, nil
}

// errUpstream marks a node/RPC failure, as opposed to a bad request.
type errUpstream struct{ err error }

func (e errUpstream) Error() string { return e.err.Error() }

// errRejected is a chain check the request failed (spent note, stale root).
type errRejected struct{ msg string }

func (e errRejected) Error() string { return e.msg }

// errBusy is a mixing round refusing a request before it is queued.
type errBusy struct {
	code int
	msg  string
}

func (e errBusy) Error() string { return e.msg }

// NewHTTPServer returns a server for h with sane timeouts.
func NewHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 3 * time.Minute, IdleTimeout: 2 * time.Minute,
	}
}

// ListenAndServe serves h with sane timeouts.
func ListenAndServe(addr string, h http.Handler) error {
	srv := NewHTTPServer(h)
	srv.Addr = addr
	return srv.ListenAndServe()
}

// HTTPClient talks to a relayer.
type HTTPClient struct {
	URL string
	HC  *http.Client
}

func (c *HTTPClient) hc() *http.Client {
	if c.HC != nil {
		return c.HC
	}
	// Longer than a mixing round can hold a request (MaxMixInterval plus
	// its submissions, within the server's 3-minute write timeout).
	return &http.Client{Timeout: 4 * time.Minute}
}

// Info fetches the relayer's address and fee.
func (c *HTTPClient) Info() (Info, error) {
	var info Info
	resp, err := c.hc().Get(c.URL + "/v1/info")
	if err != nil {
		return info, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return info, &HTTPError{Status: resp.StatusCode, Msg: fmt.Sprintf("info: HTTP %d", resp.StatusCode)}
	}
	return info, json.NewDecoder(resp.Body).Decode(&info)
}

// Withdraw submits a request and waits for the transaction.
func (c *HTTPClient) Withdraw(req Request) (Response, error) { return c.post("/v1/withdraw", req) }

// WithdrawBatch submits withdrawals as one transaction (all or none).
func (c *HTTPClient) WithdrawBatch(reqs []Request) (Response, error) {
	return c.post("/v1/withdraw/batch", BatchRequest{Withdrawals: reqs})
}

func (c *HTTPClient) post(path string, req any) (Response, error) {
	var out Response
	body, _ := json.Marshal(req)
	resp, err := c.hc().Post(c.URL+path, "application/json", bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var e struct{ Error string }
		json.NewDecoder(resp.Body).Decode(&e)
		if e.Error == "" {
			e.Error = fmt.Sprintf("HTTP %d from %s", resp.StatusCode, path)
		}
		return out, &HTTPError{Status: resp.StatusCode, Msg: e.Error}
	}
	return out, json.NewDecoder(resp.Body).Decode(&out)
}
