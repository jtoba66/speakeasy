package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/tor"
)

// Network privacy for client commands. The node and the relayer see the IP
// address of whoever talks to them; through Tor they see an exit or, for an
// onion address, nothing. Policy (-tor, or SPEAKEASY_TOR):
//
//	off   connect directly
//	on    always use Tor; fail if none can be found or started
//	auto  use Tor unless every endpoint is on this machine or the local
//	      network; if Tor is unavailable, spending commands refuse (pass
//	      -tor off to go ahead) and read-only commands warn and connect
//	      directly
//
// "Use Tor" means: an explicit -proxy/SPEAKEASY_PROXY, else a Tor already
// running (system daemon on 9050, Tor Browser on 9150), else start the tor
// binary with a private data directory next to the wallet.
var netState struct {
	once   sync.Once
	err    error
	tor    *tor.Tor
	tmpDir string // a temporary Tor data directory to remove at exit
}

// startTor starts tor with dataDir and waits for it to connect, printing
// its progress.
func startTor(dataDir string) (*tor.Tor, error) {
	t, err := tor.Start(context.Background(), tor.Config{DataDir: dataDir, SOCKS: true, Log: bootstrapLog{}})
	if err != nil {
		return nil, err
	}
	if err := t.WaitBootstrap(torBootTimeout); err != nil {
		t.Close()
		return nil, err
	}
	return t, nil
}

// bootstrapLog shows only tor's connection progress.
type bootstrapLog struct{}

func (bootstrapLog) Write(p []byte) (int, error) {
	if line := string(p); strings.Contains(line, "Bootstrapped") {
		if i := strings.Index(line, "Bootstrapped"); i >= 0 {
			fmt.Fprint(os.Stderr, "tor: ", line[i:])
		}
	}
	return len(p), nil
}

// torBootTimeout bounds the first connection to the Tor network.
var torBootTimeout = 3 * time.Minute

// network applies the policy once per process. sensitive marks commands
// that spend notes; urls are the other endpoints the command will contact.
func (c *chainFlags) network(sensitive bool, urls ...string) error {
	if c.server {
		return nil
	}
	netState.once.Do(func() { netState.err = c.applyTor(sensitive, urls) })
	return netState.err
}

// endpoints lists every URL a command will contact; a flag may hold a
// comma-separated list (several relayers).
func endpoints(rpc string, urls []string) []string {
	out := []string{rpc}
	for _, u := range urls {
		for _, p := range strings.Split(u, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func (c *chainFlags) applyTor(sensitive bool, urls []string) error {
	mode := c.tor
	switch mode {
	case "", "auto", "on", "off":
	default:
		return fmt.Errorf("-tor must be auto, on or off, got %q", mode)
	}
	if mode == "off" || chain.ProxyOn() {
		return nil
	}
	if mode != "on" && tor.Local(endpoints(c.rpc, urls)...) {
		return nil
	}
	if addr, ok := tor.Detect(); ok {
		fmt.Fprintf(os.Stderr, "tor: using the Tor already running at %s\n", addr)
		return chain.UseProxy("socks5://" + addr)
	}
	if _, err := tor.Binary(); err == nil {
		fmt.Fprintln(os.Stderr, "tor: starting Tor to hide your IP address (the first connection can take up to a minute)...")
		// The data directory next to the wallet caches Tor's network view, so
		// later starts are fast. another speakeasy command may hold its lock;
		// then this one uses a fresh temporary directory.
		t, err := startTor(filepath.Join(filepath.Dir(c.wallet), "tor"))
		if err != nil {
			if tmp, terr := os.MkdirTemp("", "speakeasy-tor-"); terr == nil {
				netState.tmpDir = tmp
				t, err = startTor(tmp)
			}
		}
		if err != nil {
			return fmt.Errorf("could not start Tor: %w (pass -tor off to connect directly; the node and relayer will see your IP)", err)
		}
		netState.tor = t
		stopTorOnSignal()
		fmt.Fprintln(os.Stderr, "tor: connected")
		return chain.UseProxy(t.SOCKS)
	}
	msg := "Tor not found: install the tor package or open Tor Browser"
	if mode == "on" || sensitive {
		return errors.New(msg + ". Without Tor the node and relayer see your IP address next to this transaction; pass -tor off to go ahead anyway")
	}
	fmt.Fprintln(os.Stderr, "warning: "+msg+"; connecting directly, so the node sees your IP address (-tor off silences this)")
	return nil
}

// stopTor ends a tor process this command started.
func stopTor() {
	if netState.tor != nil {
		netState.tor.Close()
		netState.tor = nil
	}
	if netState.tmpDir != "" {
		os.RemoveAll(netState.tmpDir)
		netState.tmpDir = ""
	}
}

func stopTorOnSignal() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ch
		stopTor()
		os.Exit(130)
	}()
}
