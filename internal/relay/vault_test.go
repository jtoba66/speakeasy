package relay

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/gnolang/gno/tm2/pkg/crypto"

	"github.com/speakeasy-gno/speakeasy/internal/adapter"
	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
	"github.com/speakeasy-gno/speakeasy/internal/vault"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

type fakeVault struct {
	knownRoot, spent, labelMode bool
	spentLog                    bool // what the local nullifier log says (IsSpent)
	pbps                        int64
	gasFee                      int64
	got                         *chain.TransactArgs
	swapW, swapD                *chain.TransactArgs
	swapMin                     int64
}

func (f *fakeVault) Swap(_, _ string, w, d chain.TransactArgs, minOut int64, _ string, guard chain.Guard) (*chain.TxResult, error) {
	if err := guard(40_000_000, f.gasFee); err != nil {
		return nil, chain.ErrNotBroadcast{Err: err}
	}
	f.swapW, f.swapD, f.swapMin = &w, &d, minOut
	return &chain.TxResult{Hash: "swap"}, nil
}

func (f *fakeVault) IsKnownRoot(fr.Element) (bool, error)   { return f.knownRoot, nil }
func (f *fakeVault) IsSpentDirect(fr.Element) (bool, error) { return f.spent, nil }
func (f *fakeVault) IsSpent(fr.Element) (bool, error)       { return f.spentLog, nil }
func (f *fakeVault) ProtocolFee() (int64, string, error)    { return f.pbps, "", nil }
func (f *fakeVault) FeeEstimate(gas int64) (int64, error)   { return gas / 1000, nil }
func (f *fakeVault) LabelMode() (bool, error)               { return f.labelMode, nil }
func (f *fakeVault) Transact(a chain.TransactArgs, guard chain.Guard) (*chain.TxResult, error) {
	if err := guard(18_000_000, f.gasFee); err != nil {
		return nil, chain.ErrNotBroadcast{Err: err}
	}
	f.got = &a
	return &chain.TxResult{Hash: "beef", Height: 3, GasUsed: 5}, nil
}

type vaultEnvT struct {
	vk    groth16.VerifyingKey
	send  VaultRequest // private transfer, relayed with fee
	wd    VaultRequest // withdrawal to recipient
	quote int64
}

var vaultFixture *vaultEnvT

// vaultEnv proves a private transfer and a withdrawal, both relayed by
// relayerAddr at the quoted fee.
func vaultEnv(t *testing.T) *vaultEnvT {
	t.Helper()
	if vaultFixture != nil {
		return vaultFixture
	}
	k, err := zk.Setup(zk.Transact)
	if err != nil {
		t.Fatal(err)
	}
	alice, _ := shielded.NewAccount()
	bob, _ := shielded.NewAccount()
	label, _ := shielded.NewLabel()
	n, _ := shielded.NewNote(5_000_000, alice.PubKey(), label)
	ct, _ := shielded.Encrypt(n, alice.Address())
	tree := merkle.New()
	tree.Insert(n.Commitment())
	st, err := vault.Scan(memChain{tree, []shielded.Output{{Commitment: n.Commitment(), Cipher: ct}}}, alice)
	if err != nil {
		t.Fatal(err)
	}
	st.Bind(chain.RealmAddress("gno.land/r/speakeasy/vault"), "dev")
	srv := &VaultServer{Client: &fakeVault{}}
	quote, _ := srv.fee()
	req := func(tx *vault.Tx) VaultRequest {
		a := tx.Args
		return VaultRequest{
			Proof: base64.StdEncoding.EncodeToString(a.Proof), Root: chain.ElemHex(a.Root),
			Nullifiers: [2]string{chain.ElemHex(a.Nullifiers[0]), chain.ElemHex(a.Nullifiers[1])},
			Outputs:    [2]string{chain.ElemHex(a.Outputs[0]), chain.ElemHex(a.Outputs[1])},
			ExtAmount:  a.ExtAmount, Fee: a.Fee, Recipient: a.Recipient,
			Enc: [2]string{base64.StdEncoding.EncodeToString(a.Enc[0]), base64.StdEncoding.EncodeToString(a.Enc[1])},
		}
	}
	send, err := vault.Send(k, st, alice, bob.Address(), 1_000_000, relayerAddr, quote)
	if err != nil {
		t.Fatal(err)
	}
	wd, err := vault.Withdraw(k, st, alice, recipient, 2_000_000, relayerAddr, quote)
	if err != nil {
		t.Fatal(err)
	}
	vaultFixture = &vaultEnvT{vk: k.VK, send: req(send), wd: req(wd), quote: quote}
	return vaultFixture
}

