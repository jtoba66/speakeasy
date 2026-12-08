package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/gnolang/gno/gnovm/pkg/gnolang"
	"github.com/gnolang/gno/tm2/pkg/crypto"
	"github.com/gnolang/gno/tm2/pkg/std"
)

func cmdDeploy(args []string) error {
	var cf chainFlags
	fs := newFlags("deploy")
	cf.register(fs)
	src := fs.String("src", "realm/r/speakeasy/pool", "realm source directory (realm/r/speakeasy/vault for the vault)")
	denom := fs.String("denom", "1", "note size in GNOT for this pool (e.g. 1, 10, 100)")
	depFee := fs.String("deposit-fee", "0", "extra GNOT per deposit, paid to whoever inserts it (e.g. 0.002)")
	aspAddr := fs.String("asp", "", "association-set provider address (Privacy Pools); empty: none")
	token := fs.String("token", "", "hold this GRC20 token instead of GNOT (its grc20reg key, e.g. gno.land/r/demo/defi/foo20.FOO); -denom and -deposit-fee are then in that token")
	tokenSrc := fs.String("token-src", "realm/assets/grc20.gno", "the GRC20 asset file installed with -token")
	pfee := fs.String("protocol-fee", "0", "protocol fee on every withdrawal, in percent (e.g. 0.75; at most 1), paid to -treasury")
	treasury := fs.String("treasury", "", "address that receives the protocol fee")
	keysNote := fs.String("keys-note", "", "vault: where this deployment's proving keys came from, shown on its realm page (default: the ceremony note, or the development keys note when vk.gno came from speakeasy setup)")
	notice := fs.String("notice", "", "vault: this deployment's status line on its realm page (default: prototype, not audited, not for real funds)")
	fs.Parse(args)
	cf.server = true // operator command: no Tor for the server's own traffic
	if *aspAddr != "" {
		if _, err := crypto.AddressFromBech32(*aspAddr); err != nil {
			return fmt.Errorf("-asp: %w", err)
		}
	}
	if cf.pool == "" || !strings.HasPrefix(cf.pool, "gno.land/r/") {
		return errors.New("-pool must be the realm path to deploy, e.g. gno.land/r/yourname/pool")
	}
	c, err := cf.dial(true)
	if err != nil {
		return err
	}
	// Amounts are in the asset's unit: GNOT (6 decimals), or the token's.
	decimals, unit := 6, "GNOT"
	var asset *assetFile
	if *token != "" {
		if decimals, unit, err = tokenUnit(c, *token); err != nil {
			return err
		}
		body, err := os.ReadFile(*tokenSrc)
		if err != nil {
			return fmt.Errorf("-token-src: %w", err)
		}
		asset = &assetFile{key: *token, body: body}
	}
	fee, err := parseUnits(*depFee, decimals)
	if err != nil {
		return err
	}
	units, err := parseUnits(*denom, decimals)
	if err != nil {
		return err
	}
	if min := pow10(decimals) / 10; units < min {
		return fmt.Errorf("-denom must be at least 0.1 %s so relayer fees stay a small share", unit)
	}
	pc, err := parseProtocolFee(*pfee, *treasury, cf.pool)
	if err != nil {
		return err
	}
	files, err := realmFiles(*src, cf.pool, units, fee, *aspAddr, asset, pc)
	if err != nil {
		return err
	}
	if *keysNote == "" && devKeys(files) {
		*keysNote = devKeysNote
	}
	if err := setAbout(files, *keysNote, *notice); err != nil {
		return err
	}
	res, err := c.AddPackage(cf.pool, files)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("with %s %s notes", *denom, unit)
	if _, err := os.Stat(filepath.Join(*src, "vault.gno")); err == nil {
		what = fmt.Sprintf("(vault: any amount of %s)", unit)
	}
	if pc.bps > 0 {
		what += fmt.Sprintf(", protocol fee %s%% to %s", *pfee, pc.treasury)
	}
	fmt.Printf("deployed %s %s (%d files, tx %s, gas %d)\n", cf.pool, what, len(files), res.Hash, res.GasUsed)
	fmt.Println("on chains with an inert code policy (mainnet), the package activates once the approver enables it")
	return nil
}

