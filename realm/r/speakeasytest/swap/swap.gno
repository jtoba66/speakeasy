// Package swap is a private-swap adapter: it lets a shielded owner swap
// between the GNOT vault and the FOO token vault on a public AMM without
// revealing which notes paid. In one transaction it
//
//  1. collects the owner's withdrawal from one vault (vault.TransactFor:
//     only this adapter can collect it, and the owner's proof commits to
//     the call data below),
//  2. swaps it on the AMM with a minimum output,
//  3. deposits exactly that minimum into the other vault as a new note for
//     the owner (a deposit proof the owner made in advance, bound in the
//     call data), and
//  4. pays any surplus above the minimum to surplusTo (the relayer, as a
//     tip, unless the owner chose another address).
//
// If any step fails the whole transaction reverts. The adapter keeps
// nothing. The swap itself (amounts, direction) is public, like any AMM
// trade; which shielded owner made it is not. See
// docs/private-apps.md. Production adapters would be generated
// per (vault, app) pair; this one wires the test vaults to the test AMM.
package swap

import (
	"chain"
	"chain/banker"
	"chain/runtime/unsafe"
	"encoding/binary"

	"gno.land/r/nt/grc20reg/v0"
	"gno.land/r/speakeasy/vault"
	foovault "gno.land/r/speakeasytest/vaulttoken"
	"gno.land/r/speakeasytest/amm"
)

// Version tags the call data format (mirrored in internal/adapter).
const Version = "speakeasy-swap-v1"

var (
	self      address
	ammAddr   = chain.PackageAddress("gno.land/r/speakeasytest/amm")
	gnotVault = chain.PackageAddress("gno.land/r/speakeasy/vault")
	tokVault  = chain.PackageAddress("gno.land/r/speakeasytest/vaulttoken")
)

func init(cur realm) { self = cur.Address() }

// Address is where swap withdrawals are paid (the recipient owners name).
func Address() string { return string(self) }

// swapCall is the call data the owner's withdrawal proof commits to: the
// direction, the minimum output, where surplus goes and the whole deposit
// that re-shields the output. Field sizes are fixed except the strings,
// which end in a zero byte.
func swapCall(dir string, minOut int64, surplusTo string, dProof, dRoot, dAssoc, dN0, dN1, dO0, dO1, dNonce, dEnc0, dEnc1 []byte) []byte {
	var b []byte
	b = append(b, Version...)
	b = append(b, 0)
	b = append(b, dir...)
	b = append(b, 0)
	b = binary.BigEndian.AppendUint64(b, uint64(minOut))
	b = append(b, surplusTo...)
	b = append(b, 0)
	for _, f := range [][]byte{dProof, dRoot, dAssoc, dN0, dN1, dO0, dO1, dNonce, dEnc0, dEnc1} {
		b = append(b, f...)
	}
	return b
}

// Swap runs a private swap; dir is "gnot>token" or "token>gnot". The w*
// arguments are the owner's withdrawal (recipient: this adapter), the d*
// arguments the deposit of minOut into the other vault.
func Swap(cur realm, dir string,
	wProof, wRoot, wAssoc, wN0, wN1, wO0, wO1 []byte, wExt, wFee int64, wRelayer string, wEnc0, wEnc1 []byte,
	dProof, dRoot, dAssoc, dN0, dN1, dO0, dO1, dNonce, dEnc0, dEnc1 []byte,
	minOut int64, surplusTo address) {
	if minOut <= 0 {
		panic("minOut must be positive")
	}
	if !surplusTo.IsValid() {
		panic("invalid surplus address")
	}
	// Coins sent along would be stranded here (balances are measured
	// after they arrive).
	if len(unsafe.OriginSend()) > 0 {
		panic("send no coins with a swap")
	}
	call := swapCall(dir, minOut, string(surplusTo), dProof, dRoot, dAssoc, dN0, dN1, dO0, dO1, dNonce, dEnc0, dEnc1)
	zero := make([]byte, 32)
	tok := grc20reg.MustGet(amm.TokenKey)
	b := banker.NewBanker(banker.BankerTypeRealmSend, cur)
	switch dir {
	case "gnot>token":
		g0 := gnot()
		vault.TransactFor(cross(cur), wProof, wRoot, wAssoc, wN0, wN1, wO0, wO1, zero, wExt, wFee, string(self), wRelayer, wEnc0, wEnc1, call)
		got := gnot() - g0
		b.SendCoins(self, ammAddr, chain.Coins{{"ugnot", got}})
		t0 := tok.BalanceOf(self)
		amm.SwapGnotForToken(cross(cur), minOut, self)
		check(tok.RealmTeller(0, cur).Approve(0, cur, tokVault, minOut))
		foovault.Transact(cross(cur), dProof, dRoot, dAssoc, dN0, dN1, dO0, dO1, dNonce, minOut, 0, "", "", dEnc0, dEnc1)
		// The vault may have used unclaimed tokens it already held instead
		// of pulling: leave no allowance behind.
		check(tok.RealmTeller(0, cur).Approve(0, cur, tokVault, 0))
		if surplus := tok.BalanceOf(self) - t0; surplus > 0 {
			check(tok.RealmTeller(0, cur).Transfer(0, cur, surplusTo, surplus))
		}
	case "token>gnot":
		t0 := tok.BalanceOf(self)
		foovault.TransactFor(cross(cur), wProof, wRoot, wAssoc, wN0, wN1, wO0, wO1, zero, wExt, wFee, string(self), wRelayer, wEnc0, wEnc1, call)
		got := tok.BalanceOf(self) - t0
		check(tok.RealmTeller(0, cur).Approve(0, cur, ammAddr, got))
		g0 := gnot()
		amm.SwapTokenForGnot(cross(cur), got, minOut, self)
		b.SendCoins(self, gnotVault, chain.Coins{{"ugnot", minOut}})
		vault.Transact(cross(cur), dProof, dRoot, dAssoc, dN0, dN1, dO0, dO1, dNonce, minOut, 0, "", "", dEnc0, dEnc1)
		if surplus := gnot() - g0; surplus > 0 {
			b.SendCoins(self, surplusTo, chain.Coins{{"ugnot", surplus}})
		}
	default:
		panic("dir must be gnot>token or token>gnot")
	}
}

func gnot() int64 { return banker.NewReadonlyBanker().GetCoin(self, "ugnot") }

func check(err error) {
	if err != nil {
		panic(err.Error())
	}
}
