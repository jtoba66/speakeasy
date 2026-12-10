package relay

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark/backend/groth16"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/note"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// fakeMu guards fakePool fields written by concurrent submissions.
var fakeMu sync.Mutex

type fakePool struct {
	knownRoot, spent bool
	spentLog         bool // what the local nullifier log says (IsSpent)
	withdrawErr      error
	gasFee           int64 // what the simulated transaction would cost
	got              *chain.WithdrawArgs
	batches          [][]chain.WithdrawArgs // every submitted transaction
	maxPerTx         int                    // > 0: transactions with more withdrawals fail
}

func (f *fakePool) IsKnownRoot(fr.Element) (bool, error)   { return f.knownRoot, nil }
func (f *fakePool) IsSpentDirect(fr.Element) (bool, error) { return f.spent, nil }
func (f *fakePool) IsSpent(fr.Element) (bool, error)       { return f.spentLog, nil }
func (f *fakePool) FeeEstimate(gas int64) (int64, error)   { return gas / 1000, nil }
func (f *fakePool) WithdrawBatchGuarded(as []chain.WithdrawArgs, guard chain.Guard) (*chain.TxResult, error) {
	fakeMu.Lock()
	defer fakeMu.Unlock()
	if f.withdrawErr != nil {
		return nil, f.withdrawErr
	}
	if f.maxPerTx > 0 && len(as) > f.maxPerTx {
		return nil, errors.New("simulated failure of a large transaction")
	}
	if err := guard(10_000_000, f.gasFee*int64(len(as))); err != nil {
		return nil, chain.ErrNotBroadcast{Err: err}
	}
	f.got = &as[0]
	f.batches = append(f.batches, as)
	return &chain.TxResult{Hash: "abcd", Height: 7, GasUsed: 9}, nil
}

const relayerAddr = "g1jg8mtutu9khhfwc4nxmuhcpftf0pajdhfvsqf5"

const recipient = "g1cm0m85l4dzrhwcgdqsnzj8fngzlp2q4ut4w5kw"

// Real proofs for four different notes, each bound to relayerAddr,
// recipient and a 20,000 fee; fixtureReq is the first.
var (
	fixtureOnce sync.Once
	fixtureVK   groth16.VerifyingKey
	fixtureReq  Request
	fixtureReqs []Request
)

func fixture(t *testing.T) (groth16.VerifyingKey, Request) {
	t.Helper()
	fixtureOnce.Do(func() {
		ins, err := zk.Setup(zk.Insert)
		if err != nil {
			t.Fatal(err)
		}
		wd, err := zk.Setup(zk.Withdraw)
		if err != nil {
			t.Fatal(err)
		}
		tree := merkle.New()
		var notes []note.Note
		var cms []fr.Element
		for i := 0; i < 4; i++ {
			n, _ := note.New()
			notes = append(notes, n)
			cms = append(cms, n.Commitment())
		}
		if _, _, _, err := zk.ProveInsert(ins, tree, cms, "g1relayer"); err != nil {
			t.Fatal(err)
		}
		for i, n := range notes {
			pub, proof, err := zk.ProveWithdraw(wd, tree, n, uint64(i), recipient, relayerAddr, 20_000, nil)
			if err != nil {
				t.Fatal(err)
			}
			fixtureReqs = append(fixtureReqs, Request{
				Proof: base64.StdEncoding.EncodeToString(proof), Root: chain.ElemHex(pub.Root),
				NullifierHash: chain.ElemHex(pub.NullifierHash), Recipient: recipient, Fee: 20_000,
			})
		}
		fixtureVK = wd.VK
		fixtureReq = fixtureReqs[0]
	})
	return fixtureVK, fixtureReq
}

func newServer(t *testing.T, p *fakePool, minFee int64) http.Handler {
	vk, _ := fixture(t)
	s := &Server{Client: p, MinFee: minFee, VK: vk, Info: Info{Address: relayerAddr, Pool: chain.DefaultPool, ChainID: "dev"}}
	return s.Handler()
}

func validReq(t *testing.T) Request {
	_, r := fixture(t)
	return r
}

func post(t *testing.T, h http.Handler, req Request) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(req)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/withdraw", bytes.NewReader(body)))
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func TestInfoQuotesFee(t *testing.T) {
	rec := httptest.NewRecorder()
	newServer(t, &fakePool{}, 0).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/info", nil))
	var info Info
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	// gas * 1.5 + storage * 1.1, with the fake's 1 ugnot per 1000 gas
	if info.Fee != withdrawGas/1000*3/2+withdrawStorage*11/10 || info.Address != relayerAddr {
		t.Fatalf("info = %+v", info)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("missing CORS header")
	}
}

