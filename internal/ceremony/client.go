package ceremony

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/consensys/gnark/backend/groth16/bn254/mpcsetup"
)

// Phase is where a contributor is in the ceremony.
type Phase int

const (
	PhaseConnecting Phase = iota
	PhaseQueued
	PhaseTurn
	PhaseDone
)

// Step is where one circuit is during the contributor's turn.
type Step int

const (
	StepWaiting Step = iota
	StepDownload
	StepContribute
	StepUpload
	StepVerify
	StepAccepted
)

// CircuitProgress is one circuit's part of a turn.
type CircuitProgress struct {
	Name        string
	Step        Step
	Done, Total int64 // bytes, while downloading or uploading
	Since       time.Time
}

// Progress is a snapshot of a contributor's session.
type Progress struct {
	Phase         Phase
	Position      int // in the queue, 1 = next
	Queue         int // people waiting
	Current       string
	Contributions int
	Deadline      time.Time
	Circuits      []CircuitProgress
	Note          string // the latest notice: a retry, a lost place
	NoteAt        time.Time
	ClosesAt      time.Time // zero when no closing time is announced
}

// Session contributes through a coordinator for one person. Network
// trouble is retried; a lost place in the queue (coordinator restart, a
// missed turn) is taken again at the back, up to MaxRejoins times.
type Session struct {
	Base       string
	Name       string
	HTTP       *http.Client
	MaxRejoins int
	// OnChange is called after every change except byte counts.
	OnChange func(Progress)
	// Contribute adds randomness to one state (ContributeBytes by default).
	Contribute func([]byte) ([]byte, string, error)

	mu      sync.Mutex
	p       Progress
	token   string
	backoff time.Duration // first wait between retries (2s)
}

// ErrClosed means the coordinator no longer takes contributions.
var ErrClosed = errors.New("the ceremony is closed: it no longer takes contributions")

// Snapshot returns the current progress.
func (s *Session) Snapshot() Progress {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.copyLocked()
}

func (s *Session) copyLocked() Progress {
	p := s.p
	p.Circuits = append([]CircuitProgress(nil), s.p.Circuits...)
	return p
}

func (s *Session) update(f func(p *Progress), notify bool) {
	s.mu.Lock()
	f(&s.p)
	p := s.copyLocked()
	s.mu.Unlock()
	if notify && s.OnChange != nil {
		s.OnChange(p)
	}
}

func (s *Session) note(msg string) {
	s.update(func(p *Progress) { p.Note, p.NoteAt = msg, time.Now() }, true)
}

func (s *Session) setStep(i int, st Step, total int64) {
	s.update(func(p *Progress) {
		p.Circuits[i] = CircuitProgress{Name: p.Circuits[i].Name, Step: st, Total: total, Since: time.Now()}
	}, true)
}

func (s *Session) tok() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

func (s *Session) setTok(t string) {
	s.mu.Lock()
	s.token = t
	s.mu.Unlock()
}

// httpErr is a coordinator's refusal (as opposed to a network failure).
type httpErr struct {
	Code int
	Msg  string
}

func (e *httpErr) Error() string { return fmt.Sprintf("coordinator said %d: %s", e.Code, e.Msg) }

// transient reports whether an error is worth retrying: no answer at all,
// or a server error. Refusals (bad name, not your turn) are not.
func transient(err error) bool {
	var h *httpErr
	if errors.As(err, &h) {
		return h.Code >= 500 || h.Code == http.StatusTooManyRequests
	}
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var ue *url.Error
	var ne net.Error
	return errors.As(err, &ue) || errors.As(err, &ne) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

func (s *Session) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return &http.Client{}
}

// do sends one request bounded by timeout and decodes a JSON answer.
func (s *Session) do(ctx context.Context, method, path string, body io.Reader, size int64, timeout time.Duration, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.Base, "/")+path, body)
	if err != nil {
		return err
	}
	if size >= 0 && body != nil {
		req.ContentLength = size
	}
	if tok := s.tok(); tok != "" {
		req.Header.Set("X-Ceremony-Token", tok)
	}
	if method == http.MethodPost {
		if size >= 0 && body != nil && strings.HasPrefix(path, "/api/contribute/") {
			req.Header.Set("Content-Type", "application/octet-stream")
		} else {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return err
	}
	return decode(resp, out)
}

// retry runs f until it succeeds, fails for good, or ctx ends, waiting
// longer between tries (2s up to 30s).
func (s *Session) retry(ctx context.Context, what string, f func() error) error {
	wait := s.backoff
	if wait == 0 {
		wait = 2 * time.Second
	}
	for {
		err := f()
		if err == nil || !transient(err) || ctx.Err() != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		s.note(fmt.Sprintf("%s failed (%s); trying again in %s", what, short(err), wait))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if wait < 30*time.Second {
			wait *= 2
		}
	}
}

func short(err error) string {
	m := err.Error()
	if i := strings.LastIndex(m, ": "); i >= 0 && len(m) > 80 {
		m = m[i+2:]
	}
	if len(m) > 80 {
		m = m[:80]
	}
	return m
}