type memChain struct {
	t    *merkle.Tree
	outs []shielded.Output
}

func (m memChain) SyncTree() (*merkle.Tree, error)        { return m.t, nil }
func (m memChain) Outputs(int) ([]shielded.Output, error) { return m.outs, nil }
func (m memChain) Nullifiers(int) ([]fr.Element, error)   { return nil, nil }

func postVault(t *testing.T, srv *VaultServer, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	srv.Register(mux)
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/vault/transact", bytes.NewReader(b)))
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func newVaultServer(e *vaultEnvT, f *fakeVault) *VaultServer {
	return &VaultServer{Client: f, VK: e.vk, Info: Info{Address: relayerAddr, Pool: "gno.land/r/speakeasy/vault", ChainID: "dev"}}
}

func TestVaultRelaySubmitsValid(t *testing.T) {
	e := vaultEnv(t)
	for name, req := range map[string]VaultRequest{"transfer": e.send, "withdrawal": e.wd} {
		f := &fakeVault{knownRoot: true, gasFee: 1000}
		rec, out := postVault(t, newVaultServer(e, f), req)
		if rec.Code != http.StatusOK || f.got == nil || out["tx_hash"] != "beef" {
			t.Fatalf("%s: %d %v", name, rec.Code, out)
		}
		if f.got.Relayer != relayerAddr || f.got.Fee != e.quote {
			t.Fatalf("%s: submitted %+v", name, f.got)
		}
	}
}

func TestVaultRelayRejects(t *testing.T) {
	e := vaultEnv(t)
	cases := map[string]struct {
		req  func() VaultRequest
		pool fakeVault
		want string
	}{
		"deposit":               {func() VaultRequest { r := e.wd; r.ExtAmount = 5; r.Recipient = ""; return r }, fakeVault{knownRoot: true}, "not relayed"},
		"recipient on transfer": {func() VaultRequest { r := e.send; r.Recipient = recipient; return r }, fakeVault{knownRoot: true}, "no recipient"},
		"redirected withdrawal": {func() VaultRequest { r := e.wd; r.Recipient = relayerAddr; return r }, fakeVault{knownRoot: true}, "invalid proof"},
		"raised fee":            {func() VaultRequest { r := e.wd; r.Fee = e.quote * 2; return r }, fakeVault{knownRoot: true}, "invalid proof"},
		"fee below quote":       {func() VaultRequest { r := e.wd; r.Fee = 1; return r }, fakeVault{knownRoot: true}, "fee must be at least"},
		"swapped ciphertext":    {func() VaultRequest { r := e.send; r.Enc[0], r.Enc[1] = r.Enc[1], r.Enc[0]; return r }, fakeVault{knownRoot: true}, "invalid proof"},
		"label mode mismatch":   {func() VaultRequest { return e.send }, fakeVault{knownRoot: true, labelMode: true}, "invalid proof"},
		"unknown root":          {func() VaultRequest { return e.send }, fakeVault{}, "root unknown"},
		"spent note":            {func() VaultRequest { return e.send }, fakeVault{knownRoot: true, spent: true}, "already spent"},
		"duplicate nullifier":   {func() VaultRequest { r := e.send; r.Nullifiers[1] = r.Nullifiers[0]; return r }, fakeVault{knownRoot: true}, "duplicate"},
		"gas above fee":         {func() VaultRequest { return e.send }, fakeVault{knownRoot: true, gasFee: 10_000_000}, "no longer covers gas"},
	}
	for name, c := range cases {
		f := c.pool
		rec, out := postVault(t, newVaultServer(e, &f), c.req())
		msg, _ := out["error"].(string)
		if rec.Code == http.StatusOK || !strings.Contains(msg, c.want) {
			t.Errorf("%s: got %d %q, want error containing %q", name, rec.Code, msg, c.want)
		}
		if f.got != nil && name != "gas above fee" {
			t.Errorf("%s: submitted anyway", name)
		}
	}
}

// A relayer with a percentage share charges it on withdrawals (their amount
// is public) but not on private transfers (hidden amount). The gas part of
// a fee may lag the current price by up to 1/6 (quotes drift); the share is
// required on top, so a fee missing a share larger than that slack is
// refused. Here: 1% of 2 GNOT (20000) against ~15000 of slack.
func TestVaultRelayShare(t *testing.T) {
	e := vaultEnv(t)
	f := &fakeVault{knownRoot: true, gasFee: 1000}
	srv := newVaultServer(e, f)
	srv.FeeBps = 100
	if rec, out := postVault(t, srv, e.send); rec.Code != http.StatusOK {
		t.Fatalf("transfer refused: %v", out)
	}
	f2 := &fakeVault{knownRoot: true, gasFee: 1000}
	srv2 := newVaultServer(e, f2)
	srv2.FeeBps = 100
	rec, out := postVault(t, srv2, e.wd) // 2 GNOT withdrawal proved at the bare quote
	if msg, _ := out["error"].(string); rec.Code == http.StatusOK || !strings.Contains(msg, "of the withdrawal") || f2.got != nil {
		t.Fatalf("withdrawal without the 1%% share accepted: %d %v", rec.Code, out)
	}
}

// A private swap: the relayer checks the adapter, the fee and the
// withdrawal proof, which commits to the call data (min out, surplus
// address, the re-shield deposit). Changing any of it breaks the proof.
func TestVaultRelaySwap(t *testing.T) {
	e := vaultEnv(t)
	k, err := zk.Setup(zk.Transact)
	if err != nil {
		t.Fatal(err)
	}
	const adapterPath = "gno.land/r/x/swap"
	adapterAddr := crypto.AddressFromPreimage([]byte("pkgPath:" + adapterPath)).String()
	alice, _ := shielded.NewAccount()
	label, _ := shielded.NewLabel()
	n, _ := shielded.NewNote(5_000_000, alice.PubKey(), label)
	ct, _ := shielded.Encrypt(n, alice.Address())
	tree := merkle.New()
	tree.Insert(n.Commitment())
	st, _ := vault.Scan(memChain{tree, []shielded.Output{{Commitment: n.Commitment(), Cipher: ct}}}, alice)
	st.Bind(chain.RealmAddress("gno.land/r/speakeasy/vault"), "dev")
	other := (&vault.State{Tree: merkle.New()}).Bind(chain.RealmAddress("gno.land/r/speakeasytest/vaulttoken"), "dev")
	dep, err := vault.Deposit(k, other, alice, 800_000, adapterAddr)
	if err != nil {
		t.Fatal(err)
	}
	call, err := adapter.SwapCall(adapter.GnotToToken, 800_000, relayerAddr, dep.Args)
	if err != nil {
		t.Fatal(err)
	}
	f0 := &fakeVault{knownRoot: true, gasFee: 1000}
	srv := newVaultServer(e, f0)
	srv.VK = k.VK
	srv.Adapters = map[string]string{adapterPath: adapterAddr}
	quote, _ := srv.swapFee()
	wd, err := vault.WithdrawCall(k, st, alice, adapterAddr, 2_000_000, relayerAddr, quote, call)
	if err != nil {
		t.Fatal(err)
	}
	a := wd.Args
	d := dep.Args
	req := SwapRequest{Adapter: adapterPath, Dir: adapter.GnotToToken, MinOut: 800_000, SurplusTo: relayerAddr,
		Withdraw: VaultRequest{
			Proof: base64.StdEncoding.EncodeToString(a.Proof), Root: chain.ElemHex(a.Root),
			Nullifiers: [2]string{chain.ElemHex(a.Nullifiers[0]), chain.ElemHex(a.Nullifiers[1])},
			Outputs:    [2]string{chain.ElemHex(a.Outputs[0]), chain.ElemHex(a.Outputs[1])},
			ExtAmount:  a.ExtAmount, Fee: a.Fee, Recipient: a.Recipient,
			Enc: [2]string{base64.StdEncoding.EncodeToString(a.Enc[0]), base64.StdEncoding.EncodeToString(a.Enc[1])},
		},
		Deposit: SwapDepositIn{
			Proof: base64.StdEncoding.EncodeToString(d.Proof), Root: chain.ElemHex(d.Root),
			Nullifiers: [2]string{chain.ElemHex(d.Nullifiers[0]), chain.ElemHex(d.Nullifiers[1])},
			Outputs:    [2]string{chain.ElemHex(d.Outputs[0]), chain.ElemHex(d.Outputs[1])},
			Nonce:      hex.EncodeToString(d.DepositNonce),
			Enc:        [2]string{base64.StdEncoding.EncodeToString(d.Enc[0]), base64.StdEncoding.EncodeToString(d.Enc[1])},
		},
	}
	post := func(srv *VaultServer, body SwapRequest) (int, string) {
		mux := http.NewServeMux()
		srv.Register(mux)
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/vault/swap", bytes.NewReader(b)))
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		msg, _ := out["error"].(string)
		return rec.Code, msg
	}
	if code, msg := post(srv, req); code != http.StatusOK || f0.swapW == nil || f0.swapMin != 800_000 || string(f0.swapW.Call) != string(call) {
		t.Fatalf("valid swap: %d %q", code, msg)
	}
	cases := map[string]struct {
		mod  func(r *SwapRequest)
		want string
	}{
		"lower min out":   {func(r *SwapRequest) { r.MinOut = 700_000 }, "invalid proof"},
		"surplus to self": {func(r *SwapRequest) { r.SurplusTo = crypto.AddressFromPreimage([]byte("thief")).String() }, "invalid proof"},
		"other adapter":   {func(r *SwapRequest) { r.Adapter = "gno.land/r/x/evil" }, "does not submit"},
		"fee too low":     {func(r *SwapRequest) { r.Withdraw.Fee = 1 }, "at least"},
		"wrong direction": {func(r *SwapRequest) { r.Dir = adapter.TokenToGnot }, "direction"},
		"swapped deposit": {func(r *SwapRequest) {
			r.Deposit.Outputs[0], r.Deposit.Outputs[1] = r.Deposit.Outputs[1], r.Deposit.Outputs[0]
		}, "invalid proof"},
	}
	for name, c := range cases {
		f := &fakeVault{knownRoot: true, gasFee: 1000}
		s2 := newVaultServer(e, f)
		s2.VK = k.VK
		s2.Adapters = srv.Adapters
		r := req
		c.mod(&r)
		if code, msg := post(s2, r); code == http.StatusOK || !strings.Contains(msg, c.want) || f.swapW != nil {
			t.Errorf("%s: got %d %q, want refusal containing %q", name, code, msg, c.want)
		}
	}
}

// The vault takes its protocol fee from relayer fees too: quotes are grossed
// up, and the gas guard compares what the fee leaves the relayer.
func TestVaultRelayProtocolFee(t *testing.T) {
	e := vaultEnv(t)
	f := &fakeVault{pbps: 75}
	srv := newVaultServer(e, f)
	mux := http.NewServeMux()
	srv.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/vault/info", nil))
	var info Info
	json.Unmarshal(rec.Body.Bytes(), &info)
	if info.Fee != GrossUp(e.quote, 75) || info.Fee <= e.quote || info.ProtocolFeeBps != 75 {
		t.Fatalf("info %+v, want fee %d", info, GrossUp(e.quote, 75))
	}
	// Gas that the whole fee covers but its net does not.
	gas := e.quote - vaultStorage
	for _, c := range []struct {
		pbps int64
		ok   bool
	}{{0, true}, {75, false}} {
		f := &fakeVault{knownRoot: true, gasFee: gas, pbps: c.pbps}
		rec, out := postVault(t, newVaultServer(e, f), e.send)
		if (rec.Code == http.StatusOK) != c.ok {
			t.Errorf("protocol fee %d bps: status %d %v", c.pbps, rec.Code, out)
		}
	}
}
