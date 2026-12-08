package ceremony

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/consensys/gnark/backend/groth16/bn254/mpcsetup"
)

// Coordinator runs a phase 2 ceremony over HTTP: contributors join a
// queue, take turns, download the latest state of every circuit, add their
// randomness (in the browser or with the CLI), and upload the results.
// Every upload is verified against the chain before it is accepted, so a
// broken or malicious contribution is refused on arrival. Accepted
// contributions are written as <dir>/<circuit>/NNNN.ph2, the same layout
// `speakeasy ceremony seal2` reads, and logged publicly in <dir>/log.json.
type Coordinator struct {
	Dir      string
	Circuits []string
	Slot     time.Duration // how long a contributor holds their turn
	MaxBytes int64         // upload size limit per circuit
	Admin    string        // token for POST /api/close ("" disables it)
	// IdleGrace is how long a turn holder has to start downloading before
	// the turn is forfeited; SeatsPerIP bounds queue flooding.
	IdleGrace  time.Duration
	SeatsPerIP int
	// Plan is the announcement for a new ceremony (closing time, minimum
	// contributions, beacon round). It is written to plan.json on the first
	// start and can never change; later starts read it from there.
	Plan *Plan
	// OpenFor, when set with a new Plan, moves its closing time (and beacon
	// round) to OpenFor after the ceremony actually opens, so the time spent
	// preparing the circuits' starting states does not shorten it.
	OpenFor time.Duration
	// Installer is the one-line terminal install command shown on the
	// pages ("" hides it); set from the release's BASE_URL.
	Installer string

	mu       sync.Mutex
	log      []Contribution
	queue    []*seat
	byToken  map[string]*seat
	turn     *seat     // current contributor
	until    time.Time // their deadline
	staged   map[string][]byte
	closed   bool
	plan     *Plan
	closing  *Closed
	ev       events
	removed  map[string]bool // tokens the operator removed: told so, not requeued
	since    time.Time
	rejected int
}

// Contribution is one accepted entry in the public log.
type Contribution struct {
	N      int               `json:"n"`
	Name   string            `json:"name"`
	Time   time.Time         `json:"time"`
	SHA256 map[string]string `json:"sha256"` // per circuit, of the uploaded file
}

type seat struct {
	token, name, ip string
	joined          time.Time
	started         time.Time // turn start
	active          bool      // downloaded a head file this turn
	uploading       bool      // an upload is being verified
}

const logFile = "log.json"

// Open loads the log and prepares every circuit's starting state.
func (c *Coordinator) Open() error {
	if c.Slot == 0 {
		c.Slot = 30 * time.Minute
	}
	if c.IdleGrace == 0 {
		c.IdleGrace = 3 * time.Minute
	}
	if c.SeatsPerIP == 0 {
		c.SeatsPerIP = 3
	}
	c.byToken = map[string]*seat{}
	c.staged = map[string][]byte{}
	c.since = time.Now().UTC()
	c.removed = map[string]bool{}
	if raw, err := os.ReadFile(filepath.Join(c.Dir, logFile)); err == nil {
		if err := json.Unmarshal(raw, &c.log); err != nil {
			return fmt.Errorf("ceremony: %s: %w", logFile, err)
		}
	}
	for _, circuit := range c.Circuits {
		if _, err := Head(c.Dir, circuit); err != nil {
			return err
		}
		// Uploads are the same size as the state they build on; bound them.
		if c.MaxBytes == 0 {
			hf, err := HeadFile(c.Dir, circuit)
			if err != nil {
				return err
			}
			st, err := os.Stat(hf)
			if err != nil {
				return err
			}
			if lim := st.Size() + st.Size()/10 + 1<<20; lim > c.MaxBytes {
				c.MaxBytes = lim
			}
		}
		n, err := files(filepath.Join(c.Dir, circuit), "ph2")
		if err != nil {
			return err
		}
		if len(n) != len(c.log) {
			return fmt.Errorf("ceremony: %s has %d contributions but the log has %d", circuit, len(n), len(c.log))
		}
	}
	return c.openPlan()
}