// Peek reads the public status without joining.
func (s *Session) Peek(ctx context.Context) (StatusView, error) {
	var st StatusView
	err := s.retry(ctx, "reaching the coordinator", func() error {
		return s.do(ctx, http.MethodGet, "/api/status", nil, -1, 20*time.Second, &st)
	})
	return st, err
}

func (s *Session) join(ctx context.Context) error {
	var out struct {
		Token    string `json:"token"`
		Position int    `json:"position"`
	}
	body, _ := json.Marshal(map[string]string{"name": s.Name})
	s.setTok("")
	err := s.retry(ctx, "joining the queue", func() error {
		return s.do(ctx, http.MethodPost, "/api/join", bytes.NewReader(body), int64(len(body)), 20*time.Second, &out)
	})
	var h *httpErr
	if errors.As(err, &h) && h.Code == http.StatusGone {
		return ErrClosed
	}
	if err != nil {
		return err
	}
	s.setTok(out.Token)
	return nil
}

// Leave gives up the place in the queue (or the turn). It is safe to call
// at any time and waits at most a few seconds.
func (s *Session) Leave() {
	if s.tok() == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out struct{}
	s.do(ctx, http.MethodPost, "/api/leave", strings.NewReader("{}"), 2, 5*time.Second, &out)
}

// errLost means the place in the queue or the turn is gone.
type errLost struct{ why string }

func (e errLost) Error() string { return e.why }

// Run joins, waits, contributes to every circuit and returns the logged
// contribution. Cancel ctx to stop; call Leave afterwards to free the place.
func (s *Session) Run(ctx context.Context) (*Contribution, error) {
	if s.Contribute == nil {
		s.Contribute = ContributeBytes
	}
	for rejoins := 0; ; rejoins++ {
		if err := s.join(ctx); err != nil {
			return nil, err
		}
		entry, err := s.turn(ctx)
		var lost errLost
		if !errors.As(err, &lost) {
			return entry, err
		}
		if rejoins >= s.MaxRejoins {
			return nil, fmt.Errorf("%s, and the retry limit is reached", lost.why)
		}
		s.note(lost.why + "; joining the queue again at the back")
	}
}