func TestWithdrawSuccessBindsRelayerAddress(t *testing.T) {
	p := &fakePool{knownRoot: true}
	rec, out := post(t, newServer(t, p, 20_000), validReq(t))
	if rec.Code != http.StatusOK || out["tx_hash"] != "abcd" {
		t.Fatalf("status %d body %v", rec.Code, out)
	}
	if p.got == nil || p.got.Relayer != relayerAddr || p.got.Fee != 20_000 {
		t.Fatalf("submitted %+v", p.got)
	}
}

func TestWithdrawRejections(t *testing.T) {
	cases := map[string]struct {
		pool   fakePool
		mutate func(*Request)
		want   string
	}{
		"fee too low":     {fakePool{knownRoot: true}, func(r *Request) { r.Fee = 1 }, "fee must be"},
		"fee above note":  {fakePool{knownRoot: true}, func(r *Request) { r.Fee = chain.DefaultDenomination + 1 }, "fee must be"},
		"bad recipient":   {fakePool{knownRoot: true}, func(r *Request) { r.Recipient = "g1nope" }, "invalid recipient"},
		"short proof":     {fakePool{knownRoot: true}, func(r *Request) { r.Proof = base64.StdEncoding.EncodeToString(make([]byte, 255)) }, "256 bytes"},
		"non-field root":  {fakePool{knownRoot: true}, func(r *Request) { r.Root = strings.Repeat("ff", 32) }, "canonical field element"},
		"unknown root":    {fakePool{}, func(r *Request) {}, "root unknown"},
		"already spent":   {fakePool{knownRoot: true, spent: true}, func(r *Request) {}, "already spent"},
		"chain rejection": {fakePool{knownRoot: true, withdrawErr: chain.ErrNotBroadcast{Err: errors.New("chain: Withdraw would fail: invalid withdraw proof\n<stack>")}}, func(r *Request) {}, "invalid withdraw proof"},
		"wrong recipient": {fakePool{knownRoot: true}, func(r *Request) { r.Recipient = relayerAddr }, "invalid proof"},
		"altered fee":     {fakePool{knownRoot: true}, func(r *Request) { r.Fee = 25_000 }, "invalid proof"},
		"fee below cost":  {fakePool{knownRoot: true, gasFee: 18_000}, func(r *Request) {}, "no longer covers gas"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			req := validReq(t)
			c.mutate(&req)
			p := c.pool
			rec, out := post(t, newServer(t, &p, 20_000), req)
			if rec.Code == http.StatusOK {
				t.Fatal("accepted")
			}
			if msg, _ := out["error"].(string); !strings.Contains(msg, c.want) {
				t.Fatalf("error %q, want it to mention %q", msg, c.want)
			}
			if p.got != nil {
				t.Fatal("submitted a request that should have been rejected before spending gas")
			}
		})
	}
}

func TestOversizedBodyRejected(t *testing.T) {
	rec := httptest.NewRecorder()
	big := bytes.Repeat([]byte("a"), 10_000)
	newServer(t, &fakePool{knownRoot: true}, 1).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/withdraw", bytes.NewReader(big)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestRateLimit(t *testing.T) {
	vk, req := fixture(t)
	s := &Server{Client: &fakePool{}, MinFee: 20_000, VK: vk, PerIPPerMinute: 2, Info: Info{Address: relayerAddr}}
	h := s.Handler()
	codes := []int{}
	for i := 0; i < 3; i++ {
		rec, _ := post(t, h, req)
		codes = append(codes, rec.Code)
	}
	if codes[2] != http.StatusTooManyRequests || codes[0] == http.StatusTooManyRequests {
		t.Fatalf("status codes %v", codes)
	}
}

// Onion requests share one budget, separate from per-IP clients, and their
// X-Forwarded-For is ignored even with TrustProxy (anyone can set it
// through Tor).
func TestOnionRateLimit(t *testing.T) {
	s := &Server{PerIPPerMinute: 1, OnionPerMinute: 3, TrustProxy: true}
	var onion *http.Request
	Onion(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { onion = r })).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/info", nil))
	n := 0
	for i := 0; i < 5; i++ {
		r := onion.Clone(onion.Context())
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("10.0.0.%d", i)) // spoofed per request
		if s.allow(r) {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("onion budget allowed %d of 5, want 3", n)
	}
	// A clearnet client is unaffected by the exhausted onion budget.
	if !s.allow(httptest.NewRequest(http.MethodGet, "/v1/info", nil)) {
		t.Fatal("clearnet client blocked by onion traffic")
	}
}

