// Package amm is a minimal constant-product market between GNOT and the
// foo20 demo token, for testing private swaps (realm/r/speakeasytest/swap).
// It is not meant for real funds: one pool, no LP shares, anyone may add
// liquidity and nobody can remove it.
package amm

import (
	"chain"
	"chain/banker"
	"chain/runtime/unsafe"
	"math/bits"
	"strconv"

	"gno.land/r/nt/grc20reg/v0"
)

// TokenKey is the token traded against GNOT.
const TokenKey = "gno.land/r/demo/defi/foo20.FOO"

// feeBps is the swap fee kept by the pool (30 = 0.3%).
const feeBps = 30

var (
	self                   address
	reserveGnot, reserveTk int64
)

func init(cur realm) { self = cur.Address() }

// Reserves returns the pool's GNOT (ugnot) and token reserves.
func Reserves() (int64, int64) { return reserveGnot, reserveTk }

// AddLiquidity adds the GNOT that arrived for this call (sent with it, or
// sent by a realm just before) and pulls tokenAmount through the caller's
// allowance.
func AddLiquidity(cur realm, tokenAmount int64) {
	_ = unsafe.OriginSend() // read, so a MsgCall may attach coins
	gin := newGnot()
	if gin <= 0 || tokenAmount <= 0 {
		panic("add both GNOT and tokens")
	}
	pull(cur, cur.Previous().Address(), tokenAmount)
	reserveGnot += gin
	reserveTk += tokenAmount
}

// Quote returns what amountIn buys: dir is "gnot>token" or "token>gnot".
func Quote(dir string, amountIn int64) int64 {
	switch dir {
	case "gnot>token":
		return out(amountIn, reserveGnot, reserveTk)
	case "token>gnot":
		return out(amountIn, reserveTk, reserveGnot)
	}
	panic("dir must be gnot>token or token>gnot")
}

// SwapGnotForToken swaps the GNOT that arrived for this call for at least
// minOut tokens, paid to to. Returns the tokens paid.
func SwapGnotForToken(cur realm, minOut int64, to address) int64 {
	_ = unsafe.OriginSend()
	in := newGnot()
	if in <= 0 {
		panic("send GNOT to swap")
	}
	o := out(in, reserveGnot, reserveTk)
	if o < minOut || o <= 0 {
		panic("slippage: would receive " + strconv.FormatInt(o, 10) + ", below " + strconv.FormatInt(minOut, 10))
	}
	reserveGnot += in
	reserveTk -= o
	if err := grc20reg.MustGet(TokenKey).RealmTeller(0, cur).Transfer(0, cur, to, o); err != nil {
		panic(err.Error())
	}
	return o
}

// SwapTokenForGnot pulls amountIn tokens through the caller's allowance
// and pays at least minOut ugnot to to. Returns the ugnot paid.
func SwapTokenForGnot(cur realm, amountIn, minOut int64, to address) int64 {
	_ = unsafe.OriginSend()
	if amountIn <= 0 {
		panic("amount must be positive")
	}
	o := out(amountIn, reserveTk, reserveGnot)
	if o < minOut || o <= 0 {
		panic("slippage: would receive " + strconv.FormatInt(o, 10) + ", below " + strconv.FormatInt(minOut, 10))
	}
	pull(cur, cur.Previous().Address(), amountIn)
	reserveTk += amountIn
	reserveGnot -= o
	banker.NewBanker(banker.BankerTypeRealmSend, cur).SendCoins(cur.Address(), to, chain.Coins{{"ugnot", o}})
	return o
}

// newGnot is the GNOT held above the reserve: what arrived for this call.
func newGnot() int64 {
	return banker.NewReadonlyBanker().GetCoin(self, "ugnot") - reserveGnot
}

func pull(cur realm, from address, amount int64) {
	if err := grc20reg.MustGet(TokenKey).RealmTeller(0, cur).TransferFrom(0, cur, from, cur.Address(), amount); err != nil {
		panic(err.Error())
	}
}

// out is the constant-product output for in, after the fee, computed in
// 128 bits so large reserves cannot overflow.
func out(in, rIn, rOut int64) int64 {
	// Bounds keep rIn*10000 + a below 2^64 (a test AMM: no larger pools).
	if in <= 0 || rIn <= 0 || rOut <= 0 || in > (1<<62)/10000 || rIn > (1<<62)/10000 {
		return 0
	}
	a := uint64(in) * (10000 - feeBps)
	hi, lo := bits.Mul64(a, uint64(rOut))
	den := uint64(rIn)*10000 + a
	if hi >= den {
		return 0
	}
	q, _ := bits.Div64(hi, lo, den)
	return int64(q)
}
