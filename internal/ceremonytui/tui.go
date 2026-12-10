// Package ceremonytui is the guided terminal app for contributing to a
// Speakeasy setup ceremony: it asks for a name, waits in the queue,
// contributes on the contributor's turn and saves a receipt.
package ceremonytui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/speakeasy-gno/speakeasy/internal/ceremony"
)

// Options configures a run.
type Options struct {
	Coordinator string
	Name        string
	Plain       bool   // plain log lines instead of the live screen
	Yes         bool   // join without asking
	ReceiptDir  string // where the receipt goes ("" = current directory)
	Version     string
	In          io.Reader
	Out         *os.File
	// Contribute replaces the real contribution (tests only).
	Contribute func([]byte) ([]byte, string, error)
}

// Run is the whole guided session. It returns nil after a contribution,
// or when the person leaves before contributing.
func Run(ctx context.Context, o Options) error {
	if o.Out == nil {
		o.Out = os.Stdout
	}
	if o.In == nil {
		o.In = os.Stdin
	}
	live := !o.Plain && isTerminal(o.Out) && enableANSI(o.Out)
	st := style{color: live && os.Getenv("NO_COLOR") == ""}
	w := o.Out
	in := bufio.NewReader(o.In)

	fmt.Fprintln(w)
	fmt.Fprintln(w, " "+st.bold("Speakeasy setup ceremony")+st.dim(versionTag(o.Version)))
	fmt.Fprintln(w)
	if o.Coordinator == "" {
		o.Coordinator, _ = ask(ctx, w, in, " Coordinator URL: ")
		if ctx.Err() != nil {
			return nil
		}
		if o.Coordinator == "" {
			return errors.New("no coordinator URL")
		}
	}
	if !strings.Contains(o.Coordinator, "://") {
		o.Coordinator = "https://" + o.Coordinator
	}
	s := &ceremony.Session{Base: o.Coordinator, MaxRejoins: 5, Contribute: o.Contribute}
	fmt.Fprintf(w, " Connecting to %s ...\n", o.Coordinator)
	pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	view, err := s.Peek(pctx)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("could not reach the coordinator: %w", err)
	}
	if !view.Open {
		fmt.Fprintf(w, "\n This ceremony is closed with %d contributions. Thank you for coming;\n there is nothing left to do.\n\n", len(view.Contributions))
		return nil
	}
	fmt.Fprintf(w, " %s %d contributions so far, %d waiting%s.\n", st.green("✓"), len(view.Contributions), view.Queue, nowTurn(view.Current))
	if pl := view.Plan; pl != nil {
		fmt.Fprintf(w, "   Open until %s (%s).\n", when(pl.ClosesAt), untilText(pl.ClosesAt))
		fmt.Fprintf(w, "   Needs at least %d contributions. Sealed afterwards with %s round %d,\n   due %s, a public random value nobody can know in advance.\n",
			pl.MinContributions, pl.Beacon.Network, pl.Beacon.Round, when(pl.Beacon.Time))
	} else {
		fmt.Fprintln(w, "   "+st.yellow("This coordinator announced no closing time or beacon (a test run?)."))
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, " How it works")
	fmt.Fprintln(w, "   You wait in line. On your turn this computer downloads the current")
	fmt.Fprintf(w, "   state of %d circuits, mixes in secret randomness made here, and uploads\n", len(view.Circuits))
	fmt.Fprintln(w, "   the result. The randomness stays in memory and is gone when this")
	fmt.Fprintln(w, "   program exits. The keys are safe if any one contributor's was.")
	fmt.Fprintln(w, "   Your turn takes a few minutes. Keep this window open until it is done;")
	fmt.Fprintln(w, "   if your connection drops, it retries, and if your turn is missed,")
	fmt.Fprintln(w, "   you rejoin the line by yourself. Ctrl-C leaves the line at any time.")
	fmt.Fprintln(w)
	for o.Name == "" {
		name, err := ask(ctx, w, in, " Your name or handle for the public log: ")
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return errors.New("no name given (use -name)")
		}
		if err := checkName(name); err != nil {
			fmt.Fprintln(w, " "+st.yellow(err.Error()))
			continue
		}
		o.Name = name
	}
	if err := checkName(o.Name); err != nil {
		return err
	}
	if !o.Yes {
		fmt.Fprintf(w, " Join the line as %q? Press Enter (Ctrl-C to cancel) ", o.Name)
		if _, err := readLine(ctx, in); err != nil {
			fmt.Fprintln(w)
			return nil
		}
	}
	s.Name = o.Name
	stopAwake := keepAwake()
	defer stopAwake()

	type result struct {
		entry *ceremony.Contribution
		err   error
	}
	done := make(chan result, 1)
	var lastLine string
	if !live {
		s.OnChange = func(p ceremony.Progress) {
			if l := plainLine(p); l != "" && l != lastLine {
				lastLine = l
				fmt.Fprintf(w, " %s  %s\n", time.Now().Format("15:04:05"), l)
			}
		}
	}
	go func() {
		e, err := s.Run(ctx)
		done <- result{e, err}
	}()

	var r result
	if live {
		scr := &screen{w: w, st: st, coord: o.Coordinator, name: o.Name}
		fmt.Fprint(w, "\x1b[?25l")
		defer fmt.Fprint(w, "\x1b[?25h")
		tick := time.NewTicker(125 * time.Millisecond)
		defer tick.Stop()
	loop:
		for {
			select {
			case r = <-done:
				scr.draw(s.Snapshot())
				break loop
			case <-tick.C:
				scr.draw(s.Snapshot())
			}
		}
	} else {
		r = <-done
	}

	fmt.Fprintln(w)
	switch {
	case r.err == nil:
		return finish(w, st, o, r.entry)
	case errors.Is(r.err, context.Canceled):
		s.Leave()
		fmt.Fprintln(w, " You left the line. Nothing was contributed. Run this again any time")
		fmt.Fprintln(w, " before the ceremony closes.")
		fmt.Fprintln(w)
		return nil
	case errors.Is(r.err, ceremony.ErrClosed):
		fmt.Fprintln(w, " The ceremony closed before your turn. Thank you for coming.")
		fmt.Fprintln(w)
		return nil
	default:
		s.Leave()
		return r.err
	}
}