// A transaction that was broadcast and failed (or whose outcome is
// unknown) is 409, not retryable, and the node's log stays in the relayer.
func TestWithdrawBroadcastFailure(t *testing.T) {
	p := &fakePool{knownRoot: true, withdrawErr: errors.New("chain: Withdraw failed: secret node log")}
	rec, out := post(t, newServer(t, p, 20_000), validReq(t))
	msg, _ := out["error"].(string)
	if rec.Code != http.StatusConflict || strings.Contains(msg, "secret") || Retryable(&HTTPError{Status: rec.Code}) {
		t.Fatalf("status %d, error %q", rec.Code, msg)
	}
}

// Behind a trusted proxy the client is the rightmost X-Forwarded-For entry
// (the one the proxy appended); IPv6 clients count by their /64.
func TestClientKey(t *testing.T) {
	s := &Server{TrustProxy: true}
	r := httptest.NewRequest(http.MethodGet, "/v1/info", nil)
	r.Header.Set("X-Forwarded-For", "1.1.1.1, 2.2.2.2")
	if got := s.clientKey(r); got != "2.2.2.2" {
		t.Fatalf("key %q, want the rightmost entry", got)
	}
	a, b := httptest.NewRequest(http.MethodGet, "/v1/info", nil), httptest.NewRequest(http.MethodGet, "/v1/info", nil)
	a.RemoteAddr, b.RemoteAddr = "[2001:db8:1:2::1]:1234", "[2001:db8:1:2:ffff::9]:99"
	if ka, kb := (&Server{}).clientKey(a), (&Server{}).clientKey(b); ka != kb || ka != "2001:db8:1:2::/64" {
		t.Fatalf("keys %q %q, want one /64", ka, kb)
	}
}

// The rate limiter's table is bounded: while it is full of active clients
// a new one is refused, known ones are still served.
func TestRateLimitTableCap(t *testing.T) {
	s := &Server{seen: map[string][]time.Time{}}
	now := time.Now()
	for i := 0; i < maxClients; i++ {
		s.seen[fmt.Sprint("k", i)] = []time.Time{now}
	}
	s.seen["192.0.2.1"] = []time.Time{now}
	delete(s.seen, "k0")
	known := httptest.NewRequest(http.MethodGet, "/v1/info", nil) // RemoteAddr 192.0.2.1
	fresh := httptest.NewRequest(http.MethodGet, "/v1/info", nil)
	fresh.RemoteAddr = "198.51.100.7:1"
	if !s.allow(known) || s.allow(fresh) {
		t.Fatal("full table: known client refused or new client admitted")
	}
	if len(s.seen) > maxClients {
		t.Fatalf("table grew to %d", len(s.seen))
	}
}

// With mixing on, a replay of a spent withdrawal is refused before it takes
// a slot (from the local nullifier log), and one client holds at most
// maxPerClient slots of a round.
func TestMixRefusesSpentAndCapsClients(t *testing.T) {
	SetMixInterval(200 * time.Millisecond)
	defer SetMixInterval(0)
	// The node (IsSpentDirect) would say unspent: only the local log refuses it.
	rec, out := post(t, newServer(t, &fakePool{knownRoot: true, spentLog: true}, 20_000), validReq(t))
	if rec.Code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(out["error"]), "already spent") {
		t.Fatalf("spent replay: status %d %v", rec.Code, out)
	}
	// Fill this client's share of the round (a tick may flush it between
	// filling and asking, hence the retries).
	var err error
	for try := 0; try < 3; try++ {
		mix.mu.Lock()
		for i := 0; i < maxPerClient; i++ {
			mix.queue = append(mix.queue, mixJob{client: "client", run: func() (*chain.TxResult, error) { return nil, nil }, done: make(chan mixResult, 1)})
		}
		mix.mu.Unlock()
		if _, err = submit("client", func() (*chain.TxResult, error) { return nil, nil }); err != nil {
			break
		}
	}
	var busy errBusy
	if !errors.As(err, &busy) || busy.code != http.StatusTooManyRequests {
		t.Fatalf("error %v: the extra request should be refused", err)
	}
	FlushMix()
}
