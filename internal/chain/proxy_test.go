package chain

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/client"
)

// With a proxy set, node RPC goes through it: a fake HTTP proxy answers a
// status query for a node address that does not exist.
func TestRPCThroughProxy(t *testing.T) {
	var saw string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saw = r.URL.String() // a proxy receives the absolute target URL
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"result":{"node_info":{"network":"via-proxy"}}}`)
	}))
	defer proxy.Close()
	t.Cleanup(func() { http.DefaultTransport.(*http.Transport).Proxy = http.ProxyFromEnvironment; proxyOn = false })
	if err := UseProxy("ftp://x"); err == nil {
		t.Fatal("accepted a non-proxy URL")
	}
	if err := UseProxy(proxy.URL); err != nil {
		t.Fatal(err)
	}
	rpc := rpcclient.NewRPCClient(newProxyCaller("http://node.invalid:26657"))
	st, err := rpc.Status(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if st.NodeInfo.Network != "via-proxy" || !strings.HasPrefix(saw, "http://node.invalid:26657") {
		t.Fatalf("request did not go through the proxy: %q %q", st.NodeInfo.Network, saw)
	}
}