func finish(w io.Writer, st style, o Options, e *ceremony.Contribution) error {
	names := make([]string, 0, len(e.SHA256))
	for c := range e.SHA256 {
		names = append(names, c)
	}
	sort.Strings(names)
	var b strings.Builder
	fmt.Fprintf(&b, "Speakeasy setup ceremony: contribution receipt\n\n")
	fmt.Fprintf(&b, "contributor   %s\ncontribution  #%d\ntime          %s\ncoordinator   %s\n\n", e.Name, e.N, e.Time.UTC().Format(time.RFC3339), o.Coordinator)
	fmt.Fprintf(&b, "SHA-256 of each file you uploaded:\n")
	for _, c := range names {
		fmt.Fprintf(&b, "  %-9s %s\n", c, e.SHA256[c])
	}
	fmt.Fprintf(&b, "\nAnyone can check these against the public log:\n  %s/transcript/log.json\n", strings.TrimRight(o.Coordinator, "/"))
	path := filepath.Join(o.ReceiptDir, fmt.Sprintf("speakeasy-ceremony-%d.txt", e.N))
	werr := os.WriteFile(path, []byte(b.String()), 0o644)

	fmt.Fprintf(w, " %s Contribution #%d accepted. Thank you, %s.\n\n", st.green("✓"), e.N, e.Name)
	for _, c := range names {
		fmt.Fprintf(w, "   %-9s %s\n", c, st.dim(e.SHA256[c]))
	}
	fmt.Fprintln(w)
	if werr == nil {
		fmt.Fprintf(w, " Receipt saved to %s\n", path)
	} else {
		fmt.Fprintf(w, " Could not save the receipt (%v); copy the hashes above.\n", werr)
	}
	fmt.Fprintln(w, " Post the hashes publicly with your name, so anyone can check that the")
	fmt.Fprintln(w, " transcript holds your contribution. Your randomness was never written")
	fmt.Fprintln(w, " to disk and is gone now. You can close this window.")
	fmt.Fprintln(w)
	return nil
}

// readLine reads one line, giving up when ctx ends (Ctrl-C).
func readLine(ctx context.Context, in *bufio.Reader) (string, error) {
	type res struct {
		s   string
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := in.ReadString('\n')
		if err == io.EOF && s != "" {
			err = nil
		}
		ch <- res{strings.TrimSpace(s), err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-ch:
		return r.s, r.err
	}
}

func ask(ctx context.Context, w io.Writer, in *bufio.Reader, prompt string) (string, error) {
	fmt.Fprint(w, prompt)
	s, err := readLine(ctx, in)
	if err != nil {
		fmt.Fprintln(w)
	}
	return s, err
}

func checkName(s string) error {
	if s == "" || len(s) > 64 {
		return errors.New("the name must be 1 to 64 characters")
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return errors.New("the name has characters that cannot be printed")
		}
	}
	return nil
}

