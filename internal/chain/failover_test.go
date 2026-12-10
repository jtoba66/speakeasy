package chain

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/client"
)

// fakeNode answers status for chain id network and counts its calls.
func fakeNode(t *testing.T, network string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"result":{"node_info":{"network":"`+network+`"},"sync_info":{"latest_block_height":"1"}}}`)
	}))
}

// downNode is a node behind a proxy that answers with an HTML error page.
func downNode(hits *atomic.Int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "<html>502 Bad Gateway</html>")
	}))
}

func TestSplitRPC(t *testing.T) {
	got := splitRPC(" https://a:443 ,https://b,, ")
	if len(got) != 2 || got[0] != "https://a:443" || got[1] != "https://b" {
		t.Fatalf("splitRPC: %q", got)
	}
}

func TestFailoverMovesPastADownNodeAndStays(t *testing.T) {
	var downHits, upHits atomic.Int32
	down, up := downNode(&downHits), fakeNode(t, "onyx-1", &upHits)
	defer down.Close()
	defer up.Close()

	fc, err := newFailoverCaller([]string{down.URL, up.URL})
	if err != nil {
		t.Fatal(err)
	}
	rpc := rpcclient.NewRPCClient(fc)
	for i := 0; i < 3; i++ {
		st, err := rpc.Status(context.Background(), nil)
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		if st.NodeInfo.Network != "onyx-1" {
			t.Fatalf("network %q", st.NodeInfo.Network)
		}
	}
	// The down node is tried once; after that calls go straight to the
	// node that answered.
	if downHits.Load() != 1 || upHits.Load() != 3 {
		t.Fatalf("down hit %d times, up %d times", downHits.Load(), upHits.Load())
	}
}

func TestFailoverAllDown(t *testing.T) {
	var a, b atomic.Int32
	n1, n2 := downNode(&a), downNode(&b)
	defer n1.Close()
	defer n2.Close()
	fc, err := newFailoverCaller([]string{n1.URL, n2.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rpcclient.NewRPCClient(fc).Status(context.Background(), nil); err == nil {
		t.Fatal("expected an error when every node is down")
	} else if !strings.Contains(err.Error(), n1.URL) || !strings.Contains(err.Error(), n2.URL) {
		t.Fatalf("error should name both nodes: %v", err)
	}
}

func TestDialKeepsADownNodeButRefusesAWrongChain(t *testing.T) {
	var d, u, w atomic.Int32
	down, up, wrong := downNode(&d), fakeNode(t, "onyx-1", &u), fakeNode(t, "test-13", &w)
	defer down.Close()
	defer up.Close()
	defer wrong.Close()

	if _, err := Dial(Config{RPC: down.URL + "," + up.URL, ChainID: "onyx-1"}, nil); err != nil {
		t.Fatalf("a down first node should not stop Dial: %v", err)
	}
	if _, err := Dial(Config{RPC: up.URL + "," + wrong.URL, ChainID: "onyx-1"}, nil); err == nil || !strings.Contains(err.Error(), "test-13") {
		t.Fatalf("a node on another chain must be refused, got %v", err)
	}
	if _, err := Dial(Config{RPC: down.URL, ChainID: "onyx-1"}, nil); err == nil {
		t.Fatal("Dial with no reachable node must fail")
	}
}
