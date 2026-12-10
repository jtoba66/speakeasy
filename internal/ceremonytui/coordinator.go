package ceremonytui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/speakeasy-gno/speakeasy/internal/ceremony"
)

// ServeScreen is the coordinator operator's live terminal screen: the
// plan, the current turn, the line and the latest activity, redrawn in
// place. It returns when ctx ends. Log lines go to logPath instead of the
// terminal so they do not break the screen.
func ServeScreen(ctx context.Context, c *ceremony.Coordinator, pageURL, adminURL, logPath string) error {
	out := os.Stdout
	if !isTerminal(out) || !enableANSI(out) {
		return fmt.Errorf("not a terminal")
	}
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer lf.Close()
	c.LogTo(func(s string) { fmt.Fprintf(lf, "%s %s\n", time.Now().UTC().Format(time.RFC3339), s) })
	defer c.LogTo(nil)
	st := style{color: os.Getenv("NO_COLOR") == ""}
	sc := &screen{w: out, st: st}
	fmt.Fprint(out, "\x1b[?25l\x1b[2J\x1b[H")
	defer fmt.Fprint(out, "\x1b[?25h\n")
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		sc.frame++
		sc.flush(coordinatorFrame(c.AdminState(), st, sc.frame, pageURL, adminURL, logPath, termWidth(out)))
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// flush redraws lines in place (the coordinator screen's variant of draw).
func (sc *screen) flush(lines []string) {
	var b strings.Builder
	if sc.lines > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", sc.lines)
	}
	b.WriteString("\r\x1b[J")
	w := termWidth(sc.w)
	for _, l := range lines {
		b.WriteString(clip(l, w-1))
		b.WriteString("\n")
	}
	sc.lines = len(lines)
	fmt.Fprint(sc.w, b.String())
}

func coordinatorFrame(v ceremony.AdminView, st style, frame int, pageURL, adminURL, logPath string, width int) []string {
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	rule := st.dim(strings.Repeat("─", min(max(width-2, 20), 74)))
	sp := st.cyan(spin[frame%len(spin)])

	state := st.green("● open")
	switch {
	case !v.Open && v.Closed != nil:
		state = st.yellow("● closed " + v.Closed.Time.Local().Format("Jan 2 15:04"))
	case !v.Open:
		state = st.yellow("● closed")
	case v.Plan != nil:
		state += st.dim(" · closes " + untilText(v.Plan.ClosesAt))
	}
	add(" %s   %s", st.bold("Speakeasy ceremony coordinator"), state)
	add(" %s", rule)
	add(" %s  %s", st.dim("page "), pageURL)
	if adminURL != "" {
		add(" %s  %s", st.dim("admin"), adminURL)
	} else {
		add(" %s  %s", st.dim("admin"), st.yellow("off (set SPEAKEASY_CEREMONY_ADMIN to enable the admin page and commands)"))
	}
	if p := v.Plan; p != nil {
		add(" %s  closes %s · needs %d · sealed with %s round %d", st.dim("plan "), when(p.ClosesAt), p.MinContributions, p.Beacon.Network, p.Beacon.Round)
	} else {
		add(" %s  %s", st.dim("plan "), st.yellow("none announced (a test run): no closing time or beacon"))
	}
	add("")
	n := len(v.Contributions)
	need := ""
	if v.Plan != nil {
		if n >= v.Plan.MinContributions {
			need = st.green(" (enough to seal)")
		} else {
			need = st.dim(fmt.Sprintf(" (%d more to seal)", v.Plan.MinContributions-n))
		}
	}
	rej := fmt.Sprint(v.Rejected)
	if v.Rejected > 0 {
		rej = st.yellow(rej)
	}
	add(" %s %s%s     %s %d     %s %s", st.bold(fmt.Sprint(n)), "contributions", need, st.dim("in line"), len(v.Queue), st.dim("rejected uploads"), rej)
	add("")

	if t := v.Turn; t != nil {
		left := time.Until(t.Deadline).Round(time.Second)
		clock := fmt.Sprintf("%d:%02d left", int(left.Minutes()), int(left.Seconds())%60)
		if left < 3*time.Minute {
			clock = st.yellow(clock)
		}
		status := "downloading and contributing"
		switch {
		case t.Verifying:
			status = "checking an upload"
		case !t.Active:
			status = fmt.Sprintf("has not started (forfeits after %s idle)", "3 min")
		}
		add(" %s  %s %s   %s", st.bold("NOW "), sp, st.bold(t.Name), clock)
		var parts []string
		done := map[string]bool{}
		for _, u := range t.Uploaded {
			done[u] = true
		}
		for _, c := range v.Circuits {
			if done[c] {
				parts = append(parts, st.green("✓ ")+c)
			} else {
				parts = append(parts, st.dim("· ")+c)
			}
		}
		add("       %s   %s", strings.Join(parts, "   "), st.dim(status))
	} else if v.Open {
		add(" %s  %s", st.bold("NOW "), st.dim("nobody (waiting for someone to join)"))
	} else {
		add(" %s  %s", st.bold("NOW "), st.dim("closed: no more turns"))
	}
	add("")
	add(" %s", st.bold("LINE"))
	if len(v.Queue) == 0 {
		add("       %s", st.dim("empty"))
	}
	for i, s := range v.Queue {
		if i == 6 {
			add("       %s", st.dim(fmt.Sprintf("+%d more", len(v.Queue)-6)))
			break
		}
		add("   %2d  %-28s %s  %s", i+1, clip(s.Name, 28), st.dim("waiting "+since(s.Joined)), st.dim("id "+s.ID))
	}
	add("")
	add(" %s", st.bold("ACTIVITY"))
	if len(v.Events) == 0 {
		add("       %s", st.dim("nothing yet"))
	}
	for i, e := range v.Events {
		if i == 8 {
			break
		}
		add("   %s  %s", st.dim(e.Time.Local().Format("15:04:05")), eventColor(st, e))
	}
	add("")
	add(" %s", st.dim("Ctrl-C stops it; everything is saved and a restart picks up where it left off."))
	add(" %s", st.dim("Full log: "+logPath))
	return out
}

func eventColor(st style, e ceremony.Event) string {
	switch e.Kind {
	case "accepted":
		return st.green(e.Text)
	case "rejected", "error", "timeout", "skipped", "removed":
		return st.yellow(e.Text)
	case "closed":
		return st.bold(e.Text)
	}
	return e.Text
}

func since(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}

// AdminText is the same view as plain lines, for `ceremony admin status`.
func AdminText(v ceremony.AdminView, pageURL string) string {
	return strings.Join(coordinatorFrame(v, style{}, 0, pageURL, "(this command)", "(on the coordinator)", 100), "\n")
}
