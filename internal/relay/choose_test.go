package relay

import (
	"errors"
	"net"
	"testing"
)

func TestRetryable(t *testing.T) {
	for err, want := range map[error]bool{
		&HTTPError{Status: 503}:                              true,
		&HTTPError{Status: 502}:                              true,
		&HTTPError{Status: 429}:                              true,
		&HTTPError{Status: 422}:                              false,
		&HTTPError{Status: 409}:                              false, // in flight there, or broadcast and failed: do not race it
		&HTTPError{Status: 400}:                              false,
		&net.OpError{Op: "dial", Err: errors.New("refused")}: true,
	} {
		if Retryable(err) != want {
			t.Errorf("Retryable(%v) = %v", err, !want)
		}
	}
	if Retryable(nil) {
		t.Error("nil is not retryable")
	}
}

func TestChooseOrdersByFeeThenListOrder(t *testing.T) {
	quotes := map[string]Info{
		"a": {Address: "ga", Fee: 50, Pool: "p"},
		"b": {Address: "gb", Fee: 40, Pool: "p"},
		"c": {Address: "gc", Fee: 40, Pool: "p"},
		"d": {Address: "gd", Fee: 999, Pool: "p"}, // above the cap
		"e": {Address: "ge", Fee: 30, Pool: "other"},
	}
	info := func(u string) (Info, error) {
		if u == "down" {
			return Info{}, errors.New("connection refused")
		}
		return quotes[u], nil
	}
	ok := func(in Info) error {
		if in.Pool != "p" {
			return errors.New("wrong pool")
		}
		return nil
	}
	good, bad := Choose([]string{"a", "down", "b", "c", "d", "e"}, info, func(in Info) int64 { return in.Fee }, ok, 100)
	var order []string
	for _, c := range good {
		order = append(order, c.URL)
	}
	if len(order) != 3 || order[0] != "b" || order[1] != "c" || order[2] != "a" {
		t.Fatalf("order %v", order)
	}
	if len(bad) != 3 {
		t.Fatalf("want 3 rejected, got %v", bad)
	}
	if !WithinFailover(40, 44) || WithinFailover(40, 45) {
		t.Fatal("failover margin is 10%")
	}
}

func TestSplitURLs(t *testing.T) {
	got := SplitURLs(" http://a/ ,http://b,, ")
	if len(got) != 2 || got[0] != "http://a" || got[1] != "http://b" {
		t.Fatalf("%v", got)
	}
}

func TestTokenPricing(t *testing.T) {
	gnot := TokenPricing{}
	if gnot.fromUgnot(1234) != 1234 || !gnot.covers(100, 100) || gnot.covers(99, 100) {
		t.Fatal("GNOT pricing must be the identity")
	}
	// 1 token base unit = 2.5 ugnot: 1001 ugnot needs 401 units (rounded up).
	tok := TokenPricing{Token: true, Rate: 2.5}
	if got := tok.fromUgnot(1001); got != 401 {
		t.Fatalf("fromUgnot = %d, want 401", got)
	}
	if !tok.covers(401, 1001) || tok.covers(400, 1001) {
		t.Fatal("covers with a rate")
	}
	// No rate: a fixed fee the operator chose; quotes need -fee.
	fixed := TokenPricing{Token: true}
	if fixed.fromUgnot(1000) != 0 || !fixed.covers(1, 1_000_000) {
		t.Fatal("fixed token pricing")
	}
}

func TestProtocolFee(t *testing.T) {
	for _, c := range []struct{ amount, bps, want int64 }{
		{1_000_000, 25, 2_500}, {399, 25, 1}, {1, 25, 1}, {401, 25, 2}, {9_999, 25, 25},
		{0, 25, 0}, {1_000_000, 0, 0}, {1 << 61, 100, (1<<61)/100 + 1},
	} {
		if got := ProtocolFee(c.amount, c.bps); got != c.want {
			t.Errorf("ProtocolFee(%d, %d) = %d, want %d", c.amount, c.bps, got, c.want)
		}
	}
}

func TestPctOf(t *testing.T) {
	for _, c := range []struct{ amount, bps, want int64 }{
		{1_000_000, 25, 2_500}, {1_000_000, 75, 7_500}, {1_500_000, 75, 11_250},
		{9_999, 25, 24}, {0, 25, 0}, {1_000_000, 0, 0}, {1 << 61, 100, (1 << 61) / 100},
	} {
		if got := PctOf(c.amount, c.bps); got != c.want {
			t.Errorf("PctOf(%d, %d) = %d, want %d", c.amount, c.bps, got, c.want)
		}
	}
}

// GrossUp is the smallest fee whose part left after the protocol fee
// covers the net amount.
func TestGrossUp(t *testing.T) {
	for _, bps := range []int64{0, 75, 100} {
		for _, net := range []int64{0, 1, 9_999, 10_000, 91_900, 1 << 40, 1 << 61} {
			f := GrossUp(net, bps)
			if NetOf(f, bps) < net || (f > 0 && NetOf(f-1, bps) >= net) {
				t.Errorf("GrossUp(%d, %d) = %d: net %d, one less nets %d", net, bps, f, NetOf(f, bps), NetOf(f-1, bps))
			}
			if bps == 0 && f != net {
				t.Errorf("GrossUp(%d, 0) = %d", net, f)
			}
		}
	}
	// 10075 pays 75 of protocol fee and nets 10000; 10074 also pays 75.
	if got := GrossUp(10_000, 75); got != 10_076 {
		t.Errorf("GrossUp(10000, 75) = %d, want 10076", got)
	}
}
