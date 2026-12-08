package chain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/lib/client"
	types "github.com/gnolang/gno/tm2/pkg/bft/rpc/lib/types"
)

// UseProxy routes this process's HTTP traffic (node RPC, relayers,
// association sets) through a proxy, e.g. socks5://127.0.0.1:9050 for Tor,
// so neither the node nor the relayer sees the user's IP address. The
// gno RPC client dials directly, so Dial swaps in proxyCaller when set.
func UseProxy(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "socks5" && u.Scheme != "socks5h" && u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("proxy must look like socks5://127.0.0.1:9050, got %q", raw)
	}
	if u.Scheme == "socks5h" { // net/http resolves through the proxy for socks5 too
		u.Scheme = "socks5"
	}
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return errors.New("proxy: unexpected default transport")
	}
	t.Proxy = http.ProxyURL(u)
	proxyOn = true
	return nil
}

var proxyOn bool

// ClearProxy undoes UseProxy (tests).
func ClearProxy() {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		t.Proxy = http.ProxyFromEnvironment
	}
	proxyOn = false
}

// ProxyOn reports whether UseProxy has been called.
func ProxyOn() bool { return proxyOn }

// proxyCaller is a JSON-RPC caller over net/http (and so over the proxy).
type proxyCaller struct {
	url string
	hc  *http.Client
}

var _ rpcclient.Client = (*proxyCaller)(nil)

func newProxyCaller(rpcURL string) *proxyCaller {
	return &proxyCaller{url: rpcURL, hc: &http.Client{Timeout: 2 * time.Minute}}
}

func (p *proxyCaller) post(ctx context.Context, body any, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (p *proxyCaller) SendRequest(ctx context.Context, r types.RPCRequest) (*types.RPCResponse, error) {
	var out types.RPCResponse
	if err := p.post(ctx, r, &out); err != nil {
		return nil, err
	}
	if out.ID != r.ID {
		if out.Error != nil {
			return nil, out.Error
		}
		return nil, errors.New("rpc: response id mismatch")
	}
	return &out, nil
}

func (p *proxyCaller) SendBatch(ctx context.Context, rs types.RPCRequests) (types.RPCResponses, error) {
	var out types.RPCResponses
	if err := p.post(ctx, rs, &out); err != nil {
		return nil, err
	}
	if len(out) != len(rs) {
		return nil, errors.New("rpc: batch size mismatch")
	}
	return out, nil
}

func (p *proxyCaller) Close() error { return nil }
