package chain

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/lib/client"
	httpclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/lib/client/http"
	types "github.com/gnolang/gno/tm2/pkg/bft/rpc/lib/types"
)

// splitRPC reads a node RPC setting: one URL, or several separated by
// commas, tried in order.
func splitRPC(s string) []string {
	var out []string
	for _, u := range strings.Split(s, ",") {
		if u = strings.TrimSpace(u); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// failoverCaller sends each request to the node that last answered and
// moves to the next node only when one cannot be reached. An error a node
// returns about the request itself comes back inside the response, so it
// is final and never retried elsewhere. A broadcast retried on another node
// is the same signed transaction, so it cannot be applied twice.
type failoverCaller struct {
	urls    []string
	callers []rpcclient.Client
	mu      sync.Mutex
	cur     int
}

func newFailoverCaller(urls []string) (*failoverCaller, error) {
	f := &failoverCaller{urls: urls}
	for _, u := range urls {
		if proxyOn {
			f.callers = append(f.callers, newProxyCaller(u))
			continue
		}
		c, err := httpclient.NewClient(u)
		if err != nil {
			return nil, fmt.Errorf("chain: node %s: %w", u, err)
		}
		f.callers = append(f.callers, c)
	}
	return f, nil
}

func (f *failoverCaller) try(do func(rpcclient.Client) error) error {
	f.mu.Lock()
	start := f.cur
	f.mu.Unlock()
	var errs []error
	for i := range f.callers {
		k := (start + i) % len(f.callers)
		err := do(f.callers[k])
		if err == nil {
			f.mu.Lock()
			f.cur = k
			f.mu.Unlock()
			return nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", f.urls[k], err))
	}
	return errors.Join(errs...)
}

func (f *failoverCaller) SendRequest(ctx context.Context, r types.RPCRequest) (*types.RPCResponse, error) {
	var out *types.RPCResponse
	err := f.try(func(c rpcclient.Client) (err error) {
		out, err = c.SendRequest(ctx, r)
		return err
	})
	return out, err
}

func (f *failoverCaller) SendBatch(ctx context.Context, rs types.RPCRequests) (types.RPCResponses, error) {
	var out types.RPCResponses
	err := f.try(func(c rpcclient.Client) (err error) {
		out, err = c.SendBatch(ctx, rs)
		return err
	})
	return out, err
}

func (f *failoverCaller) Close() error {
	var errs []error
	for _, c := range f.callers {
		errs = append(errs, c.Close())
	}
	return errors.Join(errs...)
}
