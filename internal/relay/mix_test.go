package relay

import (
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"sync"
	"testing"
	"time"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
)

// With mixing on, requests wait for a round and every one completes; the
// round's order is shuffled.
func TestMixRounds(t *testing.T) {
	SetMixInterval(100 * time.Millisecond)
	defer SetMixInterval(0)
	var mu sync.Mutex
	var order []int
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < maxPerRound; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := submit("", func() (*chain.TxResult, error) {
				mu.Lock()
				order = append(order, i)
				mu.Unlock()
				return &chain.TxResult{Height: int64(i)}, nil
			})
			if err != nil || res.Height != int64(i) {
				t.Errorf("job %d got %v %v", i, res, err)
			}
		}(i)
		time.Sleep(time.Millisecond)
	}
	wg.Wait()
	if time.Since(start) < 90*time.Millisecond {
		t.Fatal("submissions did not wait for the round")
	}
	if len(order) != maxPerRound {
		t.Fatalf("%d of %d jobs ran", len(order), maxPerRound)
	}
	inOrder := true
	for i, v := range order {
		if v != i {
			inOrder = false
		}
	}
	if inOrder {
		t.Fatal("round ran in arrival order (shuffle missing)")
	}
}

// A panicking submission becomes an error and releases the lock.
func TestMixRecovers(t *testing.T) {
	r := runJob(func() (*chain.TxResult, error) { panic("boom") })
	if r.err == nil {
		t.Fatal("panic not turned into an error")
	}
	if !submitMu.TryLock() {
		t.Fatal("lock left held after a panic")
	}
	submitMu.Unlock()
}

// While a request is in flight, a second one spending the same note is
// refused instead of taking a slot in the round.
func TestReserveRefusesDuplicates(t *testing.T) {
	var a, b fr.Element
	a.SetUint64(1)
	b.SetUint64(2)
	rel, err := reserve(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reserve(b); err == nil {
		t.Fatal("duplicate in-flight nullifier accepted")
	}
	rel()
	rel2, err := reserve(b)
	if err != nil {
		t.Fatal("nullifier not released")
	}
	rel2()
}
