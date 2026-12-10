//go:build js && wasm

// Command wasm exposes the prover to the web app as a global `speakeasy`
// object. Proving keys are passed in as bytes (the page fetches them), and
// the tree is rebuilt from the pool's commitment list, so nothing secret
// ever leaves the browser.
package main

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"syscall/js"

	"github.com/consensys/gnark/logger"

	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/note"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

var keys = map[string]*zk.Keys{}

// The note tree lives here between calls: pages fetch only new leaves and
// hand them to syncLeaves, so a withdrawal never rebuilds from scratch.
var (
	tree      = merkle.New()
	leafIndex = map[string]int{}
)

func main() {
	logger.Disable()
	api := js.Global().Get("Object").New()
	api.Set("loadKeys", fn(loadKeys))
	api.Set("newNote", fn(newNote))
	api.Set("inspectNote", fn(inspectNote))
	api.Set("addressField", fn(addressField))
	api.Set("syncLeaves", fn(syncLeaves))
	api.Set("resetTree", fn(func([]js.Value) (map[string]any, error) {
		tree, leafIndex = merkle.New(), map[string]int{}
		return map[string]any{}, nil
	}))
	api.Set("vkDigest", fn(vkDigest))
	api.Set("proveWithdraw", fn(proveWithdraw))
	registerVault(api)
	api.Set("ceremonyContribute", fn(ceremonyContribute))
	js.Global().Set("speakeasy", api)
	js.Global().Call("dispatchEvent", js.Global().Get("Event").New("speakeasy-ready"))
	select {}
}

// fn wraps a Go function so JS gets {ok:true, ...} or {ok:false, error}.
func fn(f func(args []js.Value) (map[string]any, error)) js.Func {
	return js.FuncOf(func(_ js.Value, args []js.Value) (out any) {
		defer func() {
			if r := recover(); r != nil {
				out = map[string]any{"ok": false, "error": fmt.Sprint(r)}
			}
		}()
		res, err := f(args)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		res["ok"] = true
		return res
	})
}

func jsBytes(v js.Value) []byte {
	b := make([]byte, v.Get("length").Int())
	js.CopyBytesToGo(b, v)
	return b
}

// loadKeys(name, r1csBytes, pkBytes, vkBytes)
func loadKeys(a []js.Value) (map[string]any, error) {
	name := a[0].String()
	k, err := zk.LoadBytes(name, jsBytes(a[1]), jsBytes(a[2]), jsBytes(a[3]))
	if err != nil {
		return nil, err
	}
	keys[name] = k
	return map[string]any{}, nil
}

func key(name string) (*zk.Keys, error) {
	k, ok := keys[name]
	if !ok {
		return nil, fmt.Errorf("%s keys not loaded", name)
	}
	return k, nil
}

func noteInfo(n note.Note) map[string]any {
	cm, nh := n.Commitment(), n.NullifierHash()
	return map[string]any{
		"note":          n.String(),
		"commitment":    hexElem(cm.Bytes()),
		"nullifierHash": hexElem(nh.Bytes()),
	}
}

func hexElem(b [32]byte) string { return hex.EncodeToString(b[:]) }

func newNote(_ []js.Value) (map[string]any, error) {
	n, err := note.New()
	if err != nil {
		return nil, err
	}
	return noteInfo(n), nil
}

func inspectNote(a []js.Value) (map[string]any, error) {
	n, err := note.Parse(a[0].String())
	if err != nil {
		return nil, err
	}
	return noteInfo(n), nil
}

func addressField(a []js.Value) (map[string]any, error) {
	f := note.AddressField(a[0].String())
	return map[string]any{"field": hexElem(f.Bytes())}, nil
}

// syncLeaves(hexLeaves[], total) appends leaves beyond the current count.
// total is the chain's leaf count; if it is below ours the pool was reset
// or redeployed and the tree starts over. Returns {count, root}.
func syncLeaves(a []js.Value) (map[string]any, error) {
	list, total := a[0], a[1].Int()
	if total < int(tree.NextIndex()) {
		tree, leafIndex = merkle.New(), map[string]int{}
	}
	for i := 0; i < list.Length(); i++ {
		h := list.Index(i).String()
		bz, err := hex.DecodeString(h)
		if err != nil || len(bz) != 32 {
			return nil, fmt.Errorf("bad commitment %d", i)
		}
		var e fieldElem
		if err := e.SetBytesCanonical(bz); err != nil {
			return nil, err
		}
		idx, err := tree.Insert(e)
		if err != nil {
			return nil, err
		}
		leafIndex[h] = int(idx)
	}
	r := tree.Root()
	return map[string]any{"count": int(tree.NextIndex()), "root": hexElem(r.Bytes())}, nil
}

// vkDigest(name) returns the digest of a loaded key, to compare with the
// pool's VKDigest query.
func vkDigest(a []js.Value) (map[string]any, error) {
	k, err := key(a[0].String())
	if err != nil {
		return nil, err
	}
	return map[string]any{"digest": zk.VKDigest(k.VK)}, nil
}

// proveWithdraw(note, recipient, relayer, fee) -> {root, nullifierHash, proof, index}
// against the tree built by syncLeaves.
func proveWithdraw(a []js.Value) (map[string]any, error) {
	k, err := key(zk.Withdraw)
	if err != nil {
		return nil, err
	}
	n, err := note.Parse(a[0].String())
	if err != nil {
		return nil, err
	}
	cm := n.Commitment()
	idx, ok := leafIndex[hexElem(cm.Bytes())]
	if !ok {
		return nil, fmt.Errorf("this note's deposit is not in the pool's tree yet")
	}
	// a[4]: association-set leaves (hex), for pools with a provider.
	var assoc *zk.Assoc
	if len(a) > 4 && a[4].Truthy() {
		set := merkle.New()
		found := false
		for i := 0; i < a[4].Length(); i++ {
			e, err := parseElem(a[4].Index(i).String())
			if err != nil {
				return nil, err
			}
			if _, err := set.Insert(e); err != nil {
				return nil, err
			}
			if e == cm {
				assoc, found = &zk.Assoc{Tree: set, Index: uint64(i)}, true
			}
		}
		if !found {
			return nil, fmt.Errorf("this note's deposit is not in the provider's association set yet")
		}
	}
	pub, proof, err := zk.ProveWithdraw(k, tree, n, uint64(idx), a[1].String(), a[2].String(), int64(a[3].Int()), assoc)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"index":         idx,
		"root":          hexElem(pub.Root.Bytes()),
		"nullifierHash": hexElem(pub.NullifierHash.Bytes()),
		"proof":         base64.StdEncoding.EncodeToString(proof),
		"assocRoot":     hexElem(pub.AssocRoot.Bytes()),
	}, nil
}
