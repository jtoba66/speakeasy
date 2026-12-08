package main

import (
	"os"
	"strings"
	"testing"

	"github.com/gnolang/gno/gnovm/pkg/gnolang"
	"github.com/gnolang/gno/tm2/pkg/std"
)

func TestParseGNOT(t *testing.T) {
	for in, want := range map[string]int64{"1": 1_000_000, "10": 10_000_000, "0.5": 500_000, "2.000001": 2_000_001, "100": 100_000_000} {
		got, err := parseGNOT(in)
		if err != nil || got != want {
			t.Errorf("parseGNOT(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "x", "-1", "1.0000001", "1e3"} {
		if _, err := parseGNOT(bad); err == nil {
			t.Errorf("parseGNOT(%q) accepted", bad)
		}
	}
}

func TestRealmFilesSetsDenomination(t *testing.T) {
	files, err := realmFiles("../../realm/r/speakeasy/pool", "gno.land/r/x/pool10", 10_000_000, 2_000, "", nil, protocolCfg{})
	if err != nil {
		t.Fatal(err)
	}
	var sawPool, sawMod bool
	for _, f := range files {
		if strings.HasSuffix(f.Name, "_test.gno") || strings.HasSuffix(f.Name, "_filetest.gno") {
			t.Fatalf("test file %s included", f.Name)
		}
		if f.Name == "pool.gno" {
			sawPool = strings.Contains(f.Body, "const Denomination int64 = 10000000\n") && strings.Contains(f.Body, "\npackage pool10\n") && strings.Contains(f.Body, "const DepositFee int64 = 2000\n")
		}
		if f.Name == "gnomod.toml" {
			sawMod = strings.Contains(f.Body, `module = "gno.land/r/x/pool10"`)
		}
	}
	if !sawPool || !sawMod {
		t.Fatalf("denomination rewritten: %v, module rewritten: %v", sawPool, sawMod)
	}
}

func TestSplitAmount(t *testing.T) {
	got, err := splitAmount(23_000_000, []int64{1_000_000, 10_000_000, 100_000_000})
	if err != nil {
		t.Fatal(err)
	}
	if got[10_000_000] != 2 || got[1_000_000] != 3 || got[100_000_000] != 0 {
		t.Fatalf("split = %v", got)
	}
	if _, err := splitAmount(1_500_000, []int64{1_000_000}); err == nil {
		t.Fatal("non-multiple accepted")
	}
}

func TestRealmFilesRejectsBadName(t *testing.T) {
	if _, err := realmFiles("../../realm/r/speakeasy/pool", "gno.land/r/x/Pool-10", 1_000_000, 0, "", nil, protocolCfg{}); err == nil {
		t.Fatal("invalid package name accepted")
	}
}

func TestRealmFilesVault(t *testing.T) {
	files, err := realmFiles("../../realm/r/speakeasy/vault", "gno.land/r/x/vault2", 1_000_000, 0, "", nil, protocolCfg{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f.Name, ".gno") && !strings.Contains(f.Body, "package vault2\n") {
			t.Errorf("%s: package not renamed", f.Name)
		}
		if f.Name == "gnomod.toml" && !strings.Contains(f.Body, `"gno.land/r/x/vault2"`) {
			t.Errorf("module path not rewritten")
		}
	}
}

func TestPkgName(t *testing.T) {
	for path, want := range map[string]string{
		"gno.land/r/x/speakeasy":     "speakeasy",
		"gno.land/r/x/speakeasy/v0":  "speakeasy",
		"gno.land/r/x/speakeasy/v12": "speakeasy",
		"gno.land/r/x/v01":           "v01", // not a version suffix
	} {
		if got, err := pkgName(path); err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", path, got, err, want)
		}
	}
	for _, path := range []string{"gno.land/r/x/a/v1/v2", "gno.land/r/x/Speakeasy", "gno.land/r/x/speak-easy/v0"} {
		if got, err := pkgName(path); err == nil {
			t.Errorf("%s: accepted as %q", path, got)
		}
	}
}

func TestRealmFilesVersionedPath(t *testing.T) {
	files, err := realmFiles("../../realm/r/speakeasy/vault", "gno.land/r/x/speakeasy/v0", 1_000_000, 0, "", nil, protocolCfg{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f.Name, ".gno") && !strings.Contains(f.Body, "package speakeasy\n") {
			t.Errorf("%s: package not named speakeasy", f.Name)
		}
		if f.Name == "gnomod.toml" && !strings.Contains(f.Body, `"gno.land/r/x/speakeasy/v0"`) {
			t.Errorf("module path not rewritten")
		}
	}
}

func TestRealmFilesSetsASP(t *testing.T) {
	files, err := realmFiles("../../realm/r/speakeasy/pool", "gno.land/r/x/poolasp", 1_000_000, 0, "g1provider", nil, protocolCfg{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Name == "asp.gno" && !strings.Contains(f.Body, `const ASP = "g1provider"`) {
			t.Fatal("ASP not written")
		}
	}
}

func TestRealmFilesToken(t *testing.T) {
	body, err := os.ReadFile("../../realm/assets/grc20.gno")
	if err != nil {
		t.Fatal(err)
	}
	const key = "gno.land/r/me/tok.TOK"
	for _, src := range []string{"pool", "vault"} {
		files, err := realmFiles("../../realm/r/speakeasy/"+src, "gno.land/r/x/"+src+"tok", 1_000_000, 0, "", &assetFile{key: key, body: body}, protocolCfg{})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range files {
			if f.Name != "asset.gno" {
				continue
			}
			found = true
			if !strings.Contains(f.Body, `const AssetKey = "`+key+`"`) || !strings.Contains(f.Body, "package "+src+"tok\n") || !strings.Contains(f.Body, "grc20reg") {
				t.Errorf("%s: token asset file not installed:\n%s", src, f.Body[:200])
			}
		}
		if !found {
			t.Errorf("%s: no asset.gno", src)
		}
	}
}

func TestParseUnits(t *testing.T) {
	for _, c := range []struct {
		in   string
		dec  int
		want int64
	}{{"1", 6, 1_000_000}, {"0.5", 6, 500_000}, {"1.2345", 4, 12_345}, {"100", 4, 1_000_000}, {"7", 0, 7}} {
		if got, err := parseUnits(c.in, c.dec); err != nil || got != c.want {
			t.Errorf("parseUnits(%q, %d) = %d, %v; want %d", c.in, c.dec, got, err, c.want)
		}
	}
	if _, err := parseUnits("1.23456", 4); err == nil {
		t.Error("too many decimals accepted")
	}
	if _, err := parseUnits("0.1", 0); err == nil {
		t.Error("decimals accepted for a 0-decimal unit")
	}
}

func TestProtocolFeeConfig(t *testing.T) {
	const tr = "g1jg8mtutu9khhfwc4nxmuhcpftf0pajdhfvsqf5"
	pc, err := parseProtocolFee("0.75", tr, "gno.land/r/x/pool")
	if err != nil || pc.bps != 75 || pc.treasury != tr {
		t.Fatalf("0.75%%: %+v %v", pc, err)
	}
	if pc, err := parseProtocolFee("0", "", "gno.land/r/x/pool"); err != nil || pc.bps != 0 {
		t.Fatalf("no fee: %+v %v", pc, err)
	}
	for _, bad := range [][2]string{{"1.01", tr}, {"2", tr}, {"0.5", ""}, {"0.5", "g1bad"}, {"0.001", tr}} {
		if _, err := parseProtocolFee(bad[0], bad[1], "gno.land/r/x/pool"); err == nil {
			t.Errorf("accepted fee %s%% treasury %q", bad[0], bad[1])
		}
	}
	self := gnolang.DerivePkgCryptoAddr("gno.land/r/x/pool").String()
	if _, err := parseProtocolFee("0.5", self, "gno.land/r/x/pool"); err == nil {
		t.Error("accepted the realm as its own treasury")
	}
	for _, src := range []string{"pool", "vault"} {
		files, err := realmFiles("../../realm/r/speakeasy/"+src, "gno.land/r/x/"+src+"fee", 1_000_000, 0, "", nil, pc)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if f.Name == "fees.gno" && (!strings.Contains(f.Body, "const ProtocolFeeBps int64 = 75") || !strings.Contains(f.Body, `const Treasury = "`+tr+`"`)) {
				t.Errorf("%s: fee not written", src)
			}
		}
	}
}

func TestSetAbout(t *testing.T) {
	files, err := realmFiles("../../realm/r/speakeasy/vault", "gno.land/r/test/vault", 1_000_000, 0, "", nil, protocolCfg{})
	if err != nil {
		t.Fatal(err)
	}
	keys := `multi-party ceremony, 12 contributions, transcript sha256 ab$1 "quoted"`
	if err := setAbout(files, keys, ""); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Name != "about.gno" {
			continue
		}
		if !strings.Contains(f.Body, `const Keys = "multi-party ceremony, 12 contributions, transcript sha256 ab$1 \"quoted\""`) {
			t.Fatalf("keys line not set:\n%s", f.Body)
		}
		if !strings.Contains(f.Body, `const Notice = "A prototype, not audited at the time of deployment. Not for real funds."`) {
			t.Fatal("an empty -notice should keep the default")
		}
	}
	pool, err := realmFiles("../../realm/r/speakeasy/pool", "gno.land/r/test/pool", 1_000_000, 0, "", nil, protocolCfg{})
	if err != nil {
		t.Fatal(err)
	}
	if err := setAbout(pool, "x", ""); err == nil {
		t.Fatal("the pool has no about.gno: -keys-note should be refused")
	}
	if err := setAbout(pool, "", ""); err != nil {
		t.Fatalf("no values: nothing to do, got %v", err)
	}
}

func TestDevKeys(t *testing.T) {
	about := &std.MemFile{Name: "about.gno"}
	dev := &std.MemFile{Name: "vk.gno", Body: "// " + devOrigin + "\n"}
	cer := &std.MemFile{Name: "vk.gno", Body: "// " + ceremonyOrigin + "\n"}
	if !devKeys([]*std.MemFile{about, dev}) {
		t.Error("a vault with setup keys should get the development keys note")
	}
	if devKeys([]*std.MemFile{about, cer}) {
		t.Error("a vault with ceremony keys should keep the ceremony note")
	}
	if devKeys([]*std.MemFile{dev}) {
		t.Error("the pool has no about.gno: nothing to set")
	}
}
