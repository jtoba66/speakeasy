//go:build js && wasm

package main

import (
	"syscall/js"

	"github.com/speakeasy-gno/speakeasy/internal/ceremony"
)

// ceremonyContribute(stateBytes) -> {state: Uint8Array, sha256}: adds a
// phase 2 contribution with fresh randomness (crypto/rand, which in the
// browser is crypto.getRandomValues). The randomness lives only in this
// call's memory and is never returned or stored.
func ceremonyContribute(a []js.Value) (map[string]any, error) {
	out, sum, err := ceremony.ContributeBytes(jsBytes(a[0]))
	if err != nil {
		return nil, err
	}
	u8 := js.Global().Get("Uint8Array").New(len(out))
	js.CopyBytesToJS(u8, out)
	return map[string]any{"state": u8, "sha256": sum}, nil
}
