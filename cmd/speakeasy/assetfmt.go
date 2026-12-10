package main

import (
	"fmt"
	"strconv"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/relay"
)

// relayAsset is the asset a relayer reports its fees in.
func relayAsset(in relay.Info) chain.AssetInfo {
	if in.Asset == "" || in.Asset == "ugnot" {
		return gnotAsset
	}
	return chain.AssetInfo{Key: in.Asset, Symbol: in.Symbol, Decimals: in.Decimals}
}

// Amounts in a realm's asset: GNOT prints as ugnot (as always), a GRC20
// token as a decimal amount with its symbol.

var gnotAsset = chain.AssetInfo{Key: "ugnot", Symbol: "GNOT", Decimals: 6}

// assetOf returns what c's realm holds.
func assetOf(c *chain.Client) (chain.AssetInfo, error) { return c.Asset() }

// amt formats base units.
func amt(a chain.AssetInfo, u int64) string {
	if !a.IsToken() {
		return fmt.Sprintf("%d ugnot", u)
	}
	return fmtUnits(u, a.Decimals) + " " + a.Symbol
}

// parseAmt reads a decimal amount ("2", "0.5") in the asset's unit.
func parseAmt(a chain.AssetInfo, s string) (int64, error) {
	if a.Decimals == 0 && a.Key == "" {
		a = gnotAsset
	}
	return parseUnits(s, a.Decimals)
}

func fmtUnits(u int64, decimals int) string {
	neg := u < 0
	if neg {
		u = -u
	}
	scale := pow10(decimals)
	s := strconv.FormatInt(u/scale, 10)
	if frac := u % scale; frac != 0 && decimals > 0 {
		f := strconv.FormatInt(frac+scale, 10)[1:]
		for f[len(f)-1] == '0' {
			f = f[:len(f)-1]
		}
		s += "." + f
	}
	if neg {
		s = "-" + s
	}
	return s
}

// unitWord names the base unit: ugnot, or the token's symbol in base units.
func unitWord(a chain.AssetInfo) string {
	if !a.IsToken() {
		return "ugnot"
	}
	return a.Symbol + "-units"
}
