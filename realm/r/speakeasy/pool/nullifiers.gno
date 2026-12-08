package pool

import (
	"encoding/hex"
)

// The nullifier log: every spent nullifier hash in spend order, 32 bytes
// each. Wallets download all of it (incrementally) and check their notes
// locally, so no query ever depends on which notes a wallet owns. Asking
// about one's own notes, even by shard, lets the node match a wallet's
// queries to the withdrawal that follows them. (SpentShard remains for
// relayers, which submit the hash publicly anyway.)
const nullChunk = 256

var (
	nullOpen  = &shard{}
	nullFull  = newChunkIndex()
	nullCount uint64
)

func appendNullifier(nh []byte) {
	nullOpen.data += string(nh)
	nullCount++
	if nullCount%nullChunk == 0 {
		nullFull.Set(chunkKey(nullCount/nullChunk-1), nullOpen.data)
		nullOpen.data = ""
	}
}

// NullifierCount returns how many notes have been spent.
func NullifierCount() uint64 { return nullCount }

// Nullifiers returns up to count spent nullifier hashes from start, as
// concatenated hex (64 chars each), in spend order.
func Nullifiers(start, count int) string {
	if start < 0 || count <= 0 || uint64(start) >= nullCount {
		return ""
	}
	if count > maxPage {
		count = maxPage
	}
	out := make([]byte, 0, count*64)
	for i := start; i < start+count && uint64(i) < nullCount; i++ {
		c := nullOpen.data
		if uint64(i)/nullChunk != nullCount/nullChunk {
			c, _ = nullFull.Get(chunkKey(uint64(i) / nullChunk)).(string)
		}
		off := (i % nullChunk) * 32
		n := len(out)
		out = append(out, make([]byte, 64)...)
		hex.Encode(out[n:], []byte(c[off:off+32]))
	}
	return string(out)
}
