package relay

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeChecker struct {
	mu      sync.Mutex
	pingErr error
	vkErr   error
	balance int64
}

func (f *fakeChecker) Ping() error { f.mu.Lock(); defer f.mu.Unlock(); return f.pingErr }
func (f *fakeChecker) AccountBalance(string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.balance, nil
}
func (f *fakeChecker) CheckVK(string, string) error { f.mu.Lock(); defer f.mu.Unlock(); return f.vkErr }

func (f *fakeChecker) set(fn func(*fakeChecker)) { f.mu.Lock(); fn(f); f.mu.Unlock() }

func TestMetricsText(t *testing.T) {
	m := NewMetrics()
	m.Add("speakeasy_relay_submissions_total", 1, "kind", "vault")
	m.Add("speakeasy_relay_submissions_total", 2, "kind", "vault")
	m.Set("speakeasy_relay_balance_ugnot", 1500)
	var b strings.Builder
	m.WriteText(&b)
	out := b.String()
	for _, want := range []string{
		"# TYPE speakeasy_relay_submissions_total counter",
		`speakeasy_relay_submissions_total{kind="vault"} 3`,
		"# TYPE speakeasy_relay_balance_ugnot gauge",
		"speakeasy_relay_balance_ugnot 1500",
		"speakeasy_relay_uptime_seconds",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics output lacks %q:\n%s", want, out)
		}
	}
}

func TestInstrumentRoutes(t *testing.T) {
	h := Instrument(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/withdraw" {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	before := Stats.Get("speakeasy_relay_requests_total", "route", "/v1/withdraw", "code", "400")
	other := Stats.Get("speakeasy_relay_requests_total", "route", "other", "code", "200")
	for _, p := range []string{"/v1/withdraw", "/wp-admin", "/random/123"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", p, nil))
	}
	if got := Stats.Get("speakeasy_relay_requests_total", "route", "/v1/withdraw", "code", "400"); got != before+1 {
		t.Errorf("withdraw 400 count %v, want %v", got, before+1)
	}
	// Unknown paths share one series, so scanners cannot grow the registry.
	if got := Stats.Get("speakeasy_relay_requests_total", "route", "other", "code", "200"); got != other+2 {
		t.Errorf("other count %v, want %v", got, other+2)
	}
}

func TestHealthReadinessAndAlerts(t *testing.T) {
	f := &fakeChecker{balance: 5_000_000}
	var alerts []string
	h := &Health{Client: f, Address: "g1relayer", MinBalance: 1_000_000,
		VKs:   []VKCheck{{Client: f, Circuit: "withdraw", Digest: "d"}},
		Alert: func(m string) { alerts = append(alerts, m) }}
	mux := http.NewServeMux()
	h.Register(mux)
	ready := func() (int, map[string]any) {
		h.mu.Lock()
		h.last = time.Time{} // skip the cache
		h.mu.Unlock()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
		var body map[string]any
		json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body
	}
	if code, body := ready(); code != 200 || body["ready"] != true {
		t.Fatalf("healthy relayer: %d %v", code, body)
	}
	// Balance drops: not ready, the public answer names the check but not
	// the balance, and one alert fires (not one per check).
	f.set(func(f *fakeChecker) { f.balance = 400_000 })
	code, body := ready()
	if code != 503 || !strings.Contains(strings.Join(toStrings(body["failing"]), ","), "balance") {
		t.Fatalf("low balance: %d %v", code, body)
	}
	if _, leak := body["balance_ugnot"]; leak {
		t.Fatal("public readiness must not show the balance")
	}
	ready()
	if len(alerts) != 1 || !strings.Contains(alerts[0], "400000") {
		t.Fatalf("alerts %v, want one naming the balance", alerts)
	}
	// Recovers, then drops again: a second alert.
	f.set(func(f *fakeChecker) { f.balance = 3_000_000 })
	ready()
	f.set(func(f *fakeChecker) { f.balance = 10 })
	ready()
	if len(alerts) != 2 {
		t.Fatalf("alerts %d, want 2 after a second drop", len(alerts))
	}
	// A redeployed realm with other keys, and an unreachable node.
	f.set(func(f *fakeChecker) { f.balance = 3_000_000; f.vkErr = errors.New("verifying key mismatch") })
	if code, body := ready(); code != 503 || toStrings(body["failing"])[0] != "vk_withdraw" {
		t.Fatalf("vk mismatch: %d %v", code, body)
	}
	f.set(func(f *fakeChecker) { f.vkErr = nil; f.pingErr = errors.New("connection refused") })
	if code, body := ready(); code != 503 || toStrings(body["failing"])[0] != "node" {
		t.Fatalf("node down: %d %v", code, body)
	}
	// The operator's /status has the full report.
	f.set(func(f *fakeChecker) { f.pingErr = nil })
	h.mu.Lock()
	h.last = time.Time{}
	h.mu.Unlock()
	rec := httptest.NewRecorder()
	OpsHandler(h).ServeHTTP(rec, httptest.NewRequest("GET", "/status", nil))
	var st Readiness
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || !st.Ready || st.Balance != 3_000_000 || st.Checks["vk_withdraw"] != "ok" {
		t.Fatalf("status: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	OpsHandler(h).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(rec.Body.String(), "speakeasy_relay_ready 1") || !strings.Contains(rec.Body.String(), "speakeasy_relay_low_balance_alerts_total") {
		t.Fatalf("metrics:\n%s", rec.Body.String())
	}
}

func TestWebhookAlert(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		json.NewDecoder(r.Body).Decode(&b)
		got <- b["text"]
	}))
	defer srv.Close()
	WebhookAlert(srv.URL)("balance low")
	if m := <-got; m != "balance low" {
		t.Fatalf("webhook got %q", m)
	}
}

// A request in flight when shutdown starts still completes; new
// connections are refused; stop runs once everything is done.
func TestGracefulShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	started := make(chan struct{})
	srv := NewHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(300 * time.Millisecond)
		io.WriteString(w, "done")
	}))
	srv.Addr = addr
	quit := make(chan string, 1)
	stopped := false
	errc := make(chan error, 1)
	go func() { errc <- ServeUntil([]*http.Server{srv}, 5*time.Second, func() { stopped = true }, quit) }()
	for i := 0; i < 50; i++ {
		time.Sleep(20 * time.Millisecond)
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
	}
	respc := make(chan string, 1)
	go func() {
		r, err := http.Get("http://" + addr + "/")
		if err != nil {
			respc <- "error: " + err.Error()
			return
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		respc <- string(b)
	}()
	<-started
	quit <- "test"
	if body := <-respc; body != "done" {
		t.Fatalf("in-flight request got %q", body)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if !stopped {
		t.Fatal("stop not called")
	}
	if _, err := http.Get("http://" + addr + "/"); err == nil {
		t.Fatal("server still accepts connections after shutdown")
	}
}

func toStrings(v any) []string {
	var out []string
	if a, ok := v.([]any); ok {
		for _, x := range a {
			out = append(out, x.(string))
		}
	}
	if len(out) == 0 {
		out = []string{""}
	}
	return out
}
