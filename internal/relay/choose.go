package relay

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"sort"
	"strings"
	"sync"
)

// Several relayers, automatic failover. Clients ask every relayer they
// know for a quote, use the cheapest acceptable one, and if a submission
// fails for a reason that is not the request's fault (relayer down,
// overloaded, failing on chain) move on to the next. A proof binds one
// relayer's address and fee, so each attempt is proved afresh.

// HTTPError is a relayer's answer other than 200.
type HTTPError struct {
	Status int
	Msg    string
}

func (e *HTTPError) Error() string {
	if e.Msg == "" {
		return fmt.Sprintf("relay: HTTP %d", e.Status)
	}
	return "relay: " + e.Msg
}

// Retryable reports whether a failed submission is worth retrying with
// another relayer: the relayer could not be reached, was busy, or failed
// before broadcasting (502). It is not when the relayer refused the request
// itself (400: an invalid proof, a spent note), when the note is already in
// flight there or its transaction was broadcast and failed or has an
// unknown outcome (409: a second relayer would only race the first).
func Retryable(err error) bool {
	if err == nil {
		return false
	}
	var he *HTTPError
	if errors.As(err, &he) {
		switch he.Status {
		case 408, 425, 429, 500, 502, 503, 504:
			return true
		}
		return false
	}
	return true // transport errors: refused, reset, timed out
}

// FailoverMargin bounds how much more than the agreed fee a failover
// relayer may charge (10%) without asking the user again.
func WithinFailover(agreed, fee int64) bool { return fee <= agreed+agreed/10 }

// SplitURLs parses a comma-separated relayer list.
func SplitURLs(s string) []string {
	var out []string
	for _, u := range strings.Split(s, ",") {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// Candidate is a relayer whose quote was acceptable.
type Candidate struct {
	URL  string
	Info Info
	Fee  int64 // the fee that applies (single or batch)
}

// Choose asks every relayer for its info in parallel, keeps those that ok
// accepts and whose fee is at most maxFee, and orders them by fee, then by
// list order. It also returns why the others were left out.
func Choose(urls []string, info func(url string) (Info, error), fee func(Info) int64, ok func(Info) error, maxFee int64) ([]Candidate, []error) {
	type res struct {
		c   Candidate
		err error
	}
	out := make([]res, len(urls))
	var wg sync.WaitGroup
	for i, u := range urls {
		wg.Add(1)
		go func(i int, u string) {
			defer wg.Done()
			in, err := info(u)
			if err == nil {
				err = ok(in)
			}
			if err == nil {
				if f := fee(in); f <= 0 || f > maxFee {
					err = fmt.Errorf("fee %d is above the limit %d", f, maxFee)
				}
			}
			if err != nil {
				out[i] = res{err: fmt.Errorf("%s: %w", u, err)}
				return
			}
			out[i] = res{c: Candidate{URL: u, Info: in, Fee: fee(in)}}
		}(i, u)
	}
	wg.Wait()
	var good []Candidate
	var bad []error
	for _, r := range out {
		if r.err != nil {
			bad = append(bad, r.err)
		} else {
			good = append(good, r.c)
		}
	}
	sort.SliceStable(good, func(i, j int) bool { return good[i].Fee < good[j].Fee })
	return good, bad
}

// TokenPricing converts fees for a pool or vault that holds a GRC20 token.
// Gas is paid in ugnot, fees arrive in the token: Rate is how many ugnot
// one base unit of the token is worth to the operator. With Rate 0 the
// relayer charges its fixed MinFee and cannot check a fee against gas.
type TokenPricing struct {
	Token bool    // the realm holds a token, not GNOT
	Rate  float64 // ugnot per token base unit; 0: unknown
}

// fromUgnot converts a ugnot price into fee units (rounded up).
func (t TokenPricing) fromUgnot(u int64) int64 {
	if !t.Token {
		return u
	}
	if t.Rate <= 0 {
		return 0
	}
	v := float64(u) / t.Rate
	n := int64(v)
	if float64(n) < v {
		n++
	}
	return n
}

// covers reports whether fee (in fee units) pays at least u ugnot. With a
// token and no rate the operator chose a fixed fee; it is accepted.
func (t TokenPricing) covers(fee, u int64) bool {
	if !t.Token {
		return fee >= u
	}
	if t.Rate <= 0 {
		return true
	}
	return float64(fee)*t.Rate >= float64(u)
}

// PctOf is bps basis points of amount, rounded down, without overflow for
// any amount below 2^62. Relayer shares use it.
func PctOf(amount, bps int64) int64 {
	if bps <= 0 || amount <= 0 {
		return 0
	}
	return amount/10000*bps + amount%10000*bps/10000
}

// ProtocolFee is the realm's protocol fee on amount: bps basis points,
// rounded up as the realm does, without overflow below 2^62.
func ProtocolFee(amount, bps int64) int64 {
	if bps <= 0 || amount <= 0 {
		return 0
	}
	return amount/10000*bps + (amount%10000*bps+9999)/10000
}

// GrossUp is the smallest fee f whose part left after the realm's
// protocol fee, f - ProtocolFee(f, bps), is at least net: what a vault
// relayer must ask to still receive net (the vault charges its protocol
// fee on relayer fees too).
func GrossUp(net, bps int64) int64 {
	if net <= 0 || bps <= 0 {
		return net
	}
	if bps >= 10000 {
		return math.MaxInt64
	}
	// f - ceil(f*bps/10000) = floor(f*(10000-bps)/10000) >= net
	// <=> f >= ceil(net*10000/(10000-bps)).
	d := uint64(10000 - bps)
	hi, lo := bits.Mul64(uint64(net), 10000)
	if hi >= d {
		return math.MaxInt64
	}
	q, r := bits.Div64(hi, lo, d)
	if r > 0 {
		q++
	}
	if q > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(q)
}

// NetOf is what a fee leaves the relayer after the protocol fee.
func NetOf(fee, bps int64) int64 { return fee - ProtocolFee(fee, bps) }
