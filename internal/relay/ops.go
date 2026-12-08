package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Operating a relayer: health checks, metrics, low-balance alerts and a
// graceful shutdown. Everything here is about the relayer itself; none of
// it records who asked for what. Metrics are counters and gauges with no
// addresses, IPs, nullifiers or per-request timestamps, and are served on
// a separate (by default local) listener so only the operator sees them.

// Metrics holds counters and gauges in the Prometheus text format.
type Metrics struct {
	mu     sync.Mutex
	vals   map[string]float64 // "name{labels}" -> value
	kinds  map[string]string  // name -> counter | gauge
	help   map[string]string
	starts time.Time
}

// NewMetrics returns an empty registry.
func NewMetrics() *Metrics {
	return &Metrics{vals: map[string]float64{}, kinds: map[string]string{}, help: map[string]string{}, starts: time.Now()}
}

// Stats is the process-wide registry the handlers report to.
var Stats = NewMetrics()

var metricHelp = map[string][2]string{
	"speakeasy_relay_requests_total":           {"counter", "HTTP requests by route and status code."},
	"speakeasy_relay_submissions_total":        {"counter", "Transactions submitted on chain, by kind (withdraw, batch, vault)."},
	"speakeasy_relay_submit_failures_total":    {"counter", "Submissions that failed on chain or at the node, by kind."},
	"speakeasy_relay_notes_total":              {"counter", "Withdrawals or vault transactions carried, by kind."},
	"speakeasy_relay_fees_ugnot_total":         {"counter", "Fees earned, in ugnot, by kind."},
	"speakeasy_relay_gas_used_total":           {"counter", "Gas used by submitted transactions, by kind."},
	"speakeasy_relay_inserted_total":           {"counter", "Queued deposits inserted into the tree, by realm."},
	"speakeasy_relay_insert_errors_total":      {"counter", "Inserter rounds that failed, by realm."},
	"speakeasy_relay_last_insert_timestamp":    {"gauge", "Unix time of the last successful insertion, by realm."},
	"speakeasy_relay_balance_ugnot":            {"gauge", "The relayer account's balance, in ugnot."},
	"speakeasy_relay_ready":                    {"gauge", "1 when every readiness check passes."},
	"speakeasy_relay_check_ok":                 {"gauge", "1 when the named readiness check passes."},
	"speakeasy_relay_uptime_seconds":           {"gauge", "Seconds since the relayer started."},
	"speakeasy_relay_mix_queue":                {"gauge", "Requests waiting for the next mixing round."},
	"speakeasy_relay_low_balance_alerts_total": {"counter", "Low-balance alerts raised."},
}

func (m *Metrics) key(name string, labels ...string) string {
	if h, ok := metricHelp[name]; ok {
		m.kinds[name], m.help[name] = h[0], h[1]
	}
	if len(labels) == 0 {
		return name
	}
	var b strings.Builder
	b.WriteString(name + "{")
	for i := 0; i+1 < len(labels); i += 2 {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "%s=%q", labels[i], labels[i+1])
	}
	b.WriteString("}")
	return b.String()
}

// Add increments a counter; labels are name, value pairs.
func (m *Metrics) Add(name string, v float64, labels ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.vals[m.key(name, labels...)] += v
}

// Set sets a gauge.
func (m *Metrics) Set(name string, v float64, labels ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.vals[m.key(name, labels...)] = v
}

// Get reads a value (tests, status).
func (m *Metrics) Get(name string, labels ...string) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.vals[m.key(name, labels...)]
}

// WriteText writes every metric in the Prometheus text exposition format.
func (m *Metrics) WriteText(w io.Writer) {
	m.Set("speakeasy_relay_uptime_seconds", time.Since(m.starts).Truncate(time.Second).Seconds())
	mix.mu.Lock()
	q := len(mix.queue)
	mix.mu.Unlock()
	m.Set("speakeasy_relay_mix_queue", float64(q))
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]string, 0, len(m.vals))
	for k := range m.vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	done := map[string]bool{}
	for _, k := range keys {
		name, _, _ := strings.Cut(k, "{")
		if !done[name] {
			done[name] = true
			if h := m.help[name]; h != "" {
				fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, h, name, m.kinds[name])
			}
		}
		fmt.Fprintf(w, "%s %v\n", k, m.vals[k])
	}
}

