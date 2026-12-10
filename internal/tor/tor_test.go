package tor

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/speakeasy-gno/speakeasy/internal/tor/sockstest"
)

func TestLocal(t *testing.T) {
	for u, want := range map[string]bool{
		"http://127.0.0.1:26657":          true,
		"http://localhost:8545":           true,
		"http://[::1]:26657":              true,
		"http://192.168.1.20:26657":       true,
		"https://user@10.0.0.2/x":         true,
		"https://rpc.gno.land:443":        false,
		"http://abcdefgh.onion":           false,
		"http://8.8.8.8:26657":            false,
		"https://relayer.example/v1/info": false,
	} {
		if got := Local(u); got != want {
			t.Errorf("Local(%q) = %v, want %v", u, got, want)
		}
	}
	if !Local("http://127.0.0.1:26657", "", "/tmp/set.json", "set.json") {
		t.Error("file paths and empty values involve no network")
	}
	if Local("http://127.0.0.1:26657", "https://relayer.example") {
		t.Error("one remote URL must make the set non-local")
	}
}

func TestIsSOCKS5(t *testing.T) {
	p, err := sockstest.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if !IsSOCKS5(p.Addr, time.Second) {
		t.Fatal("test proxy not recognised as SOCKS5")
	}
	h := httptest.NewServer(http.NotFoundHandler()) // speaks HTTP, not SOCKS
	defer h.Close()
	if IsSOCKS5(strings.TrimPrefix(h.URL, "http://"), time.Second) {
		t.Fatal("an HTTP server was taken for SOCKS5")
	}
}

// Go's HTTP client must hand hostnames to the proxy (so Tor resolves them
// and .onion names work), never resolve them locally.
func TestProxyResolvesNames(t *testing.T) {
	p, err := sockstest.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("hi")) }))
	defer srv.Close()
	p.Resolve["relayerabc.onion"] = strings.TrimPrefix(srv.URL, "http://")
	pu, _ := url.Parse("socks5://" + p.Addr)
	hc := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	resp, err := hc.Get("http://relayerabc.onion/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if s := p.Seen(); len(s) != 1 || s[0] != "relayerabc.onion:80" {
		t.Fatalf("proxy saw %v, want the onion name", s)
	}
}

// A fake tor binary: Start must write the config, wait for the onion
// hostname, and WaitBootstrap must see the bootstrap line.
func TestStartFakeTor(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "tor")
	script := `#!/bin/sh
conf="$2"
hs=$(sed -n 's/^HiddenServiceDir //p' "$conf")
[ -n "$hs" ] && echo "fakeonionaddress.onion" > "$hs/hostname"
echo "Bootstrapped 5% (conn): Connecting"
echo "Bootstrapped 100% (done): Done"
exec sleep 30
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPEAKEASY_TOR_BIN", fake)
	tr, err := Start(t.Context(), Config{DataDir: filepath.Join(dir, "data"), SOCKS: true, Onion: &Onion{Dir: filepath.Join(dir, "hs"), Target: "127.0.0.1:8545"}})
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	if err := tr.WaitBootstrap(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if tr.OnionHost != "fakeonionaddress.onion" || !strings.HasPrefix(tr.SOCKS, "socks5://127.0.0.1:") {
		t.Fatalf("got onion %q socks %q", tr.OnionHost, tr.SOCKS)
	}
	rc, _ := os.ReadFile(filepath.Join(dir, "data", "torrc"))
	for _, want := range []string{"SocksPort 127.0.0.1:", "HiddenServicePort 80 127.0.0.1:8545", "DataDirectory "} {
		if !strings.Contains(string(rc), want) {
			t.Errorf("torrc lacks %q:\n%s", want, rc)
		}
	}
	if st, _ := os.Stat(filepath.Join(dir, "data")); st.Mode().Perm() != 0o700 {
		t.Errorf("data dir mode %v, want 0700", st.Mode().Perm())
	}
}

func TestStartReportsExit(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "tor")
	os.WriteFile(fake, []byte("#!/bin/sh\necho '[err] Could not bind to 127.0.0.1'\nexit 1\n"), 0o755)
	t.Setenv("SPEAKEASY_TOR_BIN", fake)
	tr, err := Start(t.Context(), Config{DataDir: filepath.Join(dir, "data"), SOCKS: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.WaitBootstrap(5 * time.Second); err == nil || !strings.Contains(err.Error(), "Could not bind") {
		t.Fatalf("want the exit reason, got %v", err)
	}
}

// With the real tor binary, an onion service gets its address at startup,
// before (and without) reaching the Tor network.
func TestStartRealTorOnion(t *testing.T) {
	if _, err := exec.LookPath("tor"); err != nil || testing.Short() {
		t.Skip("tor not installed")
	}
	dir := t.TempDir()
	tr, err := Start(t.Context(), Config{DataDir: filepath.Join(dir, "data"), Onion: &Onion{Dir: filepath.Join(dir, "hs"), Target: "127.0.0.1:1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	if !strings.HasSuffix(tr.OnionHost, ".onion") || len(tr.OnionHost) != 62 {
		t.Fatalf("not a v3 onion address: %q", tr.OnionHost)
	}
}
