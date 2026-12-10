package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gnolang/gno/gnovm/pkg/gnolang"
	"github.com/gnolang/gno/tm2/pkg/std"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
)

type fakeCaller struct{ called *bool }

func (f fakeCaller) Call(string, std.Coins, ...string) (*chain.TxResult, error) {
	*f.called = true
	return &chain.TxResult{Hash: "h"}, nil
}

func (f fakeCaller) CallPath(string, string, std.Coins, ...string) (*chain.TxResult, error) {
	*f.called = true
	return &chain.TxResult{Hash: "h"}, nil
}

func (f fakeCaller) CallMany([]chain.Call) (*chain.TxResult, error) {
	*f.called = true
	return &chain.TxResult{Hash: "h"}, nil
}

const testVault = "gno.land/r/speakeasy/vault"

func TestDevDoContractRestrictions(t *testing.T) {
	called := false
	call := fakeCaller{&called}
	body := func(fn, send string) string {
		return `{"messages":[{"type":"/vm.m_call","value":{"send":"` + send + `","pkg_path":"` + chain.DefaultPool + `","func":"` + fn + `","args":["a"]}}]}`
	}
	vaultBody := func(send, ext string) string {
		args := `"p","r","a","n0","n1","o0","o1","l","` + ext + `","0","","","e0","e1"`
		return `{"messages":[{"type":"/vm.m_call","value":{"send":"` + send + `","pkg_path":"` + testVault + `","func":"Transact","args":[` + args + `]}}]}`
	}
	cases := map[string]string{
		"other function": body("Withdraw", "1000000ugnot"),
		"drain balance":  body("Deposit", "999999999ugnot"),
		"no coins":       body("Deposit", ""),
		"vault mismatch": vaultBody("9000000ugnot", "1000000"),
		"withdraw+coins": vaultBody("1ugnot", "-1000000"),
		"vault too big":  vaultBody("50000000ugnot", "50000000"),
	}
	for name, b := range cases {
		called = false
		if _, err := devDoContract(call, chain.DefaultPool, testVault, 1_000_000, httptest.NewRequest("POST", "/", strings.NewReader(b))); err == nil || called {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := devDoContract(call, chain.DefaultPool, testVault, 1_000_000, httptest.NewRequest("POST", "/", strings.NewReader(body("Deposit", "1000000ugnot")))); err != nil || !called {
		t.Fatalf("valid deposit refused: %v", err)
	}
	called = false
	if _, err := devDoContract(call, chain.DefaultPool, testVault, 1_000_000, httptest.NewRequest("POST", "/", strings.NewReader(vaultBody("2500000ugnot", "2500000")))); err != nil || !called {
		t.Fatalf("valid vault deposit refused: %v", err)
	}
	// A withdrawal the wallet sends itself: no coins, no relayer fee.
	called = false
	if _, err := devDoContract(call, chain.DefaultPool, testVault, 1_000_000, httptest.NewRequest("POST", "/", strings.NewReader(vaultBody("", "-1000000")))); err != nil || !called {
		t.Fatalf("own vault withdrawal refused: %v", err)
	}
}

// Token deposits: Approve exactly the deposit for that realm, then the
// call with no coins, as one transaction; nothing else.
func TestDevDoContractToken(t *testing.T) {
	called := false
	call := fakeCaller{&called}
	const tokPool, tokVault = "gno.land/r/x/pooltok", "gno.land/r/x/vaulttok"
	foo := chain.AssetInfo{Key: "gno.land/r/demo/defi/foo20.FOO", Symbol: "FOO", Decimals: 4}
	rules := devRules{pools: map[string]devRealm{tokPool: {1_000_000, foo}, chain.DefaultPool: {1_000_000, gnotAsset}}, vaults: map[string]chain.AssetInfo{tokVault: foo}}
	poolAddr := gnolang.DerivePkgCryptoAddr(tokPool).String()
	vaultAddr := gnolang.DerivePkgCryptoAddr(tokVault).String()
	msg := func(path, fn, send string, args ...string) string {
		return `{"type":"/vm.m_call","value":{"send":"` + send + `","pkg_path":"` + path + `","func":"` + fn + `","args":["` + strings.Join(args, `","`) + `"]}}`
	}
	approve := func(spender, amount string) string {
		return msg("gno.land/r/demo/defi/foo20", "Approve", "", spender, amount)
	}
	tx := func(ms ...string) string { return `{"messages":[` + strings.Join(ms, ",") + `]}` }
	transact := func(ext string) string {
		return msg(tokVault, "Transact", "", "p", "r", "a", "n0", "n1", "o0", "o1", "l", ext, "0", "", "", "e0", "e1")
	}
	bad := map[string]string{
		"no approve":         tx(msg(tokPool, "Deposit", "", "c")),
		"coins to token":     tx(approve(poolAddr, "1000000"), msg(tokPool, "Deposit", "1000000ugnot", "c")),
		"approve too much":   tx(approve(poolAddr, "9000000"), msg(tokPool, "Deposit", "", "c")),
		"approve stranger":   tx(approve("g1stranger", "1000000"), msg(tokPool, "Deposit", "", "c")),
		"approve other func": tx(msg("gno.land/r/demo/defi/foo20", "Transfer", "", poolAddr, "1000000"), msg(tokPool, "Deposit", "", "c")),
		"unknown pool":       tx(approve(gnolang.DerivePkgCryptoAddr("gno.land/r/x/other").String(), "1000000"), msg("gno.land/r/x/other", "Deposit", "", "c")),
		"vault mismatch":     tx(approve(vaultAddr, "100"), transact("200")),
		"gnot pool + extra":  tx(approve(poolAddr, "1000000"), msg(chain.DefaultPool, "Deposit", "1000000ugnot", "c")),
		"withdraw with fee":  tx(msg(tokVault, "Transact", "", "p", "r", "a", "n0", "n1", "o0", "o1", "l", "-200", "5", "", "", "e0", "e1")),
		"withdraw + coins":   tx(msg(tokVault, "Transact", "1ugnot", "p", "r", "a", "n0", "n1", "o0", "o1", "l", "-200", "0", "", "", "e0", "e1")),
		"withdraw too big":   tx(transact("-90000000")),
	}
	for name, b := range bad {
		called = false
		if _, err := devDoContractRules(call, rules, httptest.NewRequest("POST", "/", strings.NewReader(b))); err == nil || called {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, b := range map[string]string{
		"pool deposit":  tx(approve(poolAddr, "1000000"), msg(tokPool, "Deposit", "", "c")),
		"vault deposit": tx(approve(vaultAddr, "250000"), transact("250000")),
		"gnot pool":     tx(msg(chain.DefaultPool, "Deposit", "1000000ugnot", "c")),
		"own withdraw":  tx(transact("-200")),
	} {
		called = false
		if _, err := devDoContractRules(call, rules, httptest.NewRequest("POST", "/", strings.NewReader(b))); err != nil || !called {
			t.Errorf("%s refused: %v", name, err)
		}
	}
}

func TestLoopbackHost(t *testing.T) {
	for h, want := range map[string]bool{"127.0.0.1:8080": true, "localhost:8080": true, "[::1]:8080": true, "evil.example:8080": false, "127.0.0.1.evil.example": false} {
		if loopbackHost(h) != want {
			t.Errorf("%s: got %v", h, !want)
		}
	}
}

// The static file server 404s directory listings and dotfiles; the root
// still serves index.html.
func TestStaticFiles(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"index.html", "app.js", ".env", "sub/x.js", ".git/config"} {
		p := filepath.Join(dir, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(f), 0o644)
	}
	h := staticFiles(http.FileServer(http.Dir(dir)))
	for path, want := range map[string]int{
		"/": 200, "/app.js": 200, "/sub/x.js": 200,
		"/sub/": 404, "/.env": 404, "/.git/config": 404, "/sub/../.git/config": 404,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d", path, rec.Code, want)
		}
		if path == "/" && !strings.Contains(rec.Body.String(), "index.html") {
			t.Errorf("/ served %q", rec.Body.String())
		}
	}
}

func TestConnectSrc(t *testing.T) {
	c := webConfig{
		RPC:          "https://rpc.example:443/",
		Relayer:      "https://r1.example,https://r2.example/x",
		VaultRelayer: "https://r1.example",
		Onion:        &webOnion{RPC: "http://abc.onion"},
	}
	got := c.connectSrc("https://asp.example/set.json, not a url")
	want := "'self' https://rpc.example:443 https://r1.example https://r2.example http://abc.onion https://asp.example"
	if got != want {
		t.Fatalf("connectSrc = %q, want %q", got, want)
	}
}

func TestKeyManifests(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "insert.vk"), []byte("vk"), 0o644); err != nil {
		t.Fatal(err)
	}
	serve := keyManifests(dir)
	w := httptest.NewRecorder()
	serve(w, httptest.NewRequest("GET", "/keys/insert.vk.json", nil), "insert.vk")
	var m struct {
		Files  []string
		Sha256 string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("vk"))
	if len(m.Files) != 1 || m.Files[0] != "keys/insert.vk" || m.Sha256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("manifest %+v", m)
	}
	w = httptest.NewRecorder()
	serve(w, httptest.NewRequest("GET", "/keys/withdraw.vk.json", nil), "withdraw.vk")
	if w.Code != 404 {
		t.Fatalf("missing key: status %d", w.Code)
	}
}
