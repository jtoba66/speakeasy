package pool

import (
	"chain/runtime/unsafe"
	"strconv"

	"gno.land/r/nt/grc20reg/v0"
)

// The asset this realm holds: a GRC20 token from the registry. `speakeasy
// deploy -token KEY` installs this file in place of asset.gno (and sets
// AssetKey); the rest of the realm is the same as the GNOT version.
// Amounts are in the token's base unit.
//
// Deposits: the depositor approves this realm for the amount on the token
// realm (e.g. foo20.Approve), then calls Deposit/Transact in the same
// transaction; the realm pulls the tokens through the allowance. A script
// or realm may instead transfer the tokens to this realm first and then
// call; tokens above what the notes are owed count, as with GNOT.

// AssetKey is the token's grc20reg key ("<token realm path>.<slug>").
const AssetKey = "gno.land/r/demo/defi/foo20.FOO"

// Asset names what notes are worth: the token's registry key.
func Asset() string { return AssetKey }

// AssetSymbol is the unit shown to users.
func AssetSymbol() string { return grc20reg.MustGet(AssetKey).GetSymbol() }

// AssetDecimals is how many decimals the base unit has.
func AssetDecimals() int { return grc20reg.MustGet(AssetKey).GetDecimals() }

// self is the realm's own address, captured at initialization: a
// non-crossing call (like Held from another realm) cannot ask for it.
var self address

func init(cur realm) { self = cur.Address() }

// Held returns what the realm holds, in base units.
func Held() int64 {
	return grc20reg.MustGet(AssetKey).BalanceOf(self)
}

// receiveAsset takes amount for this call. A direct user call always pays
// through its allowance (so nobody can claim tokens that someone sent to
// the realm by mistake with a bare call); scripts and realms may have
// transferred the tokens first. Coins are refused outright: they would be
// stranded.
func receiveAsset(cur realm, owed, amount int64) {
	if len(unsafe.OriginSend()) > 0 {
		panic("this realm holds " + AssetKey + ", not coins: send no coins")
	}
	if amount == 0 {
		return
	}
	tok := grc20reg.MustGet(AssetKey)
	self := cur.Address()
	from := cur.Previous().Address()
	if !cur.Previous().IsUserCall() && tok.BalanceOf(self)-owed >= amount {
		return
	}
	if tok.Allowance(from, self) < amount {
		panic("approve " + string(self) + " to spend " + strconv.FormatInt(amount, 10) + " of " + AssetKey + " first")
	}
	if err := tok.RealmTeller(0, cur).TransferFrom(0, cur, from, self, amount); err != nil {
		panic(err.Error())
	}
}

// sendAsset pays amount (> 0) to to.
func sendAsset(cur realm, to address, amount int64) {
	if err := grc20reg.MustGet(AssetKey).RealmTeller(0, cur).Transfer(0, cur, to, amount); err != nil {
		panic(err.Error())
	}
}

// fmtAmount formats base units in the asset's unit, without trailing zeros.
func fmtAmount(u int64) string {
	return fmtUnits(u, AssetDecimals()) + " " + AssetSymbol()
}

func fmtUnits(u int64, decimals int) string {
	scale := int64(1)
	for i := 0; i < decimals; i++ {
		scale *= 10
	}
	s := strconv.FormatInt(u/scale, 10)
	if frac := u % scale; frac != 0 && decimals > 0 {
		f := strconv.FormatInt(frac+scale, 10)[1:]
		for f[len(f)-1] == '0' {
			f = f[:len(f)-1]
		}
		s += "." + f
	}
	return s
}