// Instrument counts requests by route and status code. Routes outside the
// relayer's API are counted as "other", so scanners cannot grow the series.
func Instrument(h http.Handler) http.Handler {
	routes := map[string]bool{"/v1/info": true, "/v1/withdraw": true, "/v1/withdraw/batch": true,
		"/v1/vault/info": true, "/v1/vault/transact": true, "/v1/vault/swap": true, "/healthz": true, "/readyz": true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, code: http.StatusOK}
		h.ServeHTTP(rec, r)
		route := r.URL.Path
		if !routes[route] {
			route = "other"
		}
		Stats.Add("speakeasy_relay_requests_total", 1, "route", route, "code", fmt.Sprint(rec.code))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}

// submitted records a successful submission.
func submitted(kind string, notes int, fee, gas int64) {
	Stats.Add("speakeasy_relay_submissions_total", 1, "kind", kind)
	Stats.Add("speakeasy_relay_notes_total", float64(notes), "kind", kind)
	Stats.Add("speakeasy_relay_fees_ugnot_total", float64(fee), "kind", kind)
	Stats.Add("speakeasy_relay_gas_used_total", float64(gas), "kind", kind)
}

func submitFailed(kind string) { Stats.Add("speakeasy_relay_submit_failures_total", 1, "kind", kind) }

// Checker is what the health checks need from the chain.
type Checker interface {
	Ping() error
	AccountBalance(addr string) (int64, error)
	CheckVK(circuit, localDigest string) error
}

// VKCheck names a verifying key the relayer depends on and its digest.
type VKCheck struct {
	Client  Checker
	Circuit string
	Digest  string
}

// Health runs the readiness checks: the node answers and serves the right
// chain, the deployed realms still use the relayer's verifying keys, and
// the relayer holds at least MinBalance ugnot to pay gas.
type Health struct {
	Client     Checker
	Address    string
	MinBalance int64
	VKs        []VKCheck
	// Alert, when set, is called when the balance first drops below
	// MinBalance (and again once it recovered and dropped again).
	Alert func(msg string)

	mu      sync.Mutex
	last    time.Time
	report  Readiness
	low     bool
	running bool
}

// Readiness is the result of one round of checks.
type Readiness struct {
	Ready   bool              `json:"ready"`
	Checks  map[string]string `json:"checks"` // name -> "ok" or the failure
	Balance int64             `json:"balance_ugnot"`
	At      time.Time         `json:"checked_at"`
}

// Check runs the checks, at most once every 10 seconds (cached between).
func (h *Health) Check() Readiness {
	h.mu.Lock()
	if !h.last.IsZero() && time.Since(h.last) < 10*time.Second {
		r := h.report
		h.mu.Unlock()
		return r
	}
	h.mu.Unlock()
	return h.run()
}

func (h *Health) run() Readiness {
	r := Readiness{Ready: true, Checks: map[string]string{}, At: time.Now().UTC()}
	set := func(name string, err error) {
		ok := 1.0
		if err != nil {
			r.Ready, ok = false, 0
			r.Checks[name] = err.Error()
		} else {
			r.Checks[name] = "ok"
		}
		Stats.Set("speakeasy_relay_check_ok", ok, "check", name)
	}
	nodeErr := h.Client.Ping()
	set("node", nodeErr)
	if nodeErr == nil {
		for _, v := range h.VKs {
			set("vk_"+v.Circuit, v.Client.CheckVK(v.Circuit, v.Digest))
		}
		bal, err := h.Client.AccountBalance(h.Address)
		if err == nil {
			r.Balance = bal
			Stats.Set("speakeasy_relay_balance_ugnot", float64(bal))
			if bal < h.MinBalance {
				err = fmt.Errorf("balance %d ugnot is below the minimum %d ugnot: top up %s", bal, h.MinBalance, h.Address)
			}
		}
		set("balance", err)
		h.noteBalance(err == nil || r.Balance >= h.MinBalance, r.Balance)
	}
	if r.Ready {
		Stats.Set("speakeasy_relay_ready", 1)
	} else {
		Stats.Set("speakeasy_relay_ready", 0)
	}
	h.mu.Lock()
	h.last, h.report = time.Now(), r
	h.mu.Unlock()
	return r
}

