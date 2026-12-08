package ceremony

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"sync"
	"time"
)

// Event is one line in the coordinator's activity feed.
type Event struct {
	Time time.Time `json:"time"`
	Kind string    `json:"kind"` // join, turn, upload, accepted, rejected, timeout, left, skipped, removed, closed, error
	Text string    `json:"text"`
}

type events struct {
	mu   sync.Mutex
	list []Event
	out  func(string) // where log lines go (log.Printf by default)
}

const maxEvents = 200

// event records something that happened and logs it. It takes its own
// lock, so it is safe with or without c.mu held.
func (c *Coordinator) event(kind, format string, a ...any) {
	e := Event{Time: time.Now().UTC(), Kind: kind, Text: fmt.Sprintf(format, a...)}
	c.ev.mu.Lock()
	c.ev.list = append(c.ev.list, e)
	if len(c.ev.list) > maxEvents {
		c.ev.list = c.ev.list[len(c.ev.list)-maxEvents:]
	}
	out := c.ev.out
	c.ev.mu.Unlock()
	if out != nil {
		out("ceremony: " + e.Text)
	} else {
		log.Printf("ceremony: %s", e.Text)
	}
}

// LogTo sends the coordinator's log lines to f instead of the standard
// logger (the live terminal screen writes them to a file).
func (c *Coordinator) LogTo(f func(string)) {
	c.ev.mu.Lock()
	c.ev.out = f
	c.ev.mu.Unlock()
}

// SeatView is one person in line, as the operator sees them. ID is a
// short, stable handle derived from the secret token (never the token).
type SeatView struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Joined time.Time `json:"joined"`
}

// TurnView is the current turn.
type TurnView struct {
	SeatView
	Started   time.Time `json:"started"`
	Deadline  time.Time `json:"deadline"`
	Active    bool      `json:"active"`    // has downloaded something
	Verifying bool      `json:"verifying"` // an upload is being checked
	Uploaded  []string  `json:"uploaded"`
}

// AdminView is everything the operator's screens show.
type AdminView struct {
	Now           time.Time      `json:"now"`
	Since         time.Time      `json:"since"` // when this coordinator started
	Circuits      []string       `json:"circuits"`
	Open          bool           `json:"open"`
	Plan          *Plan          `json:"plan,omitempty"`
	Closed        *Closed        `json:"closed,omitempty"`
	Contributions []Contribution `json:"contributions"`
	Turn          *TurnView      `json:"turn,omitempty"`
	Queue         []SeatView     `json:"queue"`
	Slot          time.Duration  `json:"slot"`
	Events        []Event        `json:"events"` // newest first
	Rejected      int            `json:"rejected"`
	SeatsPerIP    int            `json:"seats_per_ip"`
	Installer     string         `json:"installer,omitempty"`
}

func seatID(token string) string {
	h := sha256.Sum256([]byte("seat:" + token))
	return hex.EncodeToString(h[:4])
}

// AdminState returns the operator's view.
func (c *Coordinator) AdminState() AdminView {
	c.mu.Lock()
	c.advance(time.Now())
	v := AdminView{Now: time.Now().UTC(), Since: c.since, Circuits: c.Circuits, Open: !c.closed, Plan: c.plan, Closed: c.closing,
		Contributions: append([]Contribution{}, c.log...), Queue: []SeatView{}, Slot: c.Slot, Rejected: c.rejected, SeatsPerIP: c.SeatsPerIP, Installer: c.Installer}
	if t := c.turn; t != nil {
		tv := &TurnView{SeatView: SeatView{seatID(t.token), t.name, t.joined}, Started: t.started, Deadline: c.until, Active: t.active, Verifying: t.uploading, Uploaded: []string{}}
		for k := range c.staged {
			tv.Uploaded = append(tv.Uploaded, k)
		}
		sort.Strings(tv.Uploaded)
		v.Turn = tv
	}
	for _, s := range c.queue {
		v.Queue = append(v.Queue, SeatView{seatID(s.token), s.name, s.joined})
	}
	c.mu.Unlock()
	c.ev.mu.Lock()
	for i := len(c.ev.list) - 1; i >= 0; i-- {
		v.Events = append(v.Events, c.ev.list[i])
	}
	c.ev.mu.Unlock()
	if v.Events == nil {
		v.Events = []Event{}
	}
	return v
}

// Skip ends the current turn (an absent or stuck contributor), passing it
// to the next person. It reports whether there was a turn to end.
func (c *Coordinator) Skip() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.turn == nil {
		return false
	}
	c.event("skipped", "the coordinator ended %s's turn", c.turn.name)
	c.removed[c.turn.token] = true
	c.endTurn()
	return true
}

// Remove takes someone out of the line by their seat ID.
func (c *Coordinator) Remove(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, s := range c.queue {
		if seatID(s.token) == id {
			c.queue = append(c.queue[:i], c.queue[i+1:]...)
			delete(c.byToken, s.token)
			c.removed[s.token] = true
			c.event("removed", "the coordinator removed %s from the line", s.name)
			return true
		}
	}
	return false
}

// Close stops new turns for good (the current turn may finish).
func (c *Coordinator) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.markClosed("closed by the coordinator")
}

func (c *Coordinator) isAdmin(r *http.Request) bool {
	return c.Admin != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Admin-Token")), []byte(c.Admin)) == 1
}

// adminHandlers serves the operator API: GET /api/admin, and POST
// /api/admin/skip, /api/admin/remove {"id"} and /api/close. All need the
// X-Admin-Token header; without SPEAKEASY_CEREMONY_ADMIN they are off.
func (c *Coordinator) adminHandlers(mux *http.ServeMux) {
	guard := func(f http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if !c.isAdmin(r) {
				fail(w, http.StatusForbidden, "forbidden")
				return
			}
			f(w, r)
		}
	}
	mux.HandleFunc("GET /api/admin", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, c.AdminState())
	}))
	mux.HandleFunc("POST /api/admin/skip", guard(func(w http.ResponseWriter, r *http.Request) {
		if !c.Skip() {
			fail(w, http.StatusConflict, "nobody holds the turn")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"skipped": true})
	}))
	mux.HandleFunc("POST /api/admin/remove", guard(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID string `json:"id"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req) != nil || !c.Remove(req.ID) {
			fail(w, http.StatusNotFound, "nobody in line has that id")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": req.ID})
	}))
	mux.HandleFunc("POST /api/close", guard(func(w http.ResponseWriter, r *http.Request) {
		c.Close()
		writeJSON(w, http.StatusOK, map[string]any{"closed": true})
	}))
}
