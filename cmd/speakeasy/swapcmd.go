package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/gnolang/gno/gnovm/pkg/gnolang"

	"github.com/speakeasy-gno/speakeasy/internal/adapter"
	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/relay"
	"github.com/speakeasy-gno/speakeasy/internal/vault"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// maxSwapGas caps a relayer's gas fee for a private swap from the GNOT
// vault, as the web app does.
const maxSwapGas = 500_000

// vaultSwap swaps privately between two vaults through an adapter realm:
// the shielded balance in -pool pays, the output lands as a new note in
// -to-vault, and the AMM trade in between is public but not linked to you.
func vaultSwap(rest []string) error {
	var toVault, amount, relayURL, adapterPath, ammPath, surplusTo *string
	var slippage *float64
	var minOutFlag *int64
	e, err := openVault(rest, func(fs *flagSetT) {
		toVault = fs.String("to-vault", "", "vault that receives the output (e.g. the FOO vault)")
		amount = fs.String("amount", "", "amount to swap, in the source vault's unit")
		relayURL = fs.String("relayer", "", "relayer URL(s), comma-separated; they must submit to -adapter")
		adapterPath = fs.String("adapter", "gno.land/r/speakeasytest/swap", "adapter realm")
		ammPath = fs.String("amm", "gno.land/r/speakeasytest/amm", "AMM realm to quote from")
		slippage = fs.Float64("slippage", 0.5, "accept up to this many percent less than the quote")
		minOutFlag = fs.Int64("min-out", 0, "minimum output in base units (default: quote minus -slippage)")
		surplusTo = fs.String("surplus-to", "", "address for output above the minimum (default: the relayer, as a tip)")
	})
	if err != nil {
		return err
	}
	defer e.close()
	if err := e.needAccount(); err != nil {
		return err
	}
	if *toVault == "" || *relayURL == "" {
		return errors.New("-to-vault and -relayer are required")
	}
	if err := e.cf.network(true, *relayURL); err != nil {
		return err
	}
	if err := e.dial(false); err != nil {
		return err
	}
	src, err := assetOf(e.c)
	if err != nil {
		return err
	}
	dc := e.cf
	dc.pool = *toVault
	dcl, err := dc.dial(false)
	if err != nil {
		return err
	}
	dst, err := assetOf(dcl)
	if err != nil {
		return err
	}
	dir := adapter.GnotToToken
	if src.IsToken() {
		dir = adapter.TokenToGnot
	}
	if src.IsToken() == dst.IsToken() {
		return errors.New("this adapter swaps between the GNOT vault and a token vault")
	}
	u, err := parseAmt(src, *amount)
	if err != nil || u <= 0 {
		return fmt.Errorf("-amount must be a positive %s amount", src.Symbol)
	}
	adapterAddr := gnolang.DerivePkgCryptoAddr(*adapterPath).String()
	// The vault's protocol fee: on the amount, and on the relayer's fee
	// (which the relayer grosses up to keep its share).
	pbps, _, err := e.c.ProtocolFee()
	if err != nil {
		return err
	}

	// Relayers that submit to this adapter, cheapest first, within the same
	// caps as the web app: a share of at most 1%, and gas of at most 0.5
	// GNOT (a token has no GNOT price: at most 2% of the amount in all).
	info := func(url string) (relay.Info, error) {
		return (&relay.VaultHTTPClient{HTTPClient: relay.HTTPClient{URL: url}}).Info()
	}
	ok := func(in relay.Info) error {
		if in.Pool != e.cf.pool || in.ChainID != e.cf.chainID {
			return fmt.Errorf("serves %s on %s", in.Pool, in.ChainID)
		}
		if in.FeeBps > 100 {
			return fmt.Errorf("asks a %d.%02d%% share, above 1%%", in.FeeBps/100, in.FeeBps%100)
		}
		if !src.IsToken() && in.SwapFee > maxSwapGas {
			return fmt.Errorf("asks %s for gas, above %s", amt(src, in.SwapFee), amt(src, maxSwapGas))
		}
		for _, a := range in.Adapters {
			if a == *adapterPath {
				return nil
			}
		}
		return fmt.Errorf("does not submit to %s", *adapterPath)
	}
	feeOf := func(in relay.Info) int64 { return in.SwapFee + relay.GrossUp(relay.PctOf(u, in.FeeBps), pbps) }
	limit := relay.PctOf(u, 200)
	if !src.IsToken() {
		limit = maxSwapGas + relay.GrossUp(relay.PctOf(u, 100), pbps)
	}
	cands, bad := relay.Choose(relay.SplitURLs(*relayURL), info, feeOf, ok, limit)
	for _, b := range bad {
		fmt.Fprintln(os.Stderr, "skipping relayer", b)
	}
	if len(cands) == 0 {
		return errors.New("no relayer submits private swaps to this adapter (see above)")
	}

	// Quote: what the adapter receives (after the vault's protocol fee),
	// then the AMM's output for it.
	in := u - relay.ProtocolFee(u, pbps)
	quote, err := e.c.QEvalInt(*ammPath, fmt.Sprintf("Quote(%q, %d)", dir, in))
	if err != nil {
		return fmt.Errorf("quote: %w", err)
	}
	minOut := *minOutFlag
	if minOut == 0 {
		minOut = quote - int64(float64(quote)**slippage/100)
	}
	if minOut <= 0 || minOut > quote {
		return fmt.Errorf("minimum output %d is not below the quote %d", minOut, quote)
	}
	// The re-shielded note is exactly minOut; whatever the trade yields
	// above it goes to the surplus address.
	tipTo := "the relayer as a tip"
	if *surplusTo != "" {
		tipTo = *surplusTo
	}
	fmt.Printf("quote: %s for %s (protocol fee %s); you receive exactly the minimum, up to %s above it goes to %s if the price holds; minimum %s\n",
		amt(dst, quote), amt(src, u), amt(src, u-in), amt(dst, quote-minOut), tipTo, amt(dst, minOut))

	tk, err := e.cf.loadKeys(e.c, zk.Transact)
	if err != nil {
		return err
	}
	st, err := e.scan()
	if err != nil {
		return err
	}
	if err := vaultRules(e, st, true, ""); err != nil {
		return err
	}
	dstState, err := vault.Scan(dcl, e.acct)
	if err != nil {
		return err
	}
	dstState.Bind(chain.RealmAddress(*toVault), dc.chainID)
	if dstState.LabelMode, err = dcl.LabelMode(); err != nil {
		return err
	}
	// The re-shield: minOut into the other vault, deposited by the adapter.
	dep, err := vault.Deposit(tk, dstState, e.acct, uint64(minOut), adapterAddr)
	if err != nil {
		return err
	}
	for i, cd := range cands {
		if i > 0 && !relay.WithinFailover(cands[0].Fee, cd.Fee) {
			return fmt.Errorf("relayers failed and the next (%s) asks more than 10%% above the agreed fee", cd.URL)
		}
		sur := *surplusTo
		if sur == "" {
			sur = cd.Info.Address
		}
		call, err := adapter.SwapCall(dir, minOut, sur, dep.Args)
		if err != nil {
			return err
		}
		w, err := vault.WithdrawCall(tk, st, e.acct, adapterAddr, uint64(u), cd.Info.Address, cd.Fee, call)
		if err != nil {
			return err
		}
		req := relay.SwapRequest{Adapter: *adapterPath, Dir: dir, MinOut: minOut, SurplusTo: sur,
			Withdraw: relay.VaultRequestOf(w.Args), Deposit: relay.SwapDepositOf(dep.Args)}
		res, err := (&relay.VaultHTTPClient{HTTPClient: relay.HTTPClient{URL: cd.URL}}).Swap(req)
		if err == nil {
			fmt.Printf("swapped %s privately: you receive exactly %s in %s; up to %s above that goes to %s if the price held (relayer fee %s, tx %s, gas %d)\n",
				amt(src, u), amt(dst, minOut), *toVault, amt(dst, quote-minOut), tipTo, amt(src, cd.Fee), res.TxHash, res.GasUsed)
			return nil
		}
		if !relay.Retryable(err) || i == len(cands)-1 {
			return err
		}
		fmt.Fprintf(os.Stderr, "relayer %s failed (%v); trying %s\n", cd.URL, err, cands[i+1].URL)
	}
	return errors.New("swap not submitted")
}