// noteBalance raises an alert on the transition into low balance.
func (h *Health) noteBalance(ok bool, bal int64) {
	h.mu.Lock()
	fire := !ok && !h.low
	h.low = !ok
	h.mu.Unlock()
	if !fire {
		return
	}
	msg := fmt.Sprintf("speakeasy relayer %s: balance %d ugnot is below the minimum %d ugnot; top it up or withdrawals will start failing", h.Address, bal, h.MinBalance)
	log.Printf("ALERT: %s", msg)
	Stats.Add("speakeasy_relay_low_balance_alerts_total", 1)
	if h.Alert != nil {
		h.Alert(msg)
	}
}

// Watch re-runs the checks every interval until ctx ends, so metrics and
// alerts stay current without any HTTP traffic.
func (h *Health) Watch(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		r := h.run()
		if !r.Ready {
			log.Printf("relay: not ready: %v", failing(r))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func failing(r Readiness) string {
	var out []string
	for k, v := range r.Checks {
		if v != "ok" {
			out = append(out, k+": "+v)
		}
	}
	sort.Strings(out)
	return strings.Join(out, "; ")
}

// Register adds /healthz (the process is up) and /readyz (the relayer can
// serve: 200 or 503). The public answer names failing checks but not the
// balance; the full report, with the balance, is on the ops listener.
func (h *Health) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		rep := h.Check()
		pub := map[string]any{"ready": rep.Ready}
		if !rep.Ready {
			var names []string
			for k, v := range rep.Checks {
				if v != "ok" {
					names = append(names, k)
				}
			}
			sort.Strings(names)
			pub["failing"] = names
		}
		code := http.StatusOK
		if !rep.Ready {
			code = http.StatusServiceUnavailable
		}
		writeJSON(w, code, pub)
	})
}

// OpsHandler serves /metrics and /status (the full readiness report) for
// the operator.
func OpsHandler(h *Health) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		Stats.WriteText(w)
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, h.Check())
	})
	return mux
}

// WebhookAlert posts {"text": msg} to url (Slack, Mattermost, Discord's
// /slack endpoint and most chat tools accept it).
func WebhookAlert(url string) func(string) {
	return func(msg string) {
		body, _ := json.Marshal(map[string]string{"text": msg})
		c := &http.Client{Timeout: 10 * time.Second}
		resp, err := c.Post(url, "application/json", bytes.NewReader(body))
		if err != nil {
			log.Printf("relay: alert webhook: %v", err)
			return
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			log.Printf("relay: alert webhook: HTTP %d", resp.StatusCode)
		}
	}
}

// Serve runs the HTTP servers until SIGINT or SIGTERM, then stops taking
// new requests, lets in-flight ones finish (including a pending mixing
// round) for up to grace, and calls stop (which ends background loops).
func Serve(servers []*http.Server, grace time.Duration, stop func()) error {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sig)
	quit := make(chan string, 1)
	go func() { quit <- (<-sig).String() }()
	return ServeUntil(servers, grace, stop, quit)
}

// ServeUntil is Serve, stopping when quit delivers a reason.
func ServeUntil(servers []*http.Server, grace time.Duration, stop func(), quit <-chan string) error {
	errc := make(chan error, len(servers))
	for _, s := range servers {
		s := s
		go func() {
			ln, err := net.Listen("tcp", s.Addr)
			if err != nil {
				errc <- err
				return
			}
			if err := s.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}
	var err error
	select {
	case why := <-quit:
		log.Printf("relay: %s: finishing in-flight requests (up to %s), then exiting", why, grace)
	case err = <-errc:
	}
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	// Stop accepting, then submit any waiting mixing round at once while
	// the servers wait for in-flight requests.
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, s := range servers {
		wg.Add(1)
		go func(s *http.Server) {
			defer wg.Done()
			if e := s.Shutdown(ctx); e != nil {
				mu.Lock()
				if err == nil {
					err = fmt.Errorf("relay: shutdown: %w", e)
				}
				mu.Unlock()
			}
		}(s)
	}
	if mixing() {
		FlushMix()
	}
	wg.Wait()
	if stop != nil {
		stop()
	}
	if err == nil {
		log.Printf("relay: stopped cleanly")
	}
	return err
}
