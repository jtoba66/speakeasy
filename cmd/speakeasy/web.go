package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/gnolang/gno/gnovm/pkg/gnolang"
	"github.com/gnolang/gno/tm2/pkg/std"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/relay"
)

type webPool struct {
	Pool    string `json:"pool"`
	Relayer string `json:"relayer"`
}

// webConfig is served at /config.json for the web app.
type webConfig struct {
	RPC     string `json:"rpc"`
	ChainID string `json:"chainId"`
	// ChainName is shown in the app and offered to Adena when it lacks the
	// network; Explorer is a transaction URL with {hash}; Gnoweb links the vault.
	ChainName string `json:"chainName,omitempty"`
	Explorer  string `json:"explorer,omitempty"`
	Gnoweb    string `json:"gnoweb,omitempty"`
	Pool      string `json:"pool"`
	Relayer   string `json:"relayer"`
	// Pools lists pools of different note sizes, each with its relayer;
	// when set, the page shows a selector (Pool/Relayer are the default).
	Pools []webPool `json:"pools,omitempty"`
	// Vault is the shielded vault (variable amounts, private transfers);
	// VaultRelayer serves its /v1/vault endpoints.
	Vault        string `json:"vault,omitempty"`
	VaultRelayer string `json:"vaultRelayer,omitempty"`
	// Vaults lists further vaults (e.g. one per token) for the vault tab's
	// asset switcher; Vault/VaultRelayer are the first.
	Vaults []webPool `json:"vaults,omitempty"`
	// Swap enables private swaps between the vault and a token vault
	// through an adapter realm.
	Swap *webSwap `json:"swap,omitempty"`
	// Onion holds the endpoints to use when the page is opened at its onion
	// address (Tor Browser), so no request leaves Tor's onion network.
	Onion *webOnion `json:"onion,omitempty"`
	// DevSigner tells the page a test signer is available (never in production).
	DevSigner bool `json:"devSigner,omitempty"`
}

type webSwap struct {
	Adapter string `json:"adapter"` // adapter realm path
	Address string `json:"address"` // its address: the withdrawal recipient and re-shield depositor
	AMM     string `json:"amm"`     // AMM realm quoted from
	Vault   string `json:"vault"`   // the token vault the adapter swaps with
}

type webOnion struct {
	Self         string            `json:"self,omitempty"` // this app's onion URL, shown to clearnet visitors
	RPC          string            `json:"rpc,omitempty"`
	Relayer      string            `json:"relayer,omitempty"`
	VaultRelayer string            `json:"vaultRelayer,omitempty"`
	Pools        map[string]string `json:"pools,omitempty"` // pool path -> onion relayer
}

