package amm

import "testing"

func TestOut(t *testing.T) {
	// 1000 in against 100000/100000 at 0.3%: 1000*9970*100000 / (100000*10000 + 9970000) = 987
	if got := out(1000, 100000, 100000); got != 987 {
		t.Fatalf("out = %d, want 987", got)
	}
	if out(0, 1, 1) != 0 || out(1, 0, 1) != 0 {
		t.Fatal("degenerate inputs")
	}
	// Large reserves do not overflow.
	if got := out(1_000_000_000, 400_000_000_000_000, 400_000_000_000_000); got <= 0 || got >= 1_000_000_000 {
		t.Fatalf("large: %d", got)
	}
	// Beyond the bound the output is refused, never inflated by a wrap.
	if got := out(1_000_000_000, 1_000_000_000_000_000_000, 1_000_000_000_000_000_000); got != 0 {
		t.Fatalf("over the bound: %d", got)
	}
}
