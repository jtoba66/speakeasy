package main

import (
	"fmt"
	"math/big"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/gnolang/gno/gnovm/pkg/gnolang"

	"github.com/speakeasy-gno/speakeasy/internal/adapter"
	"github.com/speakeasy-gno/speakeasy/internal/circuits"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// Private swaps are tested on the real vault, the generated FOO vault
// (speakeasytest/vaulttoken), the test AMM (speakeasytest/amm) and the adapter
// (speakeasytest/swap): realm/r/speakeasytest/swap's filetests.
const (
	swapPath    = "gno.land/r/speakeasytest/swap"
	ammSeedGnot = 10_000_000
	ammSeedTok  = 5_000_000
	swapIn      = 2_000_000 // ugnot withdrawn to the adapter
	swapFee     = 30_000    // relayer fee
	swapMinOut  = 800_000   // FOO base units re-shielded

	// The other direction: FOO from alice's FOO note to the adapter, the
	// GNOT output re-shielded in the GNOT vault.
	tokDeposit = 500_000
	tokIn      = 200_000
	tokFee     = 3_000
	tokMinOut  = 300_000 // ugnot re-shielded
)

// ammOut mirrors the AMM's constant-product output (0.3% fee).
func ammOut(in, rIn, rOut int64) int64 {
	a := new(big.Int).Mul(big.NewInt(in), big.NewInt(10000-30))
	num := new(big.Int).Mul(a, big.NewInt(rOut))
	den := new(big.Int).Add(new(big.Int).Mul(big.NewInt(rIn), big.NewInt(10000)), a)
	return new(big.Int).Div(num, den).Int64()
}

func txArgsFrom(pub zk.TransactPublic, proof []byte, ext shielded.ExtData, nonce []byte) shielded.TransactArgs {
	if nonce == nil {
		nonce = make([]byte, 32)
	}
	return shielded.TransactArgs{Proof: proof, Root: pub.Root, Nullifiers: pub.InNullifier, Outputs: pub.OutCommitment,
		ExtAmount: ext.ExtAmount, Fee: ext.Fee, Recipient: ext.Recipient, Relayer: ext.Relayer, Enc: ext.Enc,
		DepositNonce: nonce, DepositLabel: pub.DepositLabel, AssocRoot: pub.AssocRoot, Call: ext.Call}
}

func writeSwapVectors(keysDir, outDir string) error {
	tk, err := zk.Load(keysDir, zk.Transact)
	if err != nil {
		return err
	}
	ik, err := zk.Load(keysDir, zk.Insert)
	if err != nil {
		return err
	}
	adapterAddr := gnolang.DerivePkgCryptoAddr(swapPath).String()
	// Proofs are bound to the vault they are for.
	gnotV := gnolang.DerivePkgCryptoAddr("gno.land/r/speakeasy/vault").String()
	fooV := gnolang.DerivePkgCryptoAddr("gno.land/r/speakeasytest/vaulttoken").String()
	alice, _ := shielded.NewAccount()
	// Every note here is alice's; the proof encrypts each output to her.
	toAlice := [2]shielded.Address{alice.Address(), alice.Address()}
	f := func(e fr.Element) string { return bytesLit(b32(e)) }

	// 1. Alice deposits 5 GNOT into the GNOT vault (caller: the test realm).
	tree := merkle.New()
	nonce1 := make([]byte, 32)
	nonce1[31] = 7
	label := shielded.DepositLabel(gnolang.DerivePkgCryptoAddr("gno.land/r/test").String(), nonce1)
	a5, _ := shielded.NewNote(5_000_000, alice.PubKey(), label)
	az, _ := shielded.NewNote(0, alice.PubKey(), label)
	ext1 := shielded.ExtData{Vault: gnotV, ChainID: "dev", ExtAmount: 5_000_000}
	p1, prf1, err := zk.ProveTransact(tk, tree, nil, [circuits.Outs]shielded.Note{a5, az}, toAlice, ext1, zk.TransactOpts{DepositLabel: label})
	if err != nil {
		return err
	}
	ext1.Enc = p1.Enc
	_, r1, ip, err := zk.ProveInsert(ik, tree, []fr.Element{a5.Commitment(), az.Commitment()}, testCaller)
	if err != nil {
		return err
	}
	dep1 := txArgsFrom(p1, prf1, ext1, nonce1)

	// 2. The re-shield: a deposit of minOut FOO into the FOO vault, made by
	// the adapter (its label binds the adapter's address).
	nonce2 := make([]byte, 32)
	nonce2[31] = 9
	label2 := shielded.DepositLabel(adapterAddr, nonce2)
	fo, _ := shielded.NewNote(swapMinOut, alice.PubKey(), label2)
	fz, _ := shielded.NewNote(0, alice.PubKey(), label2)
	ext2 := shielded.ExtData{Vault: fooV, ChainID: "dev", ExtAmount: swapMinOut}
	p2, prf2, err := zk.ProveTransact(tk, merkle.New(), nil, [circuits.Outs]shielded.Note{fo, fz}, toAlice, ext2, zk.TransactOpts{DepositLabel: label2})
	if err != nil {
		return err
	}
	ext2.Enc = p2.Enc
	dep2 := txArgsFrom(p2, prf2, ext2, nonce2)

	// 3. Alice's withdrawal of 2 GNOT to the adapter, bound to the call.
	call, err := adapter.SwapCall(adapter.GnotToToken, swapMinOut, relayer, dep2)
	if err != nil {
		return err
	}
	change, _ := shielded.NewNote(5_000_000-swapIn-swapFee, alice.PubKey(), label)
	cz, _ := shielded.NewNote(0, alice.PubKey(), label)
	ext3 := shielded.ExtData{Vault: gnotV, ChainID: "dev", Recipient: adapterAddr, Relayer: relayer, ExtAmount: -swapIn, Fee: swapFee, Call: call}
	p3, prf3, err := zk.ProveTransact(tk, tree, []zk.Spend{{Note: a5, SK: alice.SK, Index: 0}}, [circuits.Outs]shielded.Note{change, cz}, toAlice, ext3, zk.TransactOpts{})
	if err != nil {
		return err
	}
	ext3.Enc = p3.Enc
	w := txArgsFrom(p3, prf3, ext3, nil)

	// 4. token>gnot: alice deposits 50 FOO into the FOO vault (caller: the
	// test realm), it is inserted, and she swaps 20 FOO for GNOT. The
	// re-shield is a GNOT deposit by the adapter into the GNOT vault,
	// proved against that vault's tree after setup.
	ftree := merkle.New()
	nonce3 := make([]byte, 32)
	nonce3[31] = 11
	label3 := shielded.DepositLabel(gnolang.DerivePkgCryptoAddr("gno.land/r/test").String(), nonce3)
	t50, _ := shielded.NewNote(tokDeposit, alice.PubKey(), label3)
	tz, _ := shielded.NewNote(0, alice.PubKey(), label3)
	ext4 := shielded.ExtData{Vault: fooV, ChainID: "dev", ExtAmount: tokDeposit}
	p4, prf4, err := zk.ProveTransact(tk, ftree, nil, [circuits.Outs]shielded.Note{t50, tz}, toAlice, ext4, zk.TransactOpts{DepositLabel: label3})
	if err != nil {
		return err
	}
	ext4.Enc = p4.Enc
	_, fr4, fip, err := zk.ProveInsert(ik, ftree, []fr.Element{t50.Commitment(), tz.Commitment()}, testCaller)
	if err != nil {
		return err
	}
	tdep := txArgsFrom(p4, prf4, ext4, nonce3)
	nonce5 := make([]byte, 32)
	nonce5[31] = 13
	label5 := shielded.DepositLabel(adapterAddr, nonce5)
	go5, _ := shielded.NewNote(tokMinOut, alice.PubKey(), label5)
	gz5, _ := shielded.NewNote(0, alice.PubKey(), label5)
	ext5 := shielded.ExtData{Vault: gnotV, ChainID: "dev", ExtAmount: tokMinOut}
	p5, prf5, err := zk.ProveTransact(tk, tree, nil, [circuits.Outs]shielded.Note{go5, gz5}, toAlice, ext5, zk.TransactOpts{DepositLabel: label5})
	if err != nil {
		return err
	}
	ext5.Enc = p5.Enc
	gdep := txArgsFrom(p5, prf5, ext5, nonce5)
	tcall, err := adapter.SwapCall(adapter.TokenToGnot, tokMinOut, relayer, gdep)
	if err != nil {
		return err
	}
	tch, _ := shielded.NewNote(tokDeposit-tokIn-tokFee, alice.PubKey(), label3)
	tcz, _ := shielded.NewNote(0, alice.PubKey(), label3)
	ext6 := shielded.ExtData{Vault: fooV, ChainID: "dev", Recipient: adapterAddr, Relayer: relayer, ExtAmount: -tokIn, Fee: tokFee, Call: tcall}
	p6, prf6, err := zk.ProveTransact(tk, ftree, []zk.Spend{{Note: t50, SK: alice.SK, Index: 0}}, [circuits.Outs]shielded.Note{tch, tcz}, toAlice, ext6, zk.TransactOpts{})
	if err != nil {
		return err
	}
	ext6.Enc = p6.Enc
	tw := txArgsFrom(p6, prf6, ext6, nil)
	tout := ammOut(tokIn, ammSeedTok, ammSeedGnot)

	out := ammOut(swapIn, ammSeedGnot, ammSeedTok)
	surplus := out - swapMinOut

	vaultArgs := func(a shielded.TransactArgs) string {
		return fmt.Sprintf("%s, %s, %s, %s, %s, %s, %s, %s, %d, %d, %q, %q, %s, %s",
			bytesLit(a.Proof), f(a.Root), f(a.AssocRoot), f(a.Nullifiers[0]), f(a.Nullifiers[1]), f(a.Outputs[0]), f(a.Outputs[1]),
			bytesLit(a.DepositNonce), a.ExtAmount, a.Fee, a.Recipient, a.Relayer, bytesLit(a.Enc[0]), bytesLit(a.Enc[1]))
	}
	swapLit := func(dir string, w, d shielded.TransactArgs, minOut int64, surplus string) string {
		return fmt.Sprintf("\tswap.Swap(cross(cur), %q,\n\t\t%s, %s, %s, %s, %s, %s, %s, %d, %d, %q, %s, %s,\n\t\t%s, %s, %s, %s, %s, %s, %s, %s, %s, %s,\n\t\t%d, %s)\n",
			dir,
			bytesLit(w.Proof), f(w.Root), f(w.AssocRoot), f(w.Nullifiers[0]), f(w.Nullifiers[1]), f(w.Outputs[0]), f(w.Outputs[1]), w.ExtAmount, w.Fee, w.Relayer, bytesLit(w.Enc[0]), bytesLit(w.Enc[1]),
			bytesLit(d.Proof), f(d.Root), f(d.AssocRoot), f(d.Nullifiers[0]), f(d.Nullifiers[1]), f(d.Outputs[0]), f(d.Outputs[1]), bytesLit(d.DepositNonce), bytesLit(d.Enc[0]), bytesLit(d.Enc[1]),
			minOut, surplus)
	}
	swapCallLit := func(minOut int64) string { return swapLit(adapter.GnotToToken, w, dep2, minOut, "relayer") }
	transactForLit := func(ext int64, call string) string {
		return fmt.Sprintf("\tvault.TransactFor(cross(cur), %s, %s, %s, %s, %s, %s, %s, make([]byte, 32), %d, %d, %q, %q, %s, %s, %s)\n",
			bytesLit(w.Proof), f(w.Root), f(w.AssocRoot), f(w.Nullifiers[0]), f(w.Nullifiers[1]), f(w.Outputs[0]), f(w.Outputs[1]), ext, w.Fee, w.Recipient, w.Relayer, bytesLit(w.Enc[0]), bytesLit(w.Enc[1]), call)
	}
	hdr := `// Code generated by ` + "`speakeasy testvectors`" + `. DO NOT EDIT.

// PKGPATH: gno.land/r/test
package test

import (
	"chain"
	"chain/banker"
	"testing"

	foo20 "gno.land/r/demo/defi/foo20"
	"gno.land/r/speakeasy/vault"
	foovault "gno.land/r/speakeasytest/vaulttoken"
	"gno.land/r/speakeasytest/amm"
	"gno.land/r/speakeasytest/swap"
)

var (
	relayer   = address("` + relayer + `")
	ammAddr   = chain.PackageAddress("gno.land/r/speakeasytest/amm")
	vaultAddr = chain.PackageAddress("gno.land/r/speakeasy/vault")
)

func gnot(a address) int64 { return banker.NewReadonlyBanker().GetCoin(a, "ugnot") }

// Used by some of the tests only.
var _, _ = foovault.Balance, swap.Address

// setup seeds the AMM and gives alice a 5 GNOT note in the GNOT vault.
func setup(cur realm) {
	foo20.Faucet(cross(cur))
	testing.IssueCoins(ammAddr, chain.Coins{{"ugnot", ` + fmt.Sprint(ammSeedGnot) + `}})
	foo20.Approve(cross(cur), ammAddr, ` + fmt.Sprint(ammSeedTok) + `)
	amm.AddLiquidity(cross(cur), ` + fmt.Sprint(ammSeedTok) + `)
	coins := chain.Coins{{"ugnot", 5000000}}
	testing.IssueCoins(vaultAddr, coins)
	testing.SetOriginSend(coins)
	vault.Transact(cross(cur), ` + vaultArgs(dep1) + `)
	testing.SetOriginSend(chain.Coins{})
	vault.Insert(cross(cur), ` + bytesLit(b32(r1)) + `, ` + bytesLit(ip) + `)
}
`
	files := map[string]string{
		// 2 GNOT from alice's note to the adapter, swapped for FOO, of
		// which 0.8 is re-shielded for her and the surplus tips the relayer.
		"z1_swap_flow_filetest.gno": hdr + "\nfunc main(cur realm) {\n\tsetup(cur)\n" + swapCallLit(swapMinOut) +
			"\tg, t := amm.Reserves()\n" +
			"\tprintln(\"gnot vault held:\", vault.Balance(), \"foo vault held:\", foovault.Balance(), \"foo vault outputs:\", foovault.OutputCount())\n" +
			"\tprintln(\"relayer gnot:\", gnot(relayer), \"relayer foo:\", foo20.BalanceOf(relayer), \"amm:\", g, t)\n" +
			"\tprintln(\"adapter keeps:\", gnot(chain.PackageAddress(\"" + swapPath + "\")), foo20.BalanceOf(chain.PackageAddress(\"" + swapPath + "\")))\n}\n\n" +
			fmt.Sprintf("// Output:\n// gnot vault held: %d foo vault held: %d foo vault outputs: 2\n// relayer gnot: %d relayer foo: %d amm: %d %d\n// adapter keeps: 0 0\n",
				5_000_000-swapIn-swapFee, swapMinOut, swapFee, surplus, ammSeedGnot+swapIn, ammSeedTok-out),
		// A relayer that lowers the minimum (to pocket more surplus) breaks
		// the call hash the proof committed to.
		"z2_swap_tampered_min_filetest.gno": hdr + "\nfunc main(cur realm) {\n\tsetup(cur)\n" + swapCallLit(swapMinOut-100_000) + "}\n\n// Error:\n// invalid transact proof\n",
		// Nobody but the adapter can collect a withdrawal addressed to it.
		"z3_swap_not_adapter_filetest.gno": hdr + "\nfunc main(cur realm) {\n\tsetup(cur)\n" + transactForLit(w.ExtAmount, bytesLit(call)) +
			"}\n\n// Error:\n// only the adapter named as recipient may collect this withdrawal\n",
		// The FOO -> GNOT direction: 20 FOO from alice's FOO note, swapped
		// for GNOT, of which 0.3 is re-shielded in the GNOT vault.
		"z4_swap_token_to_gnot_filetest.gno": hdr + "\nfunc main(cur realm) {\n\tsetup(cur)\n" +
			fmt.Sprintf("\tfoo20.Approve(cross(cur), chain.PackageAddress(\"gno.land/r/speakeasytest/vaulttoken\"), %d)\n", tokDeposit) +
			"\tfoovault.Transact(cross(cur), " + vaultArgs(tdep) + ")\n" +
			"\tfoovault.Insert(cross(cur), " + bytesLit(b32(fr4)) + ", " + bytesLit(fip) + ")\n" +
			"\tg0 := gnot(relayer)\n" +
			swapLit(adapter.TokenToGnot, tw, gdep, tokMinOut, "relayer") +
			"\tg, t := amm.Reserves()\n" +
			"\tprintln(\"gnot vault held:\", vault.Balance(), \"foo vault held:\", foovault.Balance(), \"gnot vault outputs:\", vault.OutputCount())\n" +
			"\tprintln(\"relayer gnot tip:\", gnot(relayer)-g0, \"relayer foo:\", foo20.BalanceOf(relayer), \"amm:\", g, t)\n" +
			"\tprintln(\"adapter keeps:\", gnot(chain.PackageAddress(\"" + swapPath + "\")), foo20.BalanceOf(chain.PackageAddress(\"" + swapPath + "\")))\n}\n\n" +
			fmt.Sprintf("// Output:\n// gnot vault held: %d foo vault held: %d gnot vault outputs: 4\n// relayer gnot tip: %d relayer foo: %d amm: %d %d\n// adapter keeps: 0 0\n",
				5_000_000+tokMinOut, tokDeposit-tokIn-tokFee, tout-tokMinOut, tokFee, ammSeedGnot-tout, ammSeedTok+tokIn),
		// Redirecting the surplus breaks the proof like lowering the minimum.
		"z5_swap_tampered_surplus_filetest.gno": hdr + "\nfunc main(cur realm) {\n\tsetup(cur)\n" +
			swapLit(adapter.GnotToToken, w, dep2, swapMinOut, "address(\"g1jg8mtutu9khhfwc4nxmuhcpftf0pajdhfvsqf5\")") + "}\n\n// Error:\n// invalid transact proof\n",
		// TransactFor only takes withdrawals with call data.
		"z6_transactfor_no_call_filetest.gno": hdr + "\nfunc main(cur realm) {\n\tsetup(cur)\n" + transactForLit(w.ExtAmount, "nil") +
			"}\n\n// Error:\n// TransactFor needs call data\n",
		"z7_transactfor_not_withdrawal_filetest.gno": hdr + "\nfunc main(cur realm) {\n\tsetup(cur)\n" + transactForLit(0, bytesLit(call)) +
			"}\n\n// Error:\n// TransactFor is for withdrawals to an adapter\n",
	}
	return writeFiles(outDir, files)
}
