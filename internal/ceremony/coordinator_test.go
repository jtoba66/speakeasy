package ceremony

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/consensys/gnark/backend/groth16/bn254/mpcsetup"
	"github.com/consensys/gnark/constraint"
	"github.com/consensys/gnark/frontend"
	r1csb "github.com/consensys/gnark/frontend/cs/r1cs"
)

type cube struct {
	X frontend.Variable
	Y frontend.Variable `gnark:",public"`
}

func (c *cube) Define(api frontend.API) error {
	api.AssertIsEqual(api.Mul(c.X, c.X, c.X), c.Y)
	return nil
}

// toyCeremony sets up a coordinator over two small circuits.
func toyCeremony(t *testing.T) (*Coordinator, *httptest.Server) {
	t.Helper()
	orig := compile
	compile = func(name string) (constraint.ConstraintSystem, error) {
		if name == "square" {
			return frontend.Compile(ecc.BN254.ScalarField(), r1csb.NewBuilder, &square{})
		}
		return frontend.Compile(ecc.BN254.ScalarField(), r1csb.NewBuilder, &cube{})
	}
	t.Cleanup(func() { compile = orig })
	dir := t.TempDir()
	srs := smallSRS(t, 16)
	if _, err := write(filepath.Join(dir, "srs.bin"), &srs); err != nil {
		t.Fatal(err)
	}
	c := &Coordinator{Dir: dir, Circuits: []string{"square", "cube"}, Slot: time.Minute, Admin: "admin"}
	if err := c.Open(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(c.Handler(nil))
	t.Cleanup(srv.Close)
	return c, srv
}

// Two contributors take turns through the coordinator; the resulting
// transcript seals into working keys with the same code seal2 uses.
func TestCoordinatorCeremony(t *testing.T) {
	c, srv := toyCeremony(t)
	quiet := func(string) {}
	done := make(chan error, 2)
	for _, name := range []string{"alice", "bob"} {
		go func(name string) {
			_, err := ContributeRemote(srv.URL, name, quiet)
			done <- err
		}(name)
	}
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	var st StatusView
	getJSON(http.DefaultClient, "", srv.URL+"/api/status", &st)
	if len(st.Contributions) != 2 || st.Contributions[0].SHA256["square"] == "" {
		t.Fatalf("log: %+v", st.Contributions)
	}
	for _, circuit := range c.Circuits {
		k, err := Seal2(c.Dir, circuit, []byte("beacon"))
		if err != nil {
			t.Fatalf("%s: %v", circuit, err)
		}
		_ = k
	}
	// Keys from the transcript prove.
	k, _ := Seal2(c.Dir, "square", []byte("beacon"))
	w, _ := frontend.NewWitness(&square{X: 4, Y: 16}, ecc.BN254.ScalarField())
	proof, err := groth16.Prove(k.CS, k.PK, w)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := w.Public()
	if groth16.Verify(proof, k.VK, pub) != nil {
		t.Fatal("ceremony keys do not verify")
	}
	// A restarted coordinator picks the log back up.
	c2 := &Coordinator{Dir: c.Dir, Circuits: c.Circuits}
	if err := c2.Open(); err != nil || len(c2.log) != 2 {
		t.Fatalf("reopen: %v", err)
	}
}

func joinAs(t *testing.T, srv *httptest.Server, name string) string {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"name": name})
	var out struct{ Token string }
	if err := postJSON(http.DefaultClient, srv.URL+"/api/join", b, &out); err != nil {
		t.Fatal(err)
	}
	return out.Token
}

func headOf(t *testing.T, srv *httptest.Server, circuit, tok string) []byte {
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/head/"+circuit, nil)
	req.Header.Set("X-Ceremony-Token", tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("head: %d %s", resp.StatusCode, buf.String())
	}
	return buf.Bytes()
}