// when formats t in the contributor's time zone and in UTC.
func when(t time.Time) string {
	l := t.Local()
	if _, off := l.Zone(); off == 0 {
		return t.UTC().Format("Mon 2 Jan 15:04 UTC")
	}
	return l.Format("Mon 2 Jan 15:04 MST") + " / " + t.UTC().Format("15:04 UTC")
}

// untilText says how long until t, roughly ("in 2 days 4 hours").
func untilText(t time.Time) string {
	d := time.Until(t)
	if d <= 0 {
		return "now"
	}
	days, hours, mins := int(d.Hours())/24, int(d.Hours())%24, int(d.Minutes())%60
	switch {
	case days > 0:
		return fmt.Sprintf("in %d day%s %d hour%s", days, plural(days), hours, plural(hours))
	case hours > 0:
		return fmt.Sprintf("in %d hour%s %d min", hours, plural(hours), mins)
	}
	return fmt.Sprintf("in %d min", mins+1)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func versionTag(v string) string {
	if v == "" {
		return ""
	}
	return "  " + v
}

func nowTurn(cur string) string {
	if cur == "" {
		return ""
	}
	return ", now contributing: " + cur
}

func nowShort(cur string) string {
	if cur == "" {
		return ""
	}
	return " · now: " + cur
}

func ordinal(n int) string {
	suf := "th"
	switch {
	case n%100 >= 11 && n%100 <= 13:
	case n%10 == 1:
		suf = "st"
	case n%10 == 2:
		suf = "nd"
	case n%10 == 3:
		suf = "rd"
	}
	return fmt.Sprintf("%d%s", n, suf)
}

// plainLine is one log line describing p, for terminals without the live screen.
func plainLine(p ceremony.Progress) string {
	if p.Note != "" && time.Since(p.NoteAt) < time.Second {
		return "note: " + p.Note
	}
	switch p.Phase {
	case ceremony.PhaseQueued:
		if p.Position == 1 {
			return "in line: you are next"
		}
		return fmt.Sprintf("in line: %s of %d", ordinal(p.Position), p.Queue)
	case ceremony.PhaseTurn:
		for _, c := range p.Circuits {
			if c.Step != ceremony.StepAccepted && c.Step != ceremony.StepWaiting {
				return fmt.Sprintf("your turn: %s %s", c.Name, stepWord(c.Step))
			}
		}
		for _, c := range p.Circuits {
			if c.Step != ceremony.StepWaiting {
				return "" // between circuits
			}
		}
		return "your turn, until " + p.Deadline.Local().Format("15:04")
	case ceremony.PhaseDone:
		return "done"
	}
	return ""
}

func stepWord(s ceremony.Step) string {
	switch s {
	case ceremony.StepDownload:
		return "downloading"
	case ceremony.StepContribute:
		return "adding your randomness"
	case ceremony.StepUpload:
		return "uploading"
	case ceremony.StepVerify:
		return "coordinator is checking it"
	case ceremony.StepAccepted:
		return "accepted"
	}
	return "waiting"
}

// screen redraws a block of lines in place.
type screen struct {
	w           io.Writer
	st          style
	coord, name string
	lines       int
	frame       int
}

var spin = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func (sc *screen) draw(p ceremony.Progress) {
	sc.frame++
	st := sc.st
	width := termWidth(sc.w)
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	sp := st.cyan(spin[sc.frame%len(spin)])
	mark := func(ph ceremony.Phase) string {
		switch {
		case p.Phase > ph:
			return st.green("✓")
		case p.Phase == ph && ph == ceremony.PhaseDone:
			return st.green("✓")
		case p.Phase == ph:
			return sp
		}
		return st.dim("○")
	}

	add(" %s  %s", st.dim("coordinator"), sc.coord)
	add(" %s  %s", st.dim("you        "), sc.name)
	if !p.ClosesAt.IsZero() && p.Phase < ceremony.PhaseDone {
		add(" %s  %s", st.dim("closes     "), untilText(p.ClosesAt))
	}
	add("")
	switch {
	case p.Phase <= ceremony.PhaseQueued && p.Position > 0:
		where := ordinal(p.Position) + " in line"
		if p.Position == 1 {
			where = "you are next"
		}
		add(" %s In line      %s %s", mark(ceremony.PhaseQueued), st.bold(where), st.dim(fmt.Sprintf("· %d waiting%s · %d contributed", p.Queue, nowShort(p.Current), p.Contributions)))
	case p.Phase <= ceremony.PhaseQueued:
		add(" %s Joining the line", sp)
	default:
		add(" %s In line", mark(ceremony.PhaseQueued))
	}
	turn := " " + mark(ceremony.PhaseTurn) + " Your turn"
	if p.Phase == ceremony.PhaseTurn {
		left := time.Until(p.Deadline).Round(time.Second)
		if left < 0 {
			left = 0
		}
		clock := fmt.Sprintf("%d:%02d left", int(left.Minutes()), int(left.Seconds())%60)
		if left < 3*time.Minute {
			clock = st.yellow(clock)
		}
		turn += "    " + clock
	}
	add("%s", turn)
	if p.Phase >= ceremony.PhaseTurn {
		for _, c := range p.Circuits {
			add("     %-9s %s", c.Name, sc.circuitLine(c, sp))
		}
	}
	add(" %s Done", mark(ceremony.PhaseDone))
	add("")
	if p.Note != "" && time.Since(p.NoteAt) < 45*time.Second {
		add(" %s", st.yellow("! "+p.Note))
	} else {
		add("")
	}
	if p.Phase < ceremony.PhaseDone {
		add(" %s", st.dim("Keep this window open. Ctrl-C leaves the line."))
	} else {
		add("")
	}

	var b strings.Builder
	if sc.lines > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", sc.lines)
	}
	b.WriteString("\r\x1b[J")
	for _, l := range out {
		b.WriteString(clip(l, width-1))
		b.WriteString("\n")
	}
	sc.lines = len(out)
	io.WriteString(sc.w, b.String())
}

