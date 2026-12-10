package ceremonytui

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/speakeasy-gno/speakeasy/internal/ceremony"
)

func TestClipKeepsColors(t *testing.T) {
	st := style{color: true}
	s := st.green("abcdef") + "ghij"
	got := clip(s, 4)
	if want := "\x1b[32mabcd\x1b[0m"; got != want {
		t.Fatalf("clip = %q, want %q", got, want)
	}
	if clip("short", 10) != "short" {
		t.Fatal("clipped a short line")
	}
}

func TestOrdinal(t *testing.T) {
	for n, want := range map[int]string{1: "1st", 2: "2nd", 3: "3rd", 4: "4th", 11: "11th", 12: "12th", 13: "13th", 21: "21st", 112: "112th"} {
		if got := ordinal(n); got != want {
			t.Errorf("ordinal(%d) = %s, want %s", n, got, want)
		}
	}
}

// The live screen redraws the same number of lines in place.
func TestScreenRedraws(t *testing.T) {
	var buf bytes.Buffer
	sc := &screen{w: &buf, coord: "https://c.example", name: "alice"}
	p := ceremony.Progress{Phase: ceremony.PhaseQueued, Position: 2, Queue: 3, Current: "bob", Contributions: 4}
	sc.draw(p)
	first := buf.String()
	if !strings.Contains(first, "2nd in line") || !strings.Contains(first, "now: bob") {
		t.Fatalf("queue frame:\n%s", first)
	}
	p.Phase, p.Deadline = ceremony.PhaseTurn, time.Now().Add(10*time.Minute)
	p.Circuits = []ceremony.CircuitProgress{
		{Name: "insert", Step: ceremony.StepAccepted},
		{Name: "transact", Step: ceremony.StepUpload, Done: 5e6, Total: 10e6},
		{Name: "withdraw"},
	}
	buf.Reset()
	sc.draw(p)
	turn := buf.String()
	for _, want := range []string{"\x1b[9A", "left", "insert", "✓ accepted", "5.0 / 10.0 MB", "· waiting"} {
		if !strings.Contains(turn, want) {
			t.Fatalf("turn frame lacks %q:\n%s", want, turn)
		}
	}
}

func TestPlainLine(t *testing.T) {
	p := ceremony.Progress{Phase: ceremony.PhaseQueued, Position: 1}
	if got := plainLine(p); got != "in line: you are next" {
		t.Fatal(got)
	}
	p = ceremony.Progress{Phase: ceremony.PhaseTurn, Circuits: []ceremony.CircuitProgress{{Name: "insert", Step: ceremony.StepContribute}}}
	if got := plainLine(p); got != "your turn: insert adding your randomness" {
		t.Fatal(got)
	}
}
