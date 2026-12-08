// Package tor finds or starts a Tor client so the CLI can hide the user's IP
// address from nodes and relayers, and publishes onion services for the
// relayer and web server. It drives the tor binary (system package or
// SPEAKEASY_TOR_BIN); it does not embed Tor.
package tor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Ports a running Tor usually listens on: the system daemon, then Tor Browser.
var KnownPorts = []string{"127.0.0.1:9050", "127.0.0.1:9150"}

// Detect returns the address of a Tor SOCKS port already running on this
// machine. SPEAKEASY_TOR_SOCKS (host:port, comma-separated) replaces the
// usual ports, for a Tor with a custom SocksPort.
func Detect() (string, bool) {
	ports := KnownPorts
	if v := os.Getenv("SPEAKEASY_TOR_SOCKS"); v != "" {
		ports = strings.Split(v, ",")
	}
	for _, a := range ports {
		a = strings.TrimSpace(a)
		if IsSOCKS5(a, 500*time.Millisecond) {
			return a, true
		}
	}
	return "", false
}

// IsSOCKS5 reports whether addr answers a SOCKS5 no-auth greeting.
func IsSOCKS5(addr string, timeout time.Duration) bool {
	c, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return false
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(timeout))
	if _, err := c.Write([]byte{5, 1, 0}); err != nil {
		return false
	}
	var b [2]byte
	if _, err := io.ReadFull(c, b[:]); err != nil {
		return false
	}
	return b[0] == 5 && b[1] == 0
}

// Binary returns the tor executable: SPEAKEASY_TOR_BIN, else tor on PATH.
func Binary() (string, error) {
	if b := os.Getenv("SPEAKEASY_TOR_BIN"); b != "" {
		return exec.LookPath(b) // checks the file exists and is executable
	}
	return exec.LookPath("tor")
}

// Onion publishes a local address as an onion service on port 80.
type Onion struct {
	Dir    string // keys and hostname; keep it to keep the .onion address
	Target string // local address the service forwards to, e.g. 127.0.0.1:8545
}

// Config starts a Tor process.
type Config struct {
	DataDir string
	SOCKS   bool   // open a SOCKS port for outgoing traffic
	Onion   *Onion // optionally publish an onion service
	Log     io.Writer
}

// Tor is a tor process started by Start.
type Tor struct {
	SOCKS     string // socks5://127.0.0.1:port when Config.SOCKS
	OnionHost string // xxxx.onion when Config.Onion

	cmd      *exec.Cmd
	boot     chan struct{}
	exited   chan struct{}
	bootOnce sync.Once
	lastMu   sync.Mutex
	last     string
}

// Start launches tor with a private config. It returns once the process is
// up (and the onion hostname known); call WaitBootstrap before relying on
// the network.
func Start(ctx context.Context, cfg Config) (*Tor, error) {
	bin, err := Binary()
	if err != nil {
		return nil, errors.New("tor is not installed (install the tor package, or open Tor Browser)")
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	os.Chmod(cfg.DataDir, 0o700) // tor refuses group- or world-readable data
	t := &Tor{boot: make(chan struct{}), exited: make(chan struct{})}
	rc := []string{
		"DataDirectory " + cfg.DataDir,
		"Log notice stdout",
		"AvoidDiskWrites 1",
		"ClientOnly 1",
	}
	if cfg.SOCKS {
		port, err := freePort()
		if err != nil {
			return nil, err
		}
		addr := "127.0.0.1:" + strconv.Itoa(port)
		rc = append(rc, "SocksPort "+addr)
		t.SOCKS = "socks5://" + addr
	} else {
		rc = append(rc, "SocksPort 0")
	}
	if cfg.Onion != nil {
		dir, err := filepath.Abs(cfg.Onion.Dir)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		os.Chmod(dir, 0o700)
		cfg.Onion.Dir = dir
		rc = append(rc, "HiddenServiceDir "+dir, "HiddenServicePort 80 "+cfg.Onion.Target)
	}
	torrc := filepath.Join(cfg.DataDir, "torrc")
	if err := os.WriteFile(torrc, []byte(strings.Join(rc, "\n")+"\n"), 0o600); err != nil {
		return nil, err
	}
	t.cmd = exec.CommandContext(ctx, bin, "-f", torrc, "--defaults-torrc", os.DevNull)
	setDeathSignal(t.cmd)
	out, err := t.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	t.cmd.Stderr = t.cmd.Stdout
	if err := t.cmd.Start(); err != nil {
		return nil, err
	}
	go t.read(out, cfg.Log)
	go func() { t.cmd.Wait(); close(t.exited) }()
	if cfg.Onion != nil {
		host, err := t.waitFile(filepath.Join(cfg.Onion.Dir, "hostname"), 30*time.Second)
		if err != nil {
			t.Close()
			return nil, err
		}
		t.OnionHost = host
	}
	return t, nil
}

func (t *Tor) read(r io.Reader, log io.Writer) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		t.lastMu.Lock()
		t.last = line
		t.lastMu.Unlock()
		if log != nil {
			fmt.Fprintln(log, "tor:", line)
		}
		if strings.Contains(line, "Bootstrapped 100%") {
			t.bootOnce.Do(func() { close(t.boot) })
		}
	}
}

func (t *Tor) lastLine() string {
	t.lastMu.Lock()
	defer t.lastMu.Unlock()
	return t.last
}

// WaitBootstrap waits until tor has built its first circuits.
func (t *Tor) WaitBootstrap(timeout time.Duration) error {
	select {
	case <-t.boot:
		return nil
	case <-t.exited:
		return fmt.Errorf("tor exited: %s", t.lastLine())
	case <-time.After(timeout):
		return fmt.Errorf("tor did not connect within %s (last: %s)", timeout, t.lastLine())
	}
}

func (t *Tor) waitFile(path string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			return strings.TrimSpace(string(b)), nil
		}
		select {
		case <-t.exited:
			return "", fmt.Errorf("tor exited: %s", t.lastLine())
		case <-time.After(100 * time.Millisecond):
		}
	}
	return "", errors.New("tor did not create the onion service in time")
}

// Close stops tor.
func (t *Tor) Close() {
	if t == nil || t.cmd == nil || t.cmd.Process == nil {
		return
	}
	t.cmd.Process.Kill()
	<-t.exited
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// Local reports whether every URL points at this machine or a private
// network, where Tor adds nothing (local development, a node on the LAN).
// Values that are not URLs (empty, or a file path such as -asp-set
// set.json) involve no network and are skipped.
func Local(urls ...string) bool {
	for _, u := range urls {
		if !strings.Contains(u, "://") {
			continue
		}
		if !localURL(u) {
			return false
		}
	}
	return true
}

func localURL(raw string) bool {
	h := raw
	if i := strings.Index(h, "://"); i >= 0 {
		h = h[i+3:]
	}
	if i := strings.IndexAny(h, "/?#"); i >= 0 {
		h = h[:i]
	}
	if i := strings.LastIndex(h, "@"); i >= 0 {
		h = h[i+1:]
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.Trim(h, "[]")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}
