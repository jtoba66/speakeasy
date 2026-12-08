package ceremony

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	groth16bn254 "github.com/consensys/gnark/backend/groth16/bn254"
)

// A ceremony with a plan closes by itself at the announced time, stays
// closed after a restart, and keeps its plan.
func TestPlanClosesOnTime(t *testing.T) {
	c, srv := toyCeremony(t)
	plan, err := NewPlan(time.Now().Add(3*time.Second), 1, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Beacon.Time.Before(plan.ClosesAt.Add(time.Hour)) {
		t.Fatalf("beacon %s is not an hour after the close %s", plan.Beacon.Time, plan.ClosesAt)
	}
	c.Plan = plan
	if err := c.openPlan(); err != nil {
		t.Fatal(err)
	}
	var st StatusView
	getJSON(http.DefaultClient, "", srv.URL+"/api/status", &st)
	if st.Plan == nil || len(st.Plan.Start) != 2 || st.Plan.SRS == "" || !st.Open {
		t.Fatalf("status plan %+v open %v", st.Plan, st.Open)
	}
	// The starting state served to the first contributor is the announced one.
	tok := joinAs(t, srv, "alice")
	if got := sha(headOf(t, srv, "square", tok)); got != st.Plan.Start["square"] {
		t.Fatalf("start %s, announced %s", got, st.Plan.Start["square"])
	}
	time.Sleep(time.Until(plan.ClosesAt) + 100*time.Millisecond)
	getJSON(http.DefaultClient, "", srv.URL+"/api/status", &st)
	if st.Open || st.Closed == nil || !strings.Contains(st.Closed.Why, "closing time") {
		t.Fatalf("after the closing time: open %v closed %+v", st.Open, st.Closed)
	}
	b, _ := json.Marshal(map[string]string{"name": "late"})
	if err := postJSON(http.DefaultClient, srv.URL+"/api/join", b, &struct{}{}); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("late join: %v", err)
	}
	// A restart keeps it closed and refuses a different plan.
	c2 := &Coordinator{Dir: c.Dir, Circuits: c.Circuits}
	if err := c2.Open(); err != nil || !c2.closed || c2.plan == nil {
		t.Fatalf("reopen: %v closed %v", err, c2.closed)
	}
	other, _ := NewPlan(time.Now().Add(time.Hour), 5, time.Hour)
	c3 := &Coordinator{Dir: c.Dir, Circuits: c.Circuits, Plan: other}
	if err := c3.Open(); err == nil || !strings.Contains(err.Error(), "cannot change") {
		t.Fatalf("changed plan accepted: %v", err)
	}
}

func TestAnnouncedBeaconRefusals(t *testing.T) {
	c, srv := toyCeremony(t)
	ctx := context.Background()
	if _, _, err := AnnouncedBeacon(ctx, c.Dir); err == nil || !strings.Contains(err.Error(), "no plan") {
		t.Fatalf("no plan: %v", err)
	}
	c.Plan, _ = NewPlan(time.Now().Add(time.Hour), 2, time.Hour)
	if err := c.openPlan(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := AnnouncedBeacon(ctx, c.Dir); err == nil || !strings.Contains(err.Error(), "still open") {
		t.Fatalf("open: %v", err)
	}
	if _, err := ContributeRemote(srv.URL, "alice", func(string) {}); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/close", nil)
	req.Header.Set("X-Admin-Token", "admin")
	http.DefaultClient.Do(req)
	if _, _, err := AnnouncedBeacon(ctx, c.Dir); err == nil || !strings.Contains(err.Error(), "requires at least 2") {
		t.Fatalf("too few: %v", err)
	}
	// A beacon file for another round is refused.
	plan, _ := LoadPlan(c.Dir)
	writeJSONFile(filepath.Join(c.Dir, beaconFile), &Beacon{Round: 1000, ChainHash: DrandChainHash, Signature: round1000Sig, Randomness: round1000Rand})
	if _, err := VerifyBeaconFile(c.Dir, plan); err == nil || !strings.Contains(err.Error(), "announced round") {
		t.Fatalf("wrong round: %v", err)
	}
	// The right round verifies.
	plan.Beacon.Round = 1000
	if b, err := VerifyBeaconFile(c.Dir, plan); err != nil || b.Randomness != round1000Rand {
		t.Fatalf("beacon file: %v", err)
	}
	os.Remove(filepath.Join(c.Dir, beaconFile))
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// Keys whose delta equals gamma (a skipped phase 2) are refused.
func TestCheckKeys(t *testing.T) {
	c, srv := toyCeremony(t)
	if _, err := ContributeRemote(srv.URL, "alice", func(string) {}); err != nil {
		t.Fatal(err)
	}
	k, err := Seal2(c.Dir, "square", []byte("beacon"))
	if err != nil {
		t.Fatal(err)
	}
	vk := k.VK.(*groth16bn254.VerifyingKey)
	vk.G2.Delta = vk.G2.Gamma
	if err := CheckKeys(vk); err == nil {
		t.Fatal("accepted delta = gamma")
	}
}

// The transcript audit catches a swapped file, and the announced starting
// state can be recomputed from the circuit and srs.bin.
func TestAuditFiles(t *testing.T) {
	c, srv := toyCeremony(t)
	c.Plan, _ = NewPlan(time.Now().Add(time.Hour), 1, time.Hour)
	if err := c.openPlan(); err != nil {
		t.Fatal(err)
	}
	if _, err := ContributeRemote(srv.URL, "alice", func(string) {}); err != nil {
		t.Fatal(err)
	}
	plan, log, err := AuditFiles(c.Dir, c.Circuits)
	if err != nil || plan == nil || len(log) != 1 {
		t.Fatalf("audit: %v", err)
	}
	for _, circuit := range c.Circuits {
		h, err := StartHash(c.Dir, circuit)
		if err != nil || h != plan.Start[circuit] {
			t.Fatalf("%s start %s, announced %s (%v)", circuit, h, plan.Start[circuit], err)
		}
	}
	f := filepath.Join(c.Dir, "square", "0001.ph2")
	raw, _ := os.ReadFile(f)
	raw[len(raw)-1] ^= 1
	os.WriteFile(f, raw, 0o644)
	if _, _, err := AuditFiles(c.Dir, c.Circuits); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("tampered file: %v", err)
	}
}

// With OpenFor, the closing time counts from when the ceremony opens, and
// the beacon keeps its delay after the close.
func TestPlanOpenFor(t *testing.T) {
	c, _ := toyCeremony(t)
	plan, err := NewPlan(time.Now().Add(time.Minute), 1, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	c.Plan, c.OpenFor = plan, time.Hour
	if err := c.openPlan(); err != nil {
		t.Fatal(err)
	}
	if d := time.Until(c.plan.ClosesAt); d < 59*time.Minute || d > time.Hour {
		t.Fatalf("closes in %s, want about an hour", d)
	}
	if c.plan.Beacon.Time.Before(c.plan.ClosesAt.Add(5 * time.Minute)) {
		t.Fatalf("beacon %s is less than 5 minutes after the close %s", c.plan.Beacon.Time, c.plan.ClosesAt)
	}
}
