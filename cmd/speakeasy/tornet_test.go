package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/tor"
	"github.com/speakeasy-gno/speakeasy/internal/tor/sockstest"
)

// resetNet clears per-process network state between cases.
func resetNet(t *testing.T, ports []string, torBin string) {
	t.Helper()
	old := tor.KnownPorts
	tor.KnownPorts = ports
	t.Setenv("SPEAKEASY_TOR_BIN", torBin)
	t.Setenv("PATH", "/usr/bin:/bin") // shell tools for fake tors, but not /usr/sbin/tor
	reset := func() {
		stopTor()
		netState.once = sync.Once{}
		netState.err = nil
		chain.ClearProxy()
	}
	reset()
	t.Cleanup(func() { reset(); tor.KnownPorts = old })
}

func flagsFor(mode, rpc string, t *testing.T) *chainFlags {
	return &chainFlags{tor: mode, rpc: rpc, wallet: filepath.Join(t.TempDir(), "wallet.json")}
}

const remote = "https://rpc.example.org:443"

func TestTorLocalSkips(t *testing.T) {
	resetNet(t, nil, "/nonexistent")
	if err := flagsFor("auto", "http://127.0.0.1:26657", t).network(true, "http://127.0.0.1:8545"); err != nil {
		t.Fatal(err)
	}
	if chain.ProxyOn() {
		t.Fatal("local endpoints must not use Tor")
	}
}

// A relayer list counts as local only when every relayer in it is.
func TestTorRelayerList(t *testing.T) {
	resetNet(t, nil, "/nonexistent")
	if err := flagsFor("auto", "http://127.0.0.1:26657", t).network(true, "http://127.0.0.1:8547,http://127.0.0.1:8545"); err != nil || chain.ProxyOn() {
		t.Fatalf("local relayer list must not need Tor: %v", err)
	}
	resetNet(t, nil, "/nonexistent")
	err := flagsFor("auto", "http://127.0.0.1:26657", t).network(true, "http://127.0.0.1:8545, https://relay.example.org")
	if err == nil || !strings.Contains(err.Error(), "-tor off") {
		t.Fatalf("a remote relayer in the list must need Tor, got %v", err)
	}
}

func TestTorSpendRefusesWithoutTor(t *testing.T) {
	resetNet(t, nil, "/nonexistent")
	err := flagsFor("auto", remote, t).network(true)
	if err == nil || !strings.Contains(err.Error(), "-tor off") {
		t.Fatalf("want a refusal naming -tor off, got %v", err)
	}
}

func TestTorReadWarnsWithoutTor(t *testing.T) {
	resetNet(t, nil, "/nonexistent")
	if err := flagsFor("auto", remote, t).network(false); err != nil {
		t.Fatalf("a read-only command should only warn: %v", err)
	}
	if chain.ProxyOn() {
		t.Fatal("no proxy expected")
	}
}

func TestTorOnFailsWithoutTor(t *testing.T) {
	resetNet(t, nil, "/nonexistent")
	if err := flagsFor("on", "http://127.0.0.1:26657", t).network(false); err == nil {
		t.Fatal("-tor on must fail when Tor is unavailable, even for local endpoints")
	}
}

func TestTorOffConnectsDirectly(t *testing.T) {
	resetNet(t, nil, "/nonexistent")
	if err := flagsFor("off", remote, t).network(true); err != nil || chain.ProxyOn() {
		t.Fatalf("off: err %v, proxy %v", err, chain.ProxyOn())
	}
}

func TestTorUsesRunningTor(t *testing.T) {
	p, err := sockstest.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	resetNet(t, []string{p.Addr}, "/nonexistent")
	if err := flagsFor("auto", remote, t).network(true); err != nil {
		t.Fatal(err)
	}
	if !chain.ProxyOn() {
		t.Fatal("a running Tor should have been used")
	}
}

func TestTorStartsManagedTor(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "tor")
	os.WriteFile(fake, []byte("#!/bin/sh\necho 'Bootstrapped 100% (done): Done'\nexec sleep 30\n"), 0o755)
	resetNet(t, nil, fake)
	cf := flagsFor("auto", remote, t)
	if err := cf.network(true); err != nil {
		t.Fatal(err)
	}
	if netState.tor == nil || !chain.ProxyOn() {
		t.Fatal("expected a managed Tor and a proxy")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(cf.wallet), "tor", "torrc")); err != nil {
		t.Fatal("Tor data should live next to the wallet:", err)
	}
}

func TestTorBootstrapTimeout(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "tor")
	os.WriteFile(fake, []byte("#!/bin/sh\necho 'Bootstrapped 10% (conn_done)'\nexec sleep 30\n"), 0o755)
	resetNet(t, nil, fake)
	old := torBootTimeout
	torBootTimeout = 300 * time.Millisecond
	defer func() { torBootTimeout = old }()
	err := flagsFor("auto", remote, t).network(true)
	if err == nil || !strings.Contains(err.Error(), "-tor off") || chain.ProxyOn() {
		t.Fatalf("want a clear failure without a proxy, got %v", err)
	}
}

func TestServerCommandsSkipTor(t *testing.T) {
	resetNet(t, nil, "/nonexistent")
	cf := flagsFor("on", remote, t)
	cf.server = true
	if err := cf.network(true); err != nil {
		t.Fatal(err)
	}
}

func TestTorModeValidated(t *testing.T) {
	resetNet(t, nil, "/nonexistent")
	if err := flagsFor("yes", remote, t).network(false); err == nil {
		t.Fatal("accepted -tor yes")
	}
}

// A second command while another holds Tor's data directory falls back to
// a temporary directory and removes it at exit.
func TestTorDataDirLockFallback(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "tor")
	os.WriteFile(fake, []byte(`#!/bin/sh
dd=$(sed -n 's/^DataDirectory //p' "$2")
if [ -e "$dd/lock" ]; then echo "[err] Another Tor process is running with the same data directory."; exit 1; fi
touch "$dd/lock"
echo "Bootstrapped 100% (done): Done"
exec sleep 30
`), 0o755)
	resetNet(t, nil, fake)
	cf := flagsFor("auto", remote, t)
	first, err := startTor(filepath.Join(filepath.Dir(cf.wallet), "tor")) // another command's Tor
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := cf.network(true); err != nil {
		t.Fatal(err)
	}
	tmp := netState.tmpDir
	if tmp == "" || !chain.ProxyOn() {
		t.Fatal("expected a Tor on a temporary data directory")
	}
	stopTor()
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("temporary Tor directory not removed")
	}
}