func cmdWeb(args []string) error {
	var cf chainFlags
	fs := newFlags("web")
	cf.register(fs)
	listen := fs.String("listen", "127.0.0.1:8080", "HTTP listen address")
	dir := fs.String("dir", "web", "directory with the built web app")
	publicRPC := fs.String("public-rpc", "", "node RPC URL as reachable from browsers (default: -remote)")
	relayer := fs.String("relayer-url", "", "relayer URL shown to users; a comma-separated list enables failover")
	extra := fs.String("pools", "", "extra pools for the selector, as path=relayerURL,path=relayerURL (several relayers: path=r1+r2)")
	vaultPath := fs.String("vault", defaultVault, "vault realm path (empty hides the vault)")
	extraVaults := fs.String("vaults", "", "more vaults for the asset switcher (e.g. token vaults), as path=relayerURL,... (several relayers: path=r1+r2)")
	swapAdapter := fs.String("swap-adapter", "", "adapter realm for private swaps between -vault and -swap-vault (empty: no swaps)")
	swapAMM := fs.String("swap-amm", "gno.land/r/speakeasytest/amm", "AMM realm the swap form quotes from")
	swapVault := fs.String("swap-vault", "", "token vault the adapter swaps with (default: the first -vaults entry)")
	vaultRelayer := fs.String("vault-relayer-url", "", "relayer URL for the vault (default: -relayer-url)")
	onionDir := fs.String("onion", "", "also serve as a Tor onion service, keeping its keys in this directory (needs the tor binary)")
	onionSelf := fs.String("onion-url", "", "this app's onion URL when tor is run separately (-onion sets it)")
	onionRPC := fs.String("onion-rpc", "", "node RPC onion URL for visitors on the onion address")
	onionRelayer := fs.String("onion-relayer-url", "", "relayer onion URL for visitors on the onion address")
	onionVaultRelayer := fs.String("onion-vault-relayer-url", "", "vault relayer onion URL (default: -onion-relayer-url)")
	chainName := fs.String("chain-name", "", "network name shown in the app (default: -chainid)")
	explorer := fs.String("explorer", "", "transaction explorer URL with {hash}, e.g. https://gnoscan.io/transactions/details?txhash={hash}&chainId=onyx-1")
	gnoweb := fs.String("gnoweb", "", "gnoweb URL of the vault, linked from the app")
	devSigner := fs.Bool("dev-signer", false, "TESTING ONLY: sign deposits server-side with the -key/-mnemonic account")
	allowConnect := fs.String("allow-connect", "", "more origins the page may connect to, comma-separated (an association-set provider's host, for example)")
	export := fs.String("export", "", "write the app as static files to this directory (for hosts like Cloudflare Pages) instead of serving it")
	fs.Parse(args)
	cf.server = true // operator command: no Tor for the server's own traffic

	if _, err := os.Stat(filepath.Join(*dir, "speakeasy.wasm")); err != nil {
		return errors.New("web app not built: run make web")
	}
	cfg := webConfig{RPC: cf.rpc, ChainID: cf.chainID, Pool: cf.pool, Relayer: *relayer, DevSigner: *devSigner,
		ChainName: *chainName, Explorer: *explorer, Gnoweb: *gnoweb}
	cfg.Vault, cfg.VaultRelayer = *vaultPath, *vaultRelayer
	if cfg.VaultRelayer == "" {
		cfg.VaultRelayer = *relayer
	}
	if *extraVaults != "" && cfg.Vault != "" {
		cfg.Vaults = append(cfg.Vaults, webPool{Pool: cfg.Vault, Relayer: cfg.VaultRelayer})
		for _, kv := range strings.Split(*extraVaults, ",") {
			p, r, _ := strings.Cut(strings.TrimSpace(kv), "=")
			cfg.Vaults = append(cfg.Vaults, webPool{Pool: p, Relayer: strings.ReplaceAll(r, "+", ",")})
		}
	}
	if *swapAdapter != "" && cfg.Vault != "" {
		sv := *swapVault
		if sv == "" && len(cfg.Vaults) > 1 {
			sv = cfg.Vaults[1].Pool
		}
		if sv == "" {
			return errors.New("-swap-adapter needs a token vault (-swap-vault or -vaults)")
		}
		cfg.Swap = &webSwap{Adapter: *swapAdapter, Address: gnolang.DerivePkgCryptoAddr(*swapAdapter).String(), AMM: *swapAMM, Vault: sv}
	}
	if *publicRPC != "" {
		cfg.RPC = *publicRPC
	}
	var onionPools map[string]string
	if *extra != "" {
		cfg.Pools = append(cfg.Pools, webPool{Pool: cf.pool, Relayer: *relayer})
		for _, kv := range strings.Split(*extra, ",") {
			p, r, _ := strings.Cut(strings.TrimSpace(kv), "=")
			r, onion, _ := strings.Cut(r, "|") // path=relayerURL|onionRelayerURL
			// '+' separates a pool's relayers; the page takes a comma list.
			cfg.Pools = append(cfg.Pools, webPool{Pool: p, Relayer: strings.ReplaceAll(r, "+", ",")})
			if onion != "" {
				if onionPools == nil {
					onionPools = map[string]string{}
				}
				onionPools[p] = strings.ReplaceAll(onion, "+", ",")
			}
		}
	}
	var serveOnion func(http.Handler)
	if *onionDir != "" && *devSigner {
		return errors.New("-dev-signer cannot be combined with -onion")
	}
	if *onionDir != "" {
		var err error
		if *onionSelf, serveOnion, err = startOnion(*onionDir); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "web app onion address: %s\n", *onionSelf)
	}
	if *onionVaultRelayer == "" {
		*onionVaultRelayer = *onionRelayer
	}
	if *onionSelf != "" || *onionRPC != "" || *onionRelayer != "" || onionPools != nil {
		cfg.Onion = &webOnion{Self: *onionSelf, RPC: *onionRPC, Relayer: *onionRelayer, VaultRelayer: *onionVaultRelayer, Pools: onionPools}
		if *onionSelf != "" && *onionRPC == "" {
			fmt.Fprintln(os.Stderr, "warning: no -onion-rpc: visitors on the onion address reach the node through a Tor exit")
		}
	}

	if *export != "" {
		if *devSigner {
			return errors.New("-dev-signer cannot be exported")
		}
		if err := exportSite(*dir, *export, cf.keys, cfg, cfg.connectSrc(*allowConnect)); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "static app written to %s (rpc %s, vault %s)\n", *export, cfg.RPC, cfg.Vault)
		return nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(cfg)
	})
	manifest, err := wasmManifest(*dir)
	if err != nil {
		return err
	}
	mux.Handle("GET /speakeasy.wasm.json", manifest)
	// Proving keys: only the files the prover needs, never anything else in -keys.
	keyManifest := keyManifests(cf.keys)
	mux.HandleFunc("GET /keys/{file}", func(w http.ResponseWriter, r *http.Request) {
		f, isManifest := strings.CutSuffix(r.PathValue("file"), ".json")
		switch f {
		case "insert.r1cs", "insert.pk", "insert.vk", "withdraw.r1cs", "withdraw.pk", "withdraw.vk",
			"transact.r1cs", "transact.pk", "transact.vk":
			if isManifest {
				keyManifest(w, r, f)
				return
			}
			w.Header().Set("Cache-Control", "public, max-age=86400")
			http.ServeFile(w, r, filepath.Join(cf.keys, f))
		default:
			http.NotFound(w, r)
		}
	})
	if *devSigner {
		host, _, err := net.SplitHostPort(*listen)
		if err != nil {
			return err
		}
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return errors.New("-dev-signer only listens on a loopback address")
		}
		fmt.Fprintln(os.Stderr, "WARNING: -dev-signer exposes a signing endpoint. Never use it outside local testing.")
		c, err := cf.dial(true)
		if err != nil {
			return err
		}
		mux.HandleFunc("POST /dev/docontract", func(w http.ResponseWriter, r *http.Request) {
			// A custom header forces a CORS preflight, which this server
			// never answers, so other websites cannot drive the signer.
			// The Host check defeats DNS rebinding (a hostile page whose
			// name resolves to 127.0.0.1 would otherwise be same-origin).
			if !loopbackHost(r.Host) || r.Header.Get("X-Speakeasy-Dev") != "1" || r.Header.Get("Content-Type") != "application/json" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			rules, err := devRulesFor(&cf, cfg)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			res, err := devDoContractRules(c, rules, r)
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				json.NewEncoder(w).Encode(map[string]any{"status": "failure", "message": err.Error()})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"hash": res.Hash, "height": res.Height, "gasUsed": res.GasUsed}})
		})
		mux.HandleFunc("GET /dev/account", func(w http.ResponseWriter, r *http.Request) {
			if !loopbackHost(r.Host) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			addr, err := c.Address()
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"address": addr.String(), "chainId": cf.chainID}})
		})
	}
	mime.AddExtensionType(".webmanifest", "application/manifest+json")
	mux.Handle("/", staticFiles(http.FileServer(http.Dir(*dir))))
	h := securityHeaders(cfg.connectSrc(*allowConnect), wasmMIME(mux))
	if serveOnion != nil {
		serveOnion(h)
	}
	fmt.Fprintf(os.Stderr, "web app on http://%s (rpc %s, pool %s)\n", *listen, cfg.RPC, cfg.Pool)
	return relay.ListenAndServe(*listen, h)
}