var (
	keysLine     = regexp.MustCompile(`(?m)^const Keys = ".*"$`)
	noticeLine   = regexp.MustCompile(`(?m)^const Notice = ".*"$`)
	moduleLine   = regexp.MustCompile(`(?m)^module\s*=\s*".*"$`)
	denomLine    = regexp.MustCompile(`(?m)^const Denomination int64 = [0-9_]+$`)
	feeLine      = regexp.MustCompile(`(?m)^const DepositFee int64 = [0-9_]+$`)
	aspLine      = regexp.MustCompile(`(?m)^const ASP = ".*"$`)
	packageLine  = regexp.MustCompile(`(?m)^package (pool|vault)$`)
	assetKeyLine = regexp.MustCompile(`(?m)^const AssetKey = ".*"$`)
	pfeeLine     = regexp.MustCompile(`(?m)^const ProtocolFeeBps int64 = [0-9_]+$`)
	treasuryLine = regexp.MustCompile(`(?m)^const Treasury = ".*"$`)
	identifier   = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	versionElem  = regexp.MustCompile(`^v(0|[1-9][0-9]*)$`)
)

// parseGNOT reads a decimal GNOT amount ("1", "0.5", "100") as ugnot.
func parseGNOT(s string) (int64, error) { return parseUnits(s, 6) }

// parseUnits reads a decimal amount in a unit with the given decimals as
// base units ("1.5" with 4 decimals is 15000).
func parseUnits(s string, decimals int) (int64, error) {
	whole, frac, _ := strings.Cut(strings.TrimSpace(s), ".")
	if len(frac) > decimals {
		return 0, fmt.Errorf("%q has more than %d decimals", s, decimals)
	}
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || w < 0 {
		return 0, fmt.Errorf("bad amount %q", s)
	}
	var f int64
	if frac != "" {
		if f, err = strconv.ParseInt(frac+strings.Repeat("0", decimals-len(frac)), 10, 64); err != nil {
			return 0, fmt.Errorf("bad amount %q", s)
		}
	}
	scale := pow10(decimals)
	if w > (1<<62)/scale {
		return 0, fmt.Errorf("amount %q too large", s)
	}
	return w*scale + f, nil
}

func pow10(n int) int64 {
	p := int64(1)
	for i := 0; i < n; i++ {
		p *= 10
	}
	return p
}

// protocolCfg is the protocol fee written into fees.gno.
type protocolCfg struct {
	bps      int64  // basis points, at most maxProtocolFeeBps
	treasury string // receives the fee
}

// maxProtocolFeeBps mirrors the realm's hard cap (1%).
const maxProtocolFeeBps = 100

// parseProtocolFee reads a percentage ("0.75") as basis points and checks
// the treasury.
func parseProtocolFee(pct, treasury, realmPath string) (protocolCfg, error) {
	bps, err := parseUnits(pct, 2)
	if err != nil {
		return protocolCfg{}, fmt.Errorf("-protocol-fee: %w (a percentage with at most 2 decimals, e.g. 0.75)", err)
	}
	if bps > maxProtocolFeeBps {
		return protocolCfg{}, fmt.Errorf("-protocol-fee %s%% is above the 1%% cap", pct)
	}
	if bps == 0 {
		return protocolCfg{}, nil
	}
	if _, err := crypto.AddressFromBech32(treasury); err != nil {
		return protocolCfg{}, fmt.Errorf("-treasury: a protocol fee needs a valid g1 address: %w", err)
	}
	if treasury == gnolang.DerivePkgCryptoAddr(realmPath).String() {
		return protocolCfg{}, errors.New("-treasury cannot be the realm itself")
	}
	return protocolCfg{bps: bps, treasury: treasury}, nil
}

// assetFile is the GRC20 asset.gno to install, with its token key.
type assetFile struct {
	key  string
	body []byte
}

// tokenUnit checks a token key against the registry and returns its
// decimals and symbol.
func tokenUnit(c interface {
	TokenInfo(string) (string, int, error)
}, key string) (int, string, error) {
	if !strings.HasPrefix(key, "gno.land/r/") || strings.ContainsAny(key, " \"\n") {
		return 0, "", fmt.Errorf("-token %q: want a grc20reg key such as gno.land/r/demo/defi/foo20.FOO", key)
	}
	sym, dec, err := c.TokenInfo(key)
	if err != nil {
		return 0, "", fmt.Errorf("-token %s is not in the GRC20 registry: %w", key, err)
	}
	if dec < 0 || dec > 18 {
		return 0, "", fmt.Errorf("-token %s has %d decimals; supported: 0 to 18", key, dec)
	}
	return dec, sym, nil
}

// pkgName is the package name gno.land requires at path: its last element,
// or the one before a version suffix (gno.land/r/x/speakeasy/v0 is package
// speakeasy).
func pkgName(path string) (string, error) {
	elems := strings.Split(path, "/")
	name := elems[len(elems)-1]
	if versionElem.MatchString(name) && len(elems) > 1 {
		name = elems[len(elems)-2]
		if versionElem.MatchString(name) {
			return "", fmt.Errorf("%s: a path cannot end in two version suffixes", path)
		}
	}
	if !identifier.MatchString(name) {
		return "", fmt.Errorf("the package name %q from %s must be a lowercase identifier", name, path)
	}
	return name, nil
}