func (sc *screen) circuitLine(c ceremony.CircuitProgress, sp string) string {
	st := sc.st
	switch c.Step {
	case ceremony.StepWaiting:
		return st.dim("· waiting")
	case ceremony.StepAccepted:
		return st.green("✓ accepted")
	case ceremony.StepDownload, ceremony.StepUpload:
		word := "downloading"
		if c.Step == ceremony.StepUpload {
			word = "uploading  "
		}
		return fmt.Sprintf("%s %s %s %s", sp, word, bar(c.Done, c.Total, 20, st), st.dim(mb(c.Done, c.Total)))
	default:
		return fmt.Sprintf("%s %s %s", sp, stepWord(c.Step), st.dim(elapsed(c.Since)))
	}
}

func bar(done, total int64, n int, st style) string {
	if total <= 0 {
		return strings.Repeat("░", n)
	}
	f := int(done * int64(n) / total)
	if f > n {
		f = n
	}
	return st.cyan(strings.Repeat("█", f)) + st.dim(strings.Repeat("░", n-f))
}

func mb(done, total int64) string {
	if total <= 0 {
		return fmt.Sprintf("%.1f MB", float64(done)/1e6)
	}
	return fmt.Sprintf("%.1f / %.1f MB", float64(done)/1e6, float64(total)/1e6)
}

func elapsed(t time.Time) string {
	d := time.Since(t).Round(time.Second)
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

// clip shortens s to n visible characters, keeping ANSI codes intact.
func clip(s string, n int) string {
	if n <= 0 {
		return s
	}
	var b strings.Builder
	vis, esc := 0, false
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case esc:
			b.WriteRune(r)
			if r == 'm' {
				esc = false
			}
		case r == '\x1b':
			esc = true
			b.WriteRune(r)
		default:
			if vis >= n {
				i += size
				continue
			}
			vis++
			b.WriteRune(r)
		}
		i += size
	}
	return b.String()
}

type style struct{ color bool }

func (s style) wrap(code, t string) string {
	if !s.color {
		return t
	}
	return "\x1b[" + code + "m" + t + "\x1b[0m"
}
func (s style) bold(t string) string   { return s.wrap("1", t) }
func (s style) dim(t string) string    { return s.wrap("2", t) }
func (s style) green(t string) string  { return s.wrap("32", t) }
func (s style) yellow(t string) string { return s.wrap("33", t) }
func (s style) cyan(t string) string   { return s.wrap("36", t) }