// staticFiles hides what http.FileServer would otherwise show: directory
// listings (any path ending in / but the root, which serves index.html)
// and dotfiles or dot-directories (.git, .env, ...).
func staticFiles(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != "/" && strings.HasSuffix(p, "/") {
			http.NotFound(w, r)
			return
		}
		for _, seg := range strings.Split(p, "/") {
			if strings.HasPrefix(seg, ".") {
				http.NotFound(w, r)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// wasmManifest serves speakeasy.wasm.json for a prover served as one file,
// as the static export does for one served in parts: the files and their
// SHA-256, which worker.js checks before running the prover.
func wasmManifest(webDir string) (http.Handler, error) {
	wasm, err := os.ReadFile(filepath.Join(webDir, "speakeasy.wasm"))
	if err != nil {
		return nil, errors.New("web app not built: run make web")
	}
	sum := sha256.Sum256(wasm)
	m, _ := json.Marshal(map[string]any{"files": []string{"speakeasy.wasm"}, "sha256": hex.EncodeToString(sum[:])})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(m)
	}), nil
}

// keyManifests serves keys/<file>.json for a key served as one file, as
// wasmManifest does for the prover. Each file is hashed on its first request.
func keyManifests(dir string) func(http.ResponseWriter, *http.Request, string) {
	var mu sync.Mutex
	cache := map[string][]byte{}
	return func(w http.ResponseWriter, r *http.Request, f string) {
		mu.Lock()
		m, ok := cache[f]
		if !ok {
			b, err := os.ReadFile(filepath.Join(dir, f))
			if err != nil {
				mu.Unlock()
				http.NotFound(w, r)
				return
			}
			sum := sha256.Sum256(b)
			m, _ = json.Marshal(map[string]any{"files": []string{"keys/" + f}, "sha256": hex.EncodeToString(sum[:])})
			cache[f] = m
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write(m)
	}
}

// csp is the page's Content-Security-Policy: no third-party code, no
// framing, and connections only to connectSrc.
func csp(connectSrc string) string {
	return "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self'; connect-src " + connectSrc +
		"; img-src 'self' data:; style-src 'self'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}

// connectSrc lists the origins the app may connect to: its own, the node
// and every relayer in its config, plus extra (comma-separated). Anything
// else, such as a script injected into the page, cannot send data out.
func (c webConfig) connectSrc(extra string) string {
	seen := map[string]bool{"'self'": true}
	out := []string{"'self'"}
	add := func(list string) {
		for _, raw := range strings.Split(list, ",") {
			u, err := url.Parse(strings.TrimSpace(raw))
			if err != nil || u.Scheme == "" || u.Host == "" {
				continue
			}
			o := u.Scheme + "://" + u.Host
			if !seen[o] {
				seen[o] = true
				out = append(out, o)
			}
		}
	}
	add(c.RPC)
	add(c.Relayer)
	add(c.VaultRelayer)
	for _, p := range append(append([]webPool{}, c.Pools...), c.Vaults...) {
		add(p.Relayer)
	}
	if o := c.Onion; o != nil {
		add(o.RPC)
		add(o.Relayer)
		add(o.VaultRelayer)
		for _, r := range o.Pools {
			add(r)
		}
	}
	add(extra)
	return strings.Join(out, " ")
}

// securityHeaders adds the CSP and keeps the app's URLs out of referrers.
func securityHeaders(connectSrc string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", csp(connectSrc))
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		h.ServeHTTP(w, r)
	})
}

// wasmMIME makes sure .wasm is served with the type streaming compile needs.
// It also asks browsers to revalidate files before reusing them (a cheap
// 304 when unchanged), so an update to the page reaches everyone at once
// instead of mixing an old script with a new server. Handlers that set
// their own Cache-Control (the proving keys) override this.
func wasmMIME(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		if strings.HasSuffix(r.URL.Path, ".wasm") {
			w.Header().Set("Content-Type", "application/wasm")
		}
		h.ServeHTTP(w, r)
	})
}

