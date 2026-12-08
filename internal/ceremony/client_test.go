package ceremony

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A contributor whose connection fails now and then still gets through.
func TestSessionRetriesNetworkTrouble(t *testing.T) {
	_, srv := toyCeremony(t)
	target, _ := url.Parse(srv.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	var n atomic.Int32
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Every third request fails: the first by a dropped connection
		// (no answer at all), the rest with a gateway error.
		switch k := n.Add(1); {
		case k == 3:
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			conn.Close()
			return
		case k%3 == 0:
			http.Error(w, "upstream down", http.StatusBadGateway)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer flaky.Close()
	var notes []string
	var mu sync.Mutex
	s := &Session{Base: flaky.URL, Name: "alice", backoff: 10 * time.Millisecond, OnChange: func(p Progress) {
		mu.Lock()
		defer mu.Unlock()
		if p.Note != "" && (len(notes) == 0 || notes[len(notes)-1] != p.Note) {
			notes = append(notes, p.Note)
		}
	}}
	e, err := s.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if e.N != 1 || e.Name != "alice" || len(e.SHA256) != 2 {
		t.Fatalf("entry %+v", e)
	}
	if len(notes) == 0 || !strings.Contains(notes[0], "trying again") {
		t.Fatalf("no retry notice: %q", notes)
	}
	if p := s.Snapshot(); p.Phase != PhaseDone {
		t.Fatalf("phase %v", p.Phase)
	}
}

// A contributor who misses their turn rejoins at the back and contributes.
func TestSessionRejoinsAfterLostTurn(t *testing.T) {
	c, srv := toyCeremony(t)
	c.Slot = 1500 * time.Millisecond
	var calls atomic.Int32
	s := &Session{Base: srv.URL, Name: "bob", MaxRejoins: 2, backoff: 10 * time.Millisecond,
		Contribute: func(raw []byte) ([]byte, string, error) {
			if calls.Add(1) == 1 {
				time.Sleep(2 * time.Second) // asleep through the turn
			}
			return ContributeBytes(raw)
		}}
	e, err := s.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if e.N != 1 || calls.Load() < 2 {
		t.Fatalf("entry %+v after %d contributions", e, calls.Load())
	}
	if p := s.Snapshot(); !strings.Contains(p.Note, "again") {
		t.Fatalf("note %q", p.Note)
	}
}

// Ctrl-C in the queue gives the place back.
func TestSessionLeave(t *testing.T) {
	_, srv := toyCeremony(t)
	a := joinAs(t, srv, "alice")
	headOf(t, srv, "square", a) // alice holds the turn
	ctx, cancel := context.WithCancel(context.Background())
	s := &Session{Base: srv.URL, Name: "bob"}
	done := make(chan error, 1)
	go func() { _, err := s.Run(ctx); done <- err }()
	deadline := time.Now().Add(5 * time.Second)
	for s.Snapshot().Position != 1 {
		if time.Now().After(deadline) {
			t.Fatal("bob never queued")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("run: %v", err)
	}
	s.Leave()
	var st StatusView
	getJSON(http.DefaultClient, "", srv.URL+"/api/status", &st)
	if st.Queue != 0 || st.Current != "alice" {
		t.Fatalf("queue %d current %q", st.Queue, st.Current)
	}
}

// A closed ceremony says so instead of queueing.
func TestSessionClosed(t *testing.T) {
	_, srv := toyCeremony(t)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/close", nil)
	req.Header.Set("X-Admin-Token", "admin")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("close: %v %v", err, resp)
	}
	s := &Session{Base: srv.URL, Name: "carol"}
	if _, err := s.Run(context.Background()); err != ErrClosed {
		t.Fatalf("run: %v", err)
	}
}

// A contributor refuses a state that is not the one in the public log.
func TestSessionRefusesWrongState(t *testing.T) {
	_, srv := toyCeremony(t)
	target, _ := url.Parse(srv.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	// A coordinator that lies: it claims a different last contribution.
	liar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			proxy.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, r)
		var st StatusView
		json.Unmarshal(rec.Body.Bytes(), &st)
		st.Contributions = []Contribution{{N: 1, Name: "x", SHA256: map[string]string{"square": strings.Repeat("ab", 32), "cube": strings.Repeat("cd", 32)}}}
		json.NewEncoder(w).Encode(st)
	}))
	defer liar.Close()
	s := &Session{Base: liar.URL, Name: "alice"}
	if _, err := s.Run(context.Background()); err != ErrWrongState {
		t.Fatalf("run: %v", err)
	}
}

// Someone the operator removes is told so and does not rejoin.
func TestSessionRemoved(t *testing.T) {
	c, srv := toyCeremony(t)
	a := joinAs(t, srv, "alice")
	headOf(t, srv, "square", a)
	s := &Session{Base: srv.URL, Name: "bob", MaxRejoins: 5}
	done := make(chan error, 1)
	go func() { _, err := s.Run(context.Background()); done <- err }()
	deadline := time.Now().Add(5 * time.Second)
	for s.Snapshot().Position != 1 {
		if time.Now().After(deadline) {
			t.Fatal("bob never queued")
		}
		time.Sleep(20 * time.Millisecond)
	}
	v := c.AdminState()
	if len(v.Queue) != 1 || !c.Remove(v.Queue[0].ID) {
		t.Fatalf("remove: %+v", v.Queue)
	}
	if err := <-done; err != ErrRemoved {
		t.Fatalf("run: %v", err)
	}
	if !c.Skip() || len(c.AdminState().Events) == 0 {
		t.Fatal("skip")
	}
}
