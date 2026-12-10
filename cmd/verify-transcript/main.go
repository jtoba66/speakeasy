// Command verify-transcript re-verifies a ceremony transcript directory
// from the files alone: the log matches the contribution files, srs.bin
// matches the announced plan, every phase 2 contribution verifies, and,
// once sealed, beacon.json is the announced drand round with a valid
// signature. It then prints each circuit's verifying-key digest, which must
// equal the deployed realm's VKDigest. It also recomputes the announced
// starting states (slow; -start=false skips that); -prove proves with the
// keys. It prints TRANSCRIPT OK and exits 0 only for a finished ceremony:
// a plan, the announced beacon, enough contributions and the right
// starting states. -partial checks an unfinished one without failing.
// Usage: go run ./cmd/verify-transcript [-start=false] [-partial] [-prove] DIR circuit...
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/ceremony"
	"github.com/speakeasy-gno/speakeasy/internal/merkle"
	"github.com/speakeasy-gno/speakeasy/internal/note"
	"github.com/speakeasy-gno/speakeasy/internal/shielded"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "FAIL: "+format+"\n", a...)
	os.Exit(1)
}

func main() {
	prove := flag.Bool("prove", false, "also generate a proof with each sealed key")
	start := flag.Bool("start", true, "recompute the announced starting state of each circuit (slow)")
	partial := flag.Bool("partial", false, "check an unfinished ceremony: report what is missing instead of failing")
	flag.Parse()
	if flag.NArg() < 2 {
		fmt.Fprintln(os.Stderr, "usage: verify-transcript [-start=false] [-partial] [-prove] DIR circuit...")
		os.Exit(2)
	}
	dir, circuits := flag.Arg(0), flag.Args()[1:]
	plan, log, err := ceremony.AuditFiles(dir, circuits)
	if err != nil {
		fail("%v", err)
	}
	fmt.Printf("log: %d contributions, every file matches its logged hash\n", len(log))
	seal := []byte("verification beacon")
	sealed := false
	var missing []string
	if plan == nil {
		missing = append(missing, "no plan was announced")
		fmt.Println("plan: none (a dry run: no closing time or beacon was announced)")
	} else {
		fmt.Printf("plan: announced %s, closes %s, needs %d, drand round %d; srs.bin matches\n",
			plan.Announced.Format(time.RFC3339), plan.ClosesAt.Format(time.RFC3339), plan.MinContributions, plan.Beacon.Round)
		if len(log) < plan.MinContributions {
			fmt.Printf("plan: only %d of the %d required contributions\n", len(log), plan.MinContributions)
			missing = append(missing, "too few contributions")
		}
		b, err := ceremony.VerifyBeaconFile(dir, plan)
		if err != nil {
			fail("beacon: %v", err)
		}
		if b != nil {
			r, _ := ceremony.VerifyDrand(b.Round, b.Signature)
			seal, sealed = r, true
			fmt.Printf("beacon: drand round %d is the announced one and its signature verifies\n", b.Round)
		} else {
			fmt.Println("beacon: not sealed yet (no beacon.json); checking the chain with a stand-in beacon")
			missing = append(missing, "not sealed with the announced beacon")
		}
		if *start {
			for _, c := range circuits {
				h, err := ceremony.StartHash(dir, c)
				if err != nil {
					fail("%s: %v", c, err)
				}
				if h != plan.Start[c] {
					fail("%s: the recomputed starting state %s is not the announced %s", c, h, plan.Start[c])
				}
				fmt.Printf("%s: the announced starting state is the right one\n", c)
			}
		} else {
			missing = append(missing, "starting states not recomputed (-start=false)")
		}
	}
	for _, c := range circuits {
		begin := time.Now()
		k, err := ceremony.Seal2(dir, c, seal)
		if err != nil {
			fail("%s: %v", c, err)
		}
		fmt.Printf("%s: every contribution verifies (%d constraints, %s)\n", c, k.CS.GetNbConstraints(), time.Since(begin).Round(time.Second))
		if sealed {
			fmt.Printf("%s: final VK digest %s (compare with the realm's VKDigest(%q))\n", c, zk.VKDigest(k.VK), c)
		}
		if *prove {
			if err := proveWith(c, k); err != nil {
				fail("%s: proving with the sealed key failed: %v", c, err)
			}
			fmt.Printf("%s: a proof with the sealed key verifies\n", c)
		}
	}
	if len(missing) > 0 {
		fmt.Printf("NOT A FINISHED CEREMONY: %s\n", strings.Join(missing, "; "))
		if !*partial {
			os.Exit(1)
		}
		return
	}
	fmt.Println("TRANSCRIPT OK")
}

func proveWith(c string, k *zk.Keys) error {
	tree := merkle.New()
	switch c {
	case zk.Insert:
		n, _ := note.New()
		_, _, _, err := zk.ProveInsert(k, tree, []fr.Element{n.Commitment()}, "g1transcriptcheck")
		return err
	case zk.Withdraw:
		n, _ := note.New()
		tree.Insert(n.Commitment())
		_, _, err := zk.ProveWithdraw(k, tree, n, 0, "g1recipient", "g1relayer", 5, nil)
		return err
	case zk.Transact:
		a, _ := shielded.NewAccount()
		l, _ := shielded.NewLabel()
		n, _ := shielded.NewNote(1_000_000, a.PubKey(), l)
		z, _ := shielded.NewNote(0, a.PubKey(), l)
		to := a.Address()
		_, _, err := zk.ProveTransact(k, tree, nil, [2]shielded.Note{n, z}, [2]shielded.Address{to, to}, shielded.ExtData{Vault: "g1transcriptcheck", ChainID: "check", ExtAmount: 1_000_000}, zk.TransactOpts{DepositLabel: l})
		return err
	}
	return fmt.Errorf("unknown circuit")
}