// devDoContract accepts the payload the page sends to Adena's DoContract
// and executes its single /vm.m_call message on the configured pool.
// It also accepts the vault's Transact when the attached coins equal the
// deposit's ext_amount argument.
// devVaultCap bounds one dev-signer vault deposit.
const devVaultCap = 10_000_000

// loopbackHost accepts only Host headers naming the loopback interface.
func loopbackHost(host string) bool {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "[::1]"
}

type devCaller interface {
	Call(fn string, send std.Coins, args ...string) (*chain.TxResult, error)
	CallPath(path, fn string, send std.Coins, args ...string) (*chain.TxResult, error)
	CallMany(calls []chain.Call) (*chain.TxResult, error)
}

// devRealm is what the dev signer may pay into one realm: exactly price
// (a pool's note plus its deposit fee), or, for the vault (price 0), a
// deposit of up to devVaultCap base units.
type devRealm struct {
	price int64
	asset chain.AssetInfo
}

// devRules lists the realms the dev signer may deposit into.
type devRules struct {
	pools  map[string]devRealm
	vaults map[string]chain.AssetInfo // vault path -> what it holds
}

// devRulesFor reads each configured pool's price and asset, and the vault's asset.
func devRulesFor(cf *chainFlags, cfg webConfig) (devRules, error) {
	rules := devRules{pools: map[string]devRealm{}, vaults: map[string]chain.AssetInfo{}}
	pools := []string{cf.pool}
	for _, p := range cfg.Pools {
		pools = append(pools, p.Pool)
	}
	for _, p := range pools {
		if _, done := rules.pools[p]; done {
			continue
		}
		pc := *cf
		pc.pool = p
		c, err := pc.dial(false)
		if err != nil {
			return rules, err
		}
		d, err := c.Denomination()
		if err != nil {
			return rules, err
		}
		f, err := c.DepositFee()
		if err != nil {
			return rules, err
		}
		a, err := c.Asset()
		if err != nil {
			return rules, err
		}
		rules.pools[p] = devRealm{d + f, a}
	}
	vaults := []string{}
	if cfg.Vault != "" {
		vaults = append(vaults, cfg.Vault)
	}
	for _, v := range cfg.Vaults {
		vaults = append(vaults, v.Pool)
	}
	for _, v := range vaults {
		if _, done := rules.vaults[v]; done {
			continue
		}
		vc := *cf
		vc.pool = v
		c, err := vc.dial(false)
		if err != nil {
			return rules, err
		}
		a, err := c.Asset()
		if err != nil {
			return rules, err
		}
		rules.vaults[v] = a
	}
	return rules, nil
}

