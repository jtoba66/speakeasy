package vault

import "testing"

func TestBpsLabel(t *testing.T) {
	for bps, want := range map[int64]string{25: "0.25%", 50: "0.5%", 75: "0.75%", 100: "1%", 5: "0.05%", 10: "0.1%"} {
		if got := bpsLabel(bps); got != want {
			t.Errorf("bpsLabel(%d) = %q, want %q", bps, got, want)
		}
	}
}