// realmFiles collects the deployable files: sources (no tests), gnomod.toml
// with its module path rewritten to the target path, the note size written
// into pool.gno, and, for a token pool or vault, the GRC20 asset file in
// place of asset.gno.
func realmFiles(dir, path string, denom, depositFee int64, aspAddr string, asset *assetFile, pc protocolCfg) ([]*std.MemFile, error) {
	name, err := pkgName(path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []*std.MemFile
	for _, e := range entries {
		fname := e.Name()
		if e.IsDir() || strings.HasSuffix(fname, "_test.gno") || strings.HasSuffix(fname, "_filetest.gno") {
			continue
		}
		if !strings.HasSuffix(fname, ".gno") && fname != "gnomod.toml" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, fname))
		if err != nil {
			return nil, err
		}
		if fname == "asset.gno" && asset != nil {
			if !assetKeyLine.Match(asset.body) {
				return nil, errors.New("token asset file: AssetKey line not found")
			}
			body = assetKeyLine.ReplaceAll(asset.body, []byte(fmt.Sprintf("const AssetKey = %q", asset.key)))
		}
		if fname == "gnomod.toml" {
			body = moduleLine.ReplaceAll(body, []byte(fmt.Sprintf("module = %q", path)))
		} else {
			body = packageLine.ReplaceAll(body, []byte("package "+name))
		}
		if fname == "pool.gno" {
			if !denomLine.Match(body) {
				return nil, errors.New("pool.gno: Denomination line not found")
			}
			body = denomLine.ReplaceAll(body, []byte(fmt.Sprintf("const Denomination int64 = %d", denom)))
			if !feeLine.Match(body) {
				return nil, errors.New("pool.gno: DepositFee line not found")
			}
			body = feeLine.ReplaceAll(body, []byte(fmt.Sprintf("const DepositFee int64 = %d", depositFee)))
		}
		if fname == "fees.gno" {
			if !pfeeLine.Match(body) || !treasuryLine.Match(body) {
				return nil, errors.New("fees.gno: ProtocolFeeBps or Treasury line not found")
			}
			body = pfeeLine.ReplaceAll(body, []byte(fmt.Sprintf("const ProtocolFeeBps int64 = %d", pc.bps)))
			body = treasuryLine.ReplaceAll(body, []byte(fmt.Sprintf("const Treasury = %q", pc.treasury)))
		}
		if fname == "asp.gno" {
			if !aspLine.Match(body) {
				return nil, errors.New("asp.gno: ASP line not found")
			}
			body = aspLine.ReplaceAll(body, []byte(fmt.Sprintf("const ASP = %q", aspAddr)))
		}
		files = append(files, &std.MemFile{Name: fname, Body: string(body)})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	if len(files) < 2 {
		return nil, fmt.Errorf("no realm sources in %s", dir)
	}
	return files, nil
}

// setAbout writes the vault's deploy-time description (about.gno): where
// its proving keys came from and its status line. Empty values keep the
// defaults in the source. Realms without about.gno (the pool) are refused
// only if a value was given.
// devKeysNote is the vault's Keys line for keys from `speakeasy setup`.
const devKeysNote = "development keys from a single-party setup, so whoever ran the setup could forge proofs."

// devKeys reports whether the vault's vk.gno holds keys from `speakeasy
// setup`, so a test deployment never shows the ceremony note.
func devKeys(files []*std.MemFile) bool {
	hasAbout, dev := false, false
	for _, f := range files {
		switch f.Name {
		case "about.gno":
			hasAbout = true
		case "vk.gno":
			dev = strings.Contains(f.Body, devOrigin)
		}
	}
	return hasAbout && dev
}

func setAbout(files []*std.MemFile, keys, notice string) error {
	if keys == "" && notice == "" {
		return nil
	}
	for _, f := range files {
		if f.Name != "about.gno" {
			continue
		}
		b := []byte(f.Body)
		for _, r := range []struct {
			re   *regexp.Regexp
			name string
			val  string
		}{{keysLine, "Keys", keys}, {noticeLine, "Notice", notice}} {
			if r.val == "" {
				continue
			}
			if !r.re.Match(b) {
				return fmt.Errorf("about.gno: %s line not found", r.name)
			}
			b = r.re.ReplaceAllLiteral(b, []byte(fmt.Sprintf("const %s = %q", r.name, r.val)))
		}
		f.Body = string(b)
		return nil
	}
	return errors.New("-keys-note and -notice are for the vault (it has no about.gno)")
}