func devDoContract(c devCaller, pool, vaultPath string, denom int64, r *http.Request) (*chain.TxResult, error) {
	return devDoContractRules(c, devRules{pools: map[string]devRealm{pool: {denom, gnotAsset}}, vaults: map[string]chain.AssetInfo{vaultPath: gnotAsset}}, r)
}

type devMsg struct {
	Type  string `json:"type"`
	Value struct {
		Send    string   `json:"send"`
		PkgPath string   `json:"pkg_path"`
		Func    string   `json:"func"`
		Args    []string `json:"args"`
	} `json:"value"`
}

// devDoContractRules signs only deposits: one call with coins for GNOT,
// or for a token an Approve of exactly the deposit for that realm followed
// by the call, as one transaction.
func devDoContractRules(c devCaller, rules devRules, r *http.Request) (*chain.TxResult, error) {
	var req struct {
		Messages []devMsg `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, err
	}
	if len(req.Messages) < 1 || len(req.Messages) > 2 {
		return nil, errors.New("expected one /vm.m_call message (two for a token deposit: Approve, then the call)")
	}
	for _, m := range req.Messages {
		if m.Type != "/vm.m_call" {
			return nil, errors.New("only /vm.m_call messages")
		}
	}
	m := req.Messages[len(req.Messages)-1].Value
	send, err := std.ParseCoins(m.Send)
	if err != nil {
		return nil, err
	}
	// What the call pays in, and in which asset.
	var amount int64
	var asset chain.AssetInfo
	switch {
	case rules.vaults[m.PkgPath].Key != "" && m.Func == "Transact":
		if len(m.Args) != 14 {
			return nil, errors.New("Transact takes 14 arguments")
		}
		ext, err := strconv.ParseInt(m.Args[8], 10, 64)
		// A withdrawal sent by the wallet itself: no coins attached, no
		// relayer fee. The signer only pays gas.
		if err == nil && ext < 0 && ext >= -devVaultCap && len(req.Messages) == 1 && send.IsZero() && m.Args[9] == "0" {
			log.Printf("dev-signer: %s.Transact withdrawal %d", m.PkgPath, -ext)
			return c.CallPath(m.PkgPath, m.Func, send, m.Args...)
		}
		if err != nil || ext <= 0 || ext > devVaultCap {
			return nil, errors.New("dev signer only sends vault deposits of up to 10 GNOT (or 10000000 token base units)")
		}
		amount, asset = ext, rules.vaults[m.PkgPath]
	case m.Func == "Deposit":
		p, ok := rules.pools[m.PkgPath]
		if !ok {
			return nil, fmt.Errorf("dev signer only deposits into the configured pools, not %s", m.PkgPath)
		}
		amount, asset = p.price, p.asset
	default:
		return nil, errors.New("dev signer only signs pool deposits and vault deposits")
	}
	if !asset.IsToken() {
		if len(req.Messages) != 1 || !send.IsEqual(std.Coins{{Denom: "ugnot", Amount: amount}}) {
			return nil, fmt.Errorf("dev signer only sends exactly %dugnot with this call, in one message", amount)
		}
		log.Printf("dev-signer: %s.%s send=%s", m.PkgPath, m.Func, send)
		return c.CallPath(m.PkgPath, m.Func, send, m.Args...)
	}
	// Token: Approve(realm, amount) on the token realm, then the call with no coins.
	if len(req.Messages) != 2 || !send.IsZero() {
		return nil, errors.New("a token deposit is Approve then the call, attaching no coins")
	}
	ap := req.Messages[0].Value
	spender := gnolang.DerivePkgCryptoAddr(m.PkgPath).String()
	if ap.PkgPath != chain.TokenRealm(asset.Key) || ap.Func != "Approve" || ap.Send != "" ||
		len(ap.Args) != 2 || ap.Args[0] != spender || ap.Args[1] != strconv.FormatInt(amount, 10) {
		return nil, fmt.Errorf("dev signer only approves exactly %d of %s for %s", amount, asset.Key, m.PkgPath)
	}
	log.Printf("dev-signer: %s.Approve %d + %s.%s", ap.PkgPath, amount, m.PkgPath, m.Func)
	return c.CallMany([]chain.Call{{Path: ap.PkgPath, Func: ap.Func, Args: ap.Args}, {Path: m.PkgPath, Func: m.Func, Args: m.Args}})
}
