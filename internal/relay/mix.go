package relay

import (
	"crypto/rand"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
)

// Timing mixing. A relayer that submits each request the moment it
// arrives lets anyone who sees the request (the relayer itself, a network
// observer, the user's own RPC node watching their activity) match it to
// the transaction that lands seconds later. With mixing, requests wait for
// the next round, and each round's requests are submitted together in a
// random order, so a transaction cannot be told apart from the others in
// its round by timing.

// A round submits its jobs one after another, each waiting for a block, so
// a request may wait the interval plus its round's submissions. Capping
// both keeps that under the HTTP write timeout (3 minutes): 90 s plus 10
// submissions of a few seconds each. A full round refuses new requests
// (the client retries shortly), and one client may hold only a few of a
// round's slots, so nobody can fill it alone (onion users share a key).
const (
	MaxMixInterval = 90 * time.Second
	maxPerRound    = 10
	maxPerClient   = 3
)

type mixJob struct {
	client string
	run    func() (*chain.TxResult, error)
	merge  *mergeable
	done   chan mixResult
}

// mergeable marks a pool withdrawal (or batch) that a mixing round may
// combine with other users' withdrawals from the same pool into one
// transaction. Sharing a transaction hides which withdrawals belong
// together better than sharing a round, and pays the fixed overhead once.
type mergeable struct {
	srv   *Server
	args  []chain.WithdrawArgs
	check func() error
}

// maxMerged bounds withdrawals combined into one round transaction.
const maxMerged = 2 * MaxBatch

type mixResult struct {
	res *chain.TxResult
	err error
}

type mixer struct {
	mu    sync.Mutex
	every time.Duration
	queue []mixJob
	start sync.Once
}

var mix = &mixer{}

// SetMixInterval turns timing mixing on (d > 0) for every submission from
// this process, pool and vault alike. Call it once, before serving.
func SetMixInterval(d time.Duration) {
	if d > MaxMixInterval {
		d = MaxMixInterval
	}
	mix.mu.Lock()
	mix.every = d
	mix.mu.Unlock()
}

// submit runs a submission under the shared key lock, immediately or in
// the next mixing round. client is the requester's rate-limit key ("" is
// not capped per client).
func submit(client string, run func() (*chain.TxResult, error)) (*chain.TxResult, error) {
	return submitMergeable(client, run, nil)
}

// submitMergeable is submit for a job that a round may merge (m != nil).
func submitMergeable(client string, run func() (*chain.TxResult, error), m *mergeable) (*chain.TxResult, error) {
	mix.mu.Lock()
	every := mix.every
	if every <= 0 {
		mix.mu.Unlock()
		submitMu.Lock()
		defer submitMu.Unlock()
		return run()
	}
	if len(mix.queue) >= maxPerRound {
		mix.mu.Unlock()
		return nil, errBusy{http.StatusServiceUnavailable, "relayer busy: this round is full; retry in a minute"}
	}
	if client != "" {
		n := 0
		for _, q := range mix.queue {
			if q.client == client {
				n++
			}
		}
		if n >= maxPerClient {
			mix.mu.Unlock()
			return nil, errBusy{http.StatusTooManyRequests, "too many of your requests wait for this round; retry in a minute"}
		}
	}
	j := mixJob{client: client, run: run, merge: m, done: make(chan mixResult, 1)}
	mix.queue = append(mix.queue, j)
	mix.mu.Unlock()
	mix.start.Do(func() { go mix.loop(every) })
	r := <-j.done
	return r.res, r.err
}

func (m *mixer) loop(every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for range t.C {
		m.mu.Lock()
		round := m.queue
		m.queue = nil
		m.mu.Unlock()
		shuffle(round)
		runRound(round)
	}
}

// runRound submits a round: pool withdrawals are merged per pool into
// transactions of up to maxMerged withdrawals; everything else, and any
// group of one, is submitted on its own.
func runRound(round []mixJob) {
	groups := map[*Server][]mixJob{}
	var order []*Server
	var rest []mixJob
	for _, j := range round {
		if j.merge == nil {
			rest = append(rest, j)
			continue
		}
		if _, ok := groups[j.merge.srv]; !ok {
			order = append(order, j.merge.srv)
		}
		groups[j.merge.srv] = append(groups[j.merge.srv], j)
	}
	for _, srv := range order {
		var chunk []mixJob
		n := 0
		for _, j := range groups[srv] {
			if n+len(j.merge.args) > maxMerged && len(chunk) > 0 {
				runMerged(srv, chunk)
				chunk, n = nil, 0
			}
			chunk = append(chunk, j)
			n += len(j.merge.args)
		}
		runMerged(srv, chunk)
	}
	for _, j := range rest {
		j.done <- runJob(j.run)
	}
}

// runMerged submits jobs as one transaction. Jobs whose chain checks fail
// are answered with the error and left out. If the merged transaction
// fails, each job is retried on its own, so one bad withdrawal cannot sink
// the others.
func runMerged(srv *Server, js []mixJob) {
	if len(js) == 1 {
		js[0].done <- runJob(js[0].run)
		return
	}
	submitMu.Lock()
	defer submitMu.Unlock()
	var ok []mixJob
	var args []chain.WithdrawArgs
	var fees int64
	for _, j := range js {
		if r := runLocked(func() (*chain.TxResult, error) { return nil, j.merge.check() }); r.err != nil {
			j.done <- r
			continue
		}
		ok = append(ok, j)
		args = append(args, j.merge.args...)
		for _, a := range j.merge.args {
			fees += a.Fee
		}
	}
	if len(ok) == 0 {
		return
	}
	n := int64(len(args))
	guard := func(gasWanted, gasFee int64) error {
		if !srv.Pricing.covers(fees, gasFee+n*withdrawStorage) {
			return fmt.Errorf("round fees %d do not cover gas %d", fees, gasFee+n*withdrawStorage)
		}
		return nil
	}
	if len(ok) > 1 {
		r := runLocked(func() (*chain.TxResult, error) { return srv.Client.WithdrawBatchGuarded(args, guard) })
		if r.err == nil {
			for _, j := range ok {
				j.done <- r
			}
			return
		}
		log.Printf("relay: merged round of %d withdrawals failed (%v); submitting one by one", n, r.err)
	}
	for _, j := range ok {
		j.done <- runLocked(j.run)
	}
}

// runJob submits under the key lock and turns a panic into an error, so
// one bad submission cannot take the relayer down or leave the lock held.
func runJob(run func() (*chain.TxResult, error)) mixResult {
	submitMu.Lock()
	defer submitMu.Unlock()
	return runLocked(run)
}

// runLocked is runJob for a caller already holding submitMu.
func runLocked(run func() (*chain.TxResult, error)) (r mixResult) {
	defer func() {
		if p := recover(); p != nil {
			r = mixResult{nil, fmt.Errorf("relay: submission failed: %v", p)}
		}
	}()
	res, err := run()
	return mixResult{res, err}
}

// shuffle is a Fisher-Yates shuffle with crypto/rand, so the order within
// a round is unpredictable.
func shuffle(js []mixJob) {
	for i := len(js) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			continue
		}
		k := int(n.Int64())
		js[i], js[k] = js[k], js[i]
	}
}

// FlushMix submits the waiting round now instead of at the next tick (on
// shutdown, so nobody's request is held back by it).
func FlushMix() {
	mix.mu.Lock()
	round := mix.queue
	mix.queue = nil
	mix.mu.Unlock()
	if len(round) > 0 {
		shuffle(round)
		runRound(round)
	}
}