// openPlan loads or writes the announcement and the closing record.
func (c *Coordinator) openPlan() error {
	saved, err := LoadPlan(c.Dir)
	if err != nil {
		return err
	}
	switch {
	case saved != nil && c.Plan != nil:
		if !saved.ClosesAt.Equal(c.Plan.ClosesAt) || saved.MinContributions != c.Plan.MinContributions || saved.Beacon.Round != c.Plan.Beacon.Round {
			return fmt.Errorf("ceremony: %s already announces closing at %s, %d contributions, drand round %d; an announced plan cannot change (start without the schedule flags to use it)",
				planFile, saved.ClosesAt.Format(time.RFC3339), saved.MinContributions, saved.Beacon.Round)
		}
		c.plan = saved
	case saved != nil:
		c.plan = saved
	case c.Plan != nil:
		if len(c.log) > 0 {
			return errors.New("ceremony: a plan must be announced before the first contribution")
		}
		p := *c.Plan
		if c.OpenFor > 0 {
			np, err := NewPlan(time.Now().Add(c.OpenFor), p.MinContributions, p.Beacon.Time.Sub(p.ClosesAt))
			if err != nil {
				return err
			}
			p = *np
		}
		p.Announced = time.Now().UTC()
		p.Start = map[string]string{}
		for _, circuit := range c.Circuits {
			h, err := fileSHA256(filepath.Join(c.Dir, circuit, initFile))
			if err != nil {
				return err
			}
			p.Start[circuit] = h
		}
		if p.SRS, err = fileSHA256(filepath.Join(c.Dir, "srs.bin")); err != nil {
			return err
		}
		if err := writeJSONFile(filepath.Join(c.Dir, planFile), &p); err != nil {
			return err
		}
		c.plan = &p
	}
	if c.closing, err = LoadClosed(c.Dir); err != nil {
		return err
	}
	c.closed = c.closing != nil
	return nil
}

// markClosed stops new turns for good. The holder of the current turn may
// finish it. Callers hold c.mu.
func (c *Coordinator) markClosed(why string) {
	if c.closed {
		return
	}
	c.closed = true
	c.queue = nil
	c.closing = &Closed{Time: time.Now().UTC(), Contributions: len(c.log), Why: why}
	if err := writeJSONFile(filepath.Join(c.Dir, closedFile), c.closing); err != nil {
		c.event("error", "could not record the close: %v", err)
	}
	c.event("closed", "closed (%s) with %d contributions", why, len(c.log))
}