func upload(srv *httptest.Server, circuit, tok string, b []byte) (int, string) {
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/contribute/"+circuit, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Ceremony-Token", tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

func TestCoordinatorRejects(t *testing.T) {
	c, srv := toyCeremony(t)
	a := joinAs(t, srv, "alice")
	b := joinAs(t, srv, "bob")

	// Only the turn holder may download or upload.
	if code, _ := upload(srv, "square", b, []byte("x")); code != http.StatusForbidden {
		t.Fatalf("out-of-turn upload: %d", code)
	}
	head := headOf(t, srv, "square", a)
	// Re-uploading the head unchanged (no contribution) is refused.
	if code, msg := upload(srv, "square", a, head); code != http.StatusUnprocessableEntity {
		t.Fatalf("unchanged state accepted: %d %s", code, msg)
	}
	// Garbage is refused.
	if code, _ := upload(srv, "square", a, []byte("garbage")); code != http.StatusUnprocessableEntity {
		t.Fatalf("garbage accepted: %d", code)
	}
	// A contribution built on a different starting point is refused.
	other := new(mpcsetup.Phase2)
	r, _ := r1cs("square")
	srs := smallSRS(t, 16)
	other.Initialize(r, &srs)
	other.Contribute()
	var ob bytes.Buffer
	other.WriteTo(&ob)
	if code, _ := upload(srv, "square", a, ob.Bytes()); code != http.StatusUnprocessableEntity {
		t.Fatalf("contribution on a foreign SRS accepted: %d", code)
	}
	// A turn that runs out passes to the next contributor.
	c.mu.Lock()
	c.until = time.Now().Add(-time.Second)
	c.mu.Unlock()
	var st StatusView
	getJSON(http.DefaultClient, b, srv.URL+"/api/status", &st)
	if st.Position != 0 || st.Current != "bob" {
		t.Fatalf("turn did not pass to bob: %+v", st)
	}
	getJSON(http.DefaultClient, a, srv.URL+"/api/status", &st)
	if st.Position != -1 {
		t.Fatal("alice still queued after her turn expired")
	}
	// One address may hold only a few seats.
	for i := 0; i < 5; i++ {
		var out struct{ Token string }
		if err := postJSON(http.DefaultClient, srv.URL+"/api/join", []byte(`{"name":"flood"}`), &out); err != nil {
			if i < 2 {
				t.Fatalf("seat %d refused: %v", i, err)
			}
			break
		}
		if i == 4 {
			t.Fatal("per-address seat cap not enforced")
		}
	}
	// A holder who never starts forfeits after the idle grace.
	c.mu.Lock()
	c.turn.started = time.Now().Add(-c.IdleGrace - time.Second)
	c.turn.active = false
	before := c.turn.name
	c.advance(time.Now())
	after := ""
	if c.turn != nil {
		after = c.turn.name
	}
	c.mu.Unlock()
	if after == before {
		t.Fatal("idle holder kept the turn")
	}
	// Names are checked; closing needs the admin token.
	if err := postJSON(http.DefaultClient, srv.URL+"/api/join", []byte(`{"name":"`+strings.Repeat("x", 65)+`"}`), &struct{}{}); err == nil {
		t.Fatal("long name accepted")
	}
	req, _ := http.NewRequest("POST", srv.URL+"/api/close", nil)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusForbidden {
		t.Fatal("closed without the admin token")
	}
	req.Header.Set("X-Admin-Token", "admin")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusOK {
		t.Fatal("admin could not close")
	}
	if err := postJSON(http.DefaultClient, srv.URL+"/api/join", []byte(`{"name":"carol"}`), &struct{}{}); err == nil {
		t.Fatal("joined a closed ceremony")
	}
	// The transcript is public.
	if resp, _ := http.Get(srv.URL + "/transcript/square/" + initFile); resp.StatusCode != 200 {
		t.Fatal("transcript not served")
	}
	if resp, _ := http.Get(srv.URL + "/transcript/square/..%2Fsrs.bin"); resp.StatusCode == 200 {
		t.Fatal("path traversal in transcript")
	}
}