// turn waits for this token's turn and contributes.
func (s *Session) turn(ctx context.Context) (*Contribution, error) {
	var st StatusView
	for {
		err := s.retry(ctx, "checking the queue", func() error {
			return s.do(ctx, http.MethodGet, "/api/status", nil, -1, 20*time.Second, &st)
		})
		if err != nil {
			return nil, err
		}
		s.update(func(p *Progress) {
			if p.Phase < PhaseQueued || p.Phase > PhaseQueued && st.Position != 0 {
				p.Phase = PhaseQueued
			}
			p.Position, p.Queue, p.Current, p.Contributions = st.Position, st.Queue, st.Current, len(st.Contributions)
			if st.Plan != nil {
				p.ClosesAt = st.Plan.ClosesAt
			}
			if len(p.Circuits) != len(st.Circuits) {
				p.Circuits = make([]CircuitProgress, len(st.Circuits))
				for i, c := range st.Circuits {
					p.Circuits[i].Name = c
				}
			}
		}, false)
		if !st.Open {
			return nil, ErrClosed
		}
		if st.Position == 0 {
			break
		}
		if st.Position == -2 {
			return nil, ErrRemoved
		}
		if st.Position < 0 {
			return nil, errLost{"the coordinator no longer has your place (it may have restarted, or your turn passed while you were away)"}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	s.update(func(p *Progress) {
		p.Phase, p.Deadline, p.Position = PhaseTurn, st.Deadline, 0
		for i := range p.Circuits {
			p.Circuits[i] = CircuitProgress{Name: p.Circuits[i].Name}
		}
	}, true)
	tctx, cancel := context.WithDeadline(ctx, st.Deadline)
	defer cancel()
	var entry *Contribution
	for i, circuit := range st.Circuits {
		e, err := s.circuit(tctx, i, circuit, st.Deadline, expectedHead(st, circuit))
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var lost errLost
			if errors.As(err, &lost) || tctx.Err() != nil {
				// Ended on purpose by the coordinator, or lost?
				var now StatusView
				if s.do(ctx, http.MethodGet, "/api/status", nil, -1, 20*time.Second, &now) == nil && now.Position == -2 {
					return nil, ErrRemoved
				}
			}
			if tctx.Err() != nil {
				return nil, errLost{"your turn ran out of time"}
			}
			return nil, err
		}
		if e != nil {
			entry = e
		}
	}
	if entry == nil {
		return nil, errors.New("every upload was accepted but the coordinator recorded no contribution")
	}
	s.setTok("")
	s.update(func(p *Progress) { p.Phase, p.Contributions = PhaseDone, entry.N }, true)
	return entry, nil
}

// circuit downloads, contributes to and uploads one circuit, retrying the
// whole step on network trouble while the turn lasts.
// expectedHead is the published hash of the state a contribution must
// build on: the last logged contribution, or the announced starting state
// ("" when neither is published, as in dry runs).
func expectedHead(st StatusView, circuit string) string {
	if n := len(st.Contributions); n > 0 {
		return st.Contributions[n-1].SHA256[circuit]
	}
	if st.Plan != nil {
		return st.Plan.Start[circuit]
	}
	return ""
}

// ErrRemoved means the coordinator took this contributor out of the line
// or ended their turn on purpose; the app does not rejoin by itself.
var ErrRemoved = errors.New("the coordinator removed you from the line or ended your turn; ask the organizers before joining again")

// ErrWrongState means the coordinator served a state other than the
// published one; the contributor refuses to build on it.
var ErrWrongState = errors.New("the coordinator sent a state that does not match the public log, so nothing was contributed; please tell the organizers")

func (s *Session) circuit(ctx context.Context, i int, circuit string, deadline time.Time, want string) (*Contribution, error) {
	left := func() time.Duration { return time.Until(deadline) + 5*time.Second }
	var entry *Contribution
	err := s.retry(ctx, "the "+circuit+" step", func() error {
		s.setStep(i, StepDownload, 0)
		raw, err := s.download(ctx, i, circuit, left())
		if err != nil {
			return err
		}
		if sum := sha256.Sum256(raw); want != "" && hex.EncodeToString(sum[:]) != want {
			return ErrWrongState
		}
		s.setStep(i, StepContribute, 0)
		out, _, err := s.Contribute(raw)
		raw = nil
		if err != nil {
			return err
		}
		s.setStep(i, StepUpload, int64(len(out)))
		var res struct {
			Contribution *Contribution `json:"contribution"`
		}
		body := &counter{r: bytes.NewReader(out), add: func(n int) {
			s.update(func(p *Progress) {
				p.Circuits[i].Done += int64(n)
				if p.Circuits[i].Done >= p.Circuits[i].Total && p.Circuits[i].Step == StepUpload {
					p.Circuits[i].Step, p.Circuits[i].Since = StepVerify, time.Now()
				}
			}, false)
		}}
		err = s.do(ctx, http.MethodPost, "/api/contribute/"+circuit, body, int64(len(out)), left(), &res)
		if err != nil {
			return err
		}
		entry = res.Contribution
		s.setStep(i, StepAccepted, 0)
		return nil
	})
	var h *httpErr
	if errors.As(err, &h) && h.Code == http.StatusForbidden {
		return nil, errLost{"the coordinator ended your turn (" + h.Msg + ")"}
	}
	return entry, err
}

func (s *Session) download(ctx context.Context, i int, circuit string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.Base, "/")+"/api/head/"+circuit, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Ceremony-Token", s.tok())
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, decode(resp, nil)
	}
	s.update(func(p *Progress) { p.Circuits[i].Total = resp.ContentLength }, false)
	var buf bytes.Buffer
	if resp.ContentLength > 0 {
		buf.Grow(int(resp.ContentLength))
	}
	_, err = io.Copy(&buf, &counter{r: resp.Body, add: func(n int) {
		s.update(func(p *Progress) { p.Circuits[i].Done += int64(n) }, false)
	}})
	return buf.Bytes(), err
}

type counter struct {
	r   io.Reader
	add func(int)
}

func (c *counter) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	if n > 0 {
		c.add(n)
	}
	return n, err
}

// ContributeRemote contributes through a coordinator without a terminal
// interface; say gets one line per change.
func ContributeRemote(base, name string, say func(string)) (*Contribution, error) {
	s := &Session{Base: base, Name: name, OnChange: func(p Progress) {
		if p.Note != "" && time.Since(p.NoteAt) < time.Second {
			say(p.Note)
		}
	}}
	return s.Run(context.Background())
}

// ContributeBytes adds a contribution to a serialized phase 2 state and
// returns the new state and its SHA-256. The randomness lives only in
// memory. The browser runs the same code compiled to WebAssembly.
func ContributeBytes(raw []byte) ([]byte, string, error) {
	p := new(mpcsetup.Phase2)
	n, err := p.ReadFrom(bytes.NewReader(raw))
	if err != nil {
		return nil, "", fmt.Errorf("ceremony: bad state: %w", err)
	}
	if int(n) != len(raw) {
		return nil, "", errors.New("ceremony: bad state: trailing bytes")
	}
	p.Contribute()
	var buf bytes.Buffer
	if _, err := p.WriteTo(&buf); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:]), nil
}

func decode(resp *http.Response, out any) error {
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = http.StatusText(resp.StatusCode)
		}
		return &httpErr{resp.StatusCode, e.Error}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func getJSON(hc *http.Client, tok, u string, out any) error {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if tok != "" {
		req.Header.Set("X-Ceremony-Token", tok)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	return decode(resp, out)
}

func postJSON(hc *http.Client, u string, body []byte, out any) error {
	resp, err := hc.Post(u, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	return decode(resp, out)
}
