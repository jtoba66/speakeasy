package zk

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/consensys/gnark/backend/groth16"
)

// VKDigest matches the realm's VKDigest: SHA-256 over alphaBeta | gamma |
// delta | IC in the Gno byte layout.
func VKDigest(vk groth16.VerifyingKey) string {
	ab, g, d, ic := VKParts(vk)
	h := sha256.New()
	h.Write(ab)
	h.Write(g)
	h.Write(d)
	for _, p := range ic {
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}
