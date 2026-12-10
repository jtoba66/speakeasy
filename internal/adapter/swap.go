// Package adapter builds the call data that binds a shielded withdrawal to
// what an adapter realm must do with it (see the vault's TransactFor and
// realm/r/speakeasytest/swap). The encoding mirrors the adapter's swapCall
// byte for byte; the owner's proof commits to its SHA-256.
package adapter

import (
	"encoding/binary"
	"errors"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/shielded"
)

// SwapVersion tags the swap call data format.
const SwapVersion = "speakeasy-swap-v1"

// Swap directions.
const (
	GnotToToken = "gnot>token"
	TokenToGnot = "token>gnot"
)

// SwapCall is the call data for a private swap: direction, minimum output,
// surplus address and the deposit (into the other vault) that re-shields
// minOut for the owner.
func SwapCall(dir string, minOut int64, surplusTo string, d shielded.TransactArgs) ([]byte, error) {
	if dir != GnotToToken && dir != TokenToGnot {
		return nil, errors.New("adapter: direction must be gnot>token or token>gnot")
	}
	if minOut <= 0 || d.ExtAmount != minOut {
		return nil, errors.New("adapter: the deposit must re-shield exactly minOut")
	}
	var b []byte
	b = append(b, SwapVersion...)
	b = append(b, 0)
	b = append(b, dir...)
	b = append(b, 0)
	b = binary.BigEndian.AppendUint64(b, uint64(minOut))
	b = append(b, surplusTo...)
	b = append(b, 0)
	b = append(b, d.Proof...)
	for _, e := range []fr.Element{d.Root, d.AssocRoot, d.Nullifiers[0], d.Nullifiers[1], d.Outputs[0], d.Outputs[1]} {
		x := e.Bytes()
		b = append(b, x[:]...)
	}
	nonce := d.DepositNonce
	if len(nonce) != 32 {
		return nil, errors.New("adapter: the deposit needs its 32-byte nonce")
	}
	b = append(b, nonce...)
	b = append(b, d.Enc[0]...)
	b = append(b, d.Enc[1]...)
	return b, nil
}