// Handler serves the API, the public transcript and (from web) the page.
func (c *Coordinator) Handler(web http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", c.status)
	mux.HandleFunc("POST /api/join", c.join)
	mux.HandleFunc("POST /api/leave", c.leave)
	mux.HandleFunc("GET /api/head/{circuit}", c.head)
	mux.HandleFunc("POST /api/contribute/{circuit}", c.contribute)
	c.adminHandlers(mux)
	// The transcript is public: anyone can download it and re-verify.
	mux.HandleFunc("GET /transcript/{circuit}/{file}", func(w http.ResponseWriter, r *http.Request) {
		circuit, file := r.PathValue("circuit"), r.PathValue("file")
		if !c.known(circuit) || !(strings.HasSuffix(file, ".ph2") || file == initFile) || strings.ContainsAny(file, `/\`) {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(c.Dir, circuit, file))
	})
	mux.HandleFunc("GET /transcript/log.json", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(c.Dir, logFile))
	})
	for _, f := range []string{planFile, closedFile, beaconFile} {
		mux.HandleFunc("GET /transcript/"+f, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFile(w, r, filepath.Join(c.Dir, f))
		})
	}
	mux.HandleFunc("GET /transcript/srs.bin", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(c.Dir, "srs.bin"))
	})
	if web != nil {
		mux.Handle("/", web)
	}
	return mux
}

func (c *Coordinator) known(circuit string) bool {
	for _, k := range c.Circuits {
		if k == circuit {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// advance hands the turn to the next contributor when the current one is
// done or out of time. Callers hold c.mu.
func (c *Coordinator) advance(now time.Time) {
	if c.plan != nil && !c.closed && !now.Before(c.plan.ClosesAt) {
		c.markClosed("the announced closing time passed")
	}
	if c.turn != nil && now.Before(c.until) {
		// A holder who never starts downloading forfeits early, so an
		// absent contributor cannot block the queue for a whole slot.
		if c.turn.active || c.turn.uploading || now.Sub(c.turn.started) < c.IdleGrace {
			return
		}
	}
	if c.turn != nil {
		c.event("timeout", "%s ran out of time", c.turn.name)
		delete(c.byToken, c.turn.token)
		c.turn = nil
		c.staged = map[string][]byte{}
	}
	if len(c.queue) > 0 && !c.closed {
		c.turn, c.queue = c.queue[0], c.queue[1:]
		c.until = now.Add(c.Slot)
		c.turn.started = now
		c.event("turn", "%s's turn started", c.turn.name)
		c.staged = map[string][]byte{}
	}
}

// endTurn finishes the current turn and starts the next. Callers hold c.mu.
func (c *Coordinator) endTurn() {
	if c.turn != nil {
		delete(c.byToken, c.turn.token)
	}
	c.turn = nil
	c.staged = map[string][]byte{}
	c.advance(time.Now())
}

// StatusView is GET /api/status.
type StatusView struct {
	Circuits      []string       `json:"circuits"`
	Contributions []Contribution `json:"contributions"`
	Queue         int            `json:"queue"`
	Open          bool           `json:"open"`
	Current       string         `json:"current,omitempty"`
	// With the X-Ceremony-Token header: your place (0 = your turn now, -1 = not queued, -2 =
	// removed by the coordinator) and,
	// on your turn, the deadline and which circuits you have uploaded.
	Position int       `json:"position"`
	Deadline time.Time `json:"deadline,omitempty"`
	Uploaded []string  `json:"uploaded,omitempty"`
	// The announcement and, once closed, the closing record.
	Plan      *Plan   `json:"plan,omitempty"`
	Closed    *Closed `json:"closed,omitempty"`
	Installer string  `json:"installer,omitempty"`
}

func (c *Coordinator) status(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.advance(time.Now())
	v := StatusView{Circuits: c.Circuits, Contributions: c.log, Queue: len(c.queue), Open: !c.closed, Position: -1, Plan: c.plan, Closed: c.closing, Installer: c.Installer}
	if v.Contributions == nil {
		v.Contributions = []Contribution{}
	}
	if c.turn != nil {
		v.Current = c.turn.name
	}
	if tok := token(r); tok != "" {
		if c.turn != nil && tok == c.turn.token {
			v.Position, v.Deadline = 0, c.until
			for k := range c.staged {
				v.Uploaded = append(v.Uploaded, k)
			}
		} else if c.removed[tok] {
			v.Position = -2
		} else {
			for i, s := range c.queue {
				if s.token == tok {
					v.Position = i + 1
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, v)
}

func cleanName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 64 {
		return "", errors.New("name must be 1 to 64 characters")
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return "", errors.New("name has unprintable characters")
		}
	}
	return s, nil
}

func (c *Coordinator) join(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "malformed request")
		return
	}
	name, err := cleanName(req.Name)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		fail(w, http.StatusInternalServerError, "no randomness")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.advance(time.Now())
	if c.closed {
		fail(w, http.StatusGone, "the ceremony is closed")
		return
	}
	if len(c.queue) >= 1000 {
		fail(w, http.StatusServiceUnavailable, "the queue is full; try later")
		return
	}
	ip := clientIP(r)
	mine := 0
	for _, s := range c.queue {
		if s.ip == ip {
			mine++
		}
	}
	if c.turn != nil && c.turn.ip == ip {
		mine++
	}
	if mine >= c.SeatsPerIP {
		fail(w, http.StatusTooManyRequests, "too many seats from this address")
		return
	}
	s := &seat{token: hex.EncodeToString(b[:]), name: name, ip: ip, joined: time.Now()}
	c.queue = append(c.queue, s)
	c.byToken[s.token] = s
	c.advance(time.Now())
	pos := 0
	if c.turn != s {
		pos = len(c.queue)
	}
	c.event("join", "%s joined the line (position %d)", name, pos)
	writeJSON(w, http.StatusOK, map[string]any{"token": s.token, "position": pos})
}

func (c *Coordinator) leave(w http.ResponseWriter, r *http.Request) {
	tok := token(r)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.turn != nil && c.turn.token == tok {
		c.event("left", "%s gave up their turn", c.turn.name)
		c.endTurn()
	}
	for i, s := range c.queue {
		if s.token == tok {
			c.queue = append(c.queue[:i], c.queue[i+1:]...)
			c.event("left", "%s left the line", s.name)
			break
		}
	}
	delete(c.byToken, tok)
	writeJSON(w, http.StatusOK, map[string]any{})
}

// onTurn checks that tok holds the current turn. Callers hold c.mu.
func (c *Coordinator) onTurn(tok string) bool {
	c.advance(time.Now())
	return c.turn != nil && tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(c.turn.token)) == 1
}

// token reads the contributor's token: from a header, so it never lands
// in access logs, or (older clients) the query string.
func token(r *http.Request) string {
	// Only a header: a token in the URL ends up in logs and history.
	return r.Header.Get("X-Ceremony-Token")
}

func clientIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func (c *Coordinator) head(w http.ResponseWriter, r *http.Request) {
	circuit := r.PathValue("circuit")
	c.mu.Lock()
	ok := c.known(circuit) && c.onTurn(token(r))
	if ok {
		c.turn.active = true
	}
	path, err := HeadFile(c.Dir, circuit)
	c.mu.Unlock()
	if !ok {
		fail(w, http.StatusForbidden, "not your turn")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, path)
}

func (c *Coordinator) contribute(w http.ResponseWriter, r *http.Request) {
	circuit, tok := r.PathValue("circuit"), token(r)
	c.mu.Lock()
	ok := c.known(circuit) && c.onTurn(tok)
	if ok && c.turn.uploading {
		c.mu.Unlock()
		fail(w, http.StatusConflict, "an upload is already being verified; one at a time")
		return
	}
	if ok {
		c.turn.uploading, c.turn.active = true, true
		holder := c.turn
		defer func() {
			c.mu.Lock()
			holder.uploading = false
			c.mu.Unlock()
		}()
	}
	c.mu.Unlock()
	if !ok {
		fail(w, http.StatusForbidden, "not your turn")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, c.MaxBytes))
	if err != nil {
		fail(w, http.StatusBadRequest, "upload failed or too large")
		return
	}
	// Verify outside the lock: it takes a while for large circuits.
	if err := verifyNext(c.Dir, circuit, raw); err != nil {
		c.mu.Lock()
		c.rejected++
		c.mu.Unlock()
		c.event("rejected", "rejected a %s upload: %v", circuit, err)
		fail(w, http.StatusUnprocessableEntity, "contribution rejected: "+err.Error())
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.onTurn(tok) {
		fail(w, http.StatusForbidden, "your turn ended before the upload was verified")
		return
	}
	c.staged[circuit] = raw
	if len(c.staged) < len(c.Circuits) {
		c.event("upload", "%s's %s upload verified", c.turn.name, circuit)
		writeJSON(w, http.StatusOK, map[string]any{"accepted": circuit, "remaining": len(c.Circuits) - len(c.staged)})
		return
	}
	entry, err := c.commit()
	if err != nil {
		c.event("error", "could not save a contribution: %v", err)
		fail(w, http.StatusInternalServerError, "could not save the contribution")
		return
	}
	c.event("accepted", "contribution #%d by %s accepted", entry.N, entry.Name)
	c.endTurn()
	writeJSON(w, http.StatusOK, map[string]any{"accepted": circuit, "remaining": 0, "contribution": entry})
}

// verifyNext checks an uploaded contribution against the circuit's head.
func verifyNext(dir, circuit string, raw []byte) error {
	next := new(mpcsetup.Phase2)
	n, err := next.ReadFrom(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("unreadable: %w", err)
	}
	if int(n) != len(raw) {
		return errors.New("trailing bytes")
	}
	prev, err := Head(dir, circuit)
	if err != nil {
		return err
	}
	return prev.Verify(next)
}

// commit writes the staged uploads as the next contribution of every
// circuit and appends the log. Callers hold c.mu.
func (c *Coordinator) commit() (Contribution, error) {
	entry := Contribution{N: len(c.log) + 1, Name: c.turn.name, Time: time.Now().UTC(), SHA256: map[string]string{}}
	for _, circuit := range c.Circuits {
		raw := c.staged[circuit]
		sum := sha256.Sum256(raw)
		entry.SHA256[circuit] = hex.EncodeToString(sum[:])
		path := filepath.Join(c.Dir, circuit, fmt.Sprintf("%04d.ph2", entry.N))
		if err := os.WriteFile(path+".tmp", raw, 0o644); err != nil {
			return entry, err
		}
	}
	for _, circuit := range c.Circuits {
		path := filepath.Join(c.Dir, circuit, fmt.Sprintf("%04d.ph2", entry.N))
		if err := os.Rename(path+".tmp", path); err != nil {
			return entry, err
		}
	}
	c.log = append(c.log, entry)
	b, _ := json.MarshalIndent(c.log, "", "  ")
	if err := os.WriteFile(filepath.Join(c.Dir, logFile), b, 0o644); err != nil {
		return entry, err
	}
	c.staged = map[string][]byte{}
	return entry, nil
}
