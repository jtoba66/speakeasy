package relay

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/circuits"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// Inserter is what the inserter loop needs from the chain.
type Inserter interface {
	Pending() ([]fr.Element, error)
	SyncTree() (*merkle.Tree, error)
	Insert(newRoot fr.Element, proof []byte) (*chain.TxResult, error)
	SignerAddress() (string, error) // who submits: the proof is bound to it
}

// InsertOnce drains up to one batch of the deposit queue into the tree.
// It returns how many leaves it inserted (0 when the queue was empty) and
// the transaction, if any.
func InsertOnce(c Inserter, keys *zk.Keys) (int, *chain.TxResult, error) {
	queue, err := c.Pending()
	if err != nil || len(queue) == 0 {
		return 0, nil, err
	}
	if len(queue) > circuits.Batch {
		queue = queue[:circuits.Batch]
	}
	t, err := c.SyncTree()
	if err != nil {
		return 0, nil, err
	}
	me, err := c.SignerAddress()
	if err != nil {
		return 0, nil, err
	}
	_, root, proof, err := zk.ProveInsert(keys, t, queue, me)
	if err != nil {
		return 0, nil, err
	}
	// The relayer's one key signs relayed transactions too: serialize so
	// sequence numbers never collide.
	submitMu.Lock()
	res, err := c.Insert(root, proof)
	submitMu.Unlock()
	if err != nil {
		// Another inserter got there first: not an error worth reporting.
		if strings.Contains(err.Error(), "invalid insert proof") || strings.Contains(err.Error(), "nothing to insert") {
			return 0, nil, nil
		}
		return 0, nil, err
	}
	return len(queue), res, nil
}

// RunInserter polls the queue every interval and inserts what it finds,
// until ctx is done. Errors are logged and retried.
func RunInserter(ctx context.Context, c Inserter, keys *zk.Keys, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	realm := "pool"
	if p, ok := c.(interface{ Pool() string }); ok {
		realm = p.Pool()
	}
	for {
		for {
			n, res, err := InsertOnce(c, keys)
			if err != nil {
				log.Printf("inserter: %v", err)
				Stats.Add("speakeasy_relay_insert_errors_total", 1, "realm", realm)
				break
			}
			if n == 0 {
				break
			}
			log.Printf("inserter: inserted %d deposit(s) (tx %s, gas %d)", n, res.Hash, res.GasUsed)
			Stats.Add("speakeasy_relay_inserted_total", float64(n), "realm", realm)
			Stats.Set("speakeasy_relay_last_insert_timestamp", float64(time.Now().Unix()), "realm", realm)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
