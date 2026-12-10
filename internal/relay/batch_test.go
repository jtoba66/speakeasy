package relay

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
)

func postBatch(t *testing.T, h http.Handler, reqs []Request) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(BatchRequest{Withdrawals: reqs})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/withdraw/batch", bytes.NewReader(body)))
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func reqs(t *testing.T) []Request {
	fixture(t)
	return append([]Request(nil), fixtureReqs...)
}

func TestInfoQuotesBatchFee(t *testing.T) {
	rec := httptest.NewRecorder()
	newServer(t, &fakePool{}, 0).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/info", nil))
	var info Info
	json.Unmarshal(rec.Body.Bytes(), &info)
	if info.BatchFee != withdrawBatchGas/1000*3/2+withdrawStorage*11/10 || info.MaxBatch != MaxBatch || info.BatchFee >= info.Fee {
		t.Fatalf("info = %+v", info)
	}
}

// A batch lands as one transaction holding every withdrawal.
func TestBatchOneTransaction(t *testing.T) {
	p := &fakePool{knownRoot: true}
	rs := reqs(t)[:3]
	rec, out := postBatch(t, newServer(t, p, 20_000), rs)
	if rec.Code != http.StatusOK || out["tx_hash"] != "abcd" {
		t.Fatalf("status %d body %v", rec.Code, out)
	}
	if len(p.batches) != 1 || len(p.batches[0]) != 3 {
		t.Fatalf("want one transaction of 3, got %d transactions", len(p.batches))
	}
	for i, a := range p.batches[0] {
		if a.Relayer != relayerAddr || a.Fee != 20_000 || a.Recipient != recipient {
			t.Fatalf("withdrawal %d submitted as %+v", i, a)
		}
	}
}

// Nothing is submitted when any withdrawal in the batch is bad.
func TestBatchRejections(t *testing.T) {
	cases := map[string]struct {
		pool   *fakePool
		minFee int64
		build  func([]Request) []Request
		code   int
		want   string
	}{
		"empty":         {&fakePool{knownRoot: true}, 20_000, func(r []Request) []Request { return nil }, 400, "1 to 8"},
		"too many":      {&fakePool{knownRoot: true}, 20_000, func(r []Request) []Request { return append(append(r, r...), r[0]) }, 400, "1 to 8"},
		"same note":     {&fakePool{knownRoot: true}, 20_000, func(r []Request) []Request { return []Request{r[0], r[1], r[0]} }, 400, "same note twice"},
		"tampered fee":  {&fakePool{knownRoot: true}, 20_000, func(r []Request) []Request { r[1].Fee = 25_000; return r[:2] }, 400, "withdrawal 2"},
		"fee too low":   {&fakePool{knownRoot: true}, 30_000, func(r []Request) []Request { return r[:2] }, 400, "fee must be"},
		"spent":         {&fakePool{knownRoot: true, spent: true}, 20_000, func(r []Request) []Request { return r[:2] }, 400, "already spent"},
		"unknown root":  {&fakePool{}, 20_000, func(r []Request) []Request { return r[:2] }, 400, "root unknown"},
		"gas above fee": {&fakePool{knownRoot: true, gasFee: 1_000}, 20_000, func(r []Request) []Request { return r[:2] }, 502, "no longer cover"},
	}
	for name, c := range cases {
		rec, out := postBatch(t, newServer(t, c.pool, c.minFee), c.build(reqs(t)))
		msg, _ := out["error"].(string)
		if rec.Code != c.code || !strings.Contains(msg, c.want) {
			t.Errorf("%s: status %d, error %q", name, rec.Code, msg)
		}
		if len(c.pool.batches) != 0 {
			t.Errorf("%s: something was submitted", name)
		}
	}
}

// A note in flight in one request cannot be batched in another.
func TestBatchReservesNotes(t *testing.T) {
	rs := reqs(t)
	nh, _ := chainParse(rs[1].NullifierHash)
	release, err := reserve(nh)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	p := &fakePool{knownRoot: true}
	rec, _ := postBatch(t, newServer(t, p, 20_000), rs[:2])
	if rec.Code != http.StatusConflict || len(p.batches) != 0 {
		t.Fatalf("status %d, %d submitted", rec.Code, len(p.batches))
	}
}

// With mixing, a round merges different users' withdrawals for the same
// pool (singles and batches) into one transaction.
func TestMixRoundMergesWithdrawals(t *testing.T) {
	SetMixInterval(150 * time.Millisecond)
	defer SetMixInterval(0)
	p := &fakePool{knownRoot: true}
	h := newServer(t, p, 20_000)
	rs := reqs(t)
	codes := runConcurrently(t, h, rs)
	for i, c := range codes {
		if c != http.StatusOK {
			t.Fatalf("request %d: status %d", i, c)
		}
	}
	if len(p.batches) != 1 || len(p.batches[0]) != 4 {
		t.Fatalf("want one merged transaction of 4, got %v", lens(p.batches))
	}
}

// If the merged transaction fails, each request is retried on its own.
func TestMixRoundFallsBack(t *testing.T) {
	SetMixInterval(150 * time.Millisecond)
	defer SetMixInterval(0)
	p := &fakePool{knownRoot: true, maxPerTx: 2}
	h := newServer(t, p, 20_000)
	codes := runConcurrently(t, h, reqs(t))
	for i, c := range codes {
		if c != http.StatusOK {
			t.Fatalf("request %d: status %d", i, c)
		}
	}
	if got := lens(p.batches); len(got) != 3 {
		t.Fatalf("want 3 separate transactions after the fallback, got %v", got)
	}
}

// runConcurrently sends two single withdrawals and a batch of two in one round.
func runConcurrently(t *testing.T, h http.Handler, rs []Request) []int {
	codes := make([]int, 3)
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var rec *httptest.ResponseRecorder
			if i < 2 {
				rec, _ = post(t, h, rs[i])
			} else {
				rec, _ = postBatch(t, h, rs[2:4])
			}
			codes[i] = rec.Code
		}(i)
		time.Sleep(5 * time.Millisecond)
	}
	wg.Wait()
	return codes
}

func lens(bs [][]chainArgs) []int {
	var out []int
	for _, b := range bs {
		out = append(out, len(b))
	}
	return out
}

type chainArgs = chain.WithdrawArgs

var chainParse = chain.ParseElemHex
