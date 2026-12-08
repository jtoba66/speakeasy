package pool

import (
	"encoding/hex"
	"strings"
	"testing"
)

func leaf(i int) []byte {
	b := make([]byte, 32)
	b[30], b[31] = byte(i>>8), byte(i)
	return b
}

// Drives the commitment store across a chunk boundary without proofs.
func TestCommitmentsAcrossChunks(t *testing.T) {
	const n = chunkSize + 10
	for i := 0; i < n; i++ {
		appendCommitment(nextIndex, leaf(i))
		nextIndex++
	}
	if got := fullChunks.Size(); got != 1 {
		t.Fatalf("full chunks = %d, want 1", got)
	}
	if got := len(openChunk.data); got != 10*32 {
		t.Fatalf("open chunk holds %d bytes, want %d", got, 10*32)
	}
	page := strings.Split(Commitments(chunkSize-2, 5), ",")
	if len(page) != 5 {
		t.Fatalf("page has %d entries, want 5", len(page))
	}
	for k, h := range page {
		if want := hex.EncodeToString(leaf(chunkSize - 2 + k)); h != want {
			t.Fatalf("entry %d = %s, want %s", k, h, want)
		}
	}
	if Commitments(n, 5) != "" {
		t.Fatal("reading past the end should be empty")
	}
	if got := strings.Count(Commitments(0, maxPage), ",") + 1; got != n {
		t.Fatalf("full read returned %d entries, want %d", got, n)
	}
}

func TestNullifierSet(t *testing.T) {
	a, b := leaf(1), leaf(257) // same shard: last byte 0x01
	if isSpent(a) || isSpent(b) {
		t.Fatal("fresh set reports spent")
	}
	markSpent(a)
	if !isSpent(a) || isSpent(b) {
		t.Fatal("membership wrong after one spend")
	}
	markSpent(b)
	if !isSpent(b) {
		t.Fatal("second entry in the same shard not found")
	}
	if SpentShard(1) != hex.EncodeToString(a)+hex.EncodeToString(b) {
		t.Fatal("SpentShard should return the sorted hex entries")
	}
}

func TestNullifierShardStaysSorted(t *testing.T) {
	sh := nullifierShards[7]
	for _, v := range []int{9, 3, 12, 1, 7, 5} {
		b := leaf(v << 8)
		b[31] = 7
		markSpent(b)
	}
	for i := 64; i < len(sh.data); i += 64 {
		if sh.data[i-64:i] >= sh.data[i:i+64] {
			t.Fatal("shard not strictly sorted")
		}
	}
	for _, v := range []int{9, 3, 12, 1, 7, 5} {
		b := leaf(v << 8)
		b[31] = 7
		if !isSpent(b) {
			t.Fatalf("entry %d not found", v)
		}
	}
	b := leaf(4 << 8)
	b[31] = 7
	if isSpent(b) {
		t.Fatal("absent entry found")
	}
	if got := len(SpentShard(7)); got != 6*64 {
		t.Fatalf("SpentShard hex length %d, want %d", got, 6*64)
	}
	if VKDigest("withdraw") == "" || VKDigest("withdraw") == VKDigest("insert") || VKDigest("x") != "" {
		t.Fatal("VKDigest")
	}
}

func TestNoteSizeAndFormat(t *testing.T) {
	if NoteSize() != Denomination {
		t.Fatal("NoteSize")
	}
	for in, want := range map[int64]string{1_000_000: "1", 10_000_000: "10", 1_500_000: "1.5", 250_000: "0.25"} {
		if got := fmtUnits(in, 6); got != want {
			t.Fatalf("fmtUnits(%d, 6) = %s, want %s", in, got, want)
		}
	}
	// A 4-decimal token, and a unit without decimals.
	for in, want := range map[int64]string{10_000: "1", 12_345: "1.2345", 5: "0.0005"} {
		if got := fmtUnits(in, 4); got != want {
			t.Fatalf("fmtUnits(%d, 4) = %s, want %s", in, got, want)
		}
	}
	if fmtUnits(42, 0) != "42" || fmtAmount(1_500_000) != "1.5 GNOT" {
		t.Fatal("fmtUnits/fmtAmount")
	}
}
