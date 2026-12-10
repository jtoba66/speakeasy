package main

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/asp"
)

const aspUsage = `usage: speakeasy asp <command> [flags]

For association-set providers (Privacy Pools; pools deployed with -asp).

  build     build a set from the deposits (-exclude 3,7 -out set.json);
            for a vault pass -vault: the set is over deposit labels
  publish   publish a set's root and download location (-set set.json -uri URL)

Host the set file at the URI so wallets can fetch it.`

func cmdASP(args []string) error {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, aspUsage)
		os.Exit(2)
	}
	var cf chainFlags
	fs := newFlags("asp " + args[0])
	cf.register(fs)
	cf.server = true // provider command: no Tor for the provider's own traffic
	switch args[0] {
	case "build":
		exclude := fs.String("exclude", "", "comma-separated leaf indices to leave out")
		out := fs.String("out", "set.json", "where to write the set")
		isVault := fs.Bool("vault", false, "-pool is a vault: build the set from its deposit log (labels)")
		fs.Parse(args[1:])
		skip := map[uint64]bool{}
		for _, f := range strings.Split(*exclude, ",") {
			if f = strings.TrimSpace(f); f == "" {
				continue
			}
			i, err := strconv.ParseUint(f, 10, 64)
			if err != nil {
				return fmt.Errorf("bad index %q", f)
			}
			skip[i] = true
		}
		c, err := cf.dial(false)
		if err != nil {
			return err
		}
		var leaves []fr.Element
		var total uint64
		if *isVault {
			deps, err := c.VaultDeposits()
			if err != nil {
				return err
			}
			for i, d := range deps {
				if !skip[uint64(i)] {
					leaves = append(leaves, d.Label)
				}
			}
			total = uint64(len(deps))
		} else {
			t, err := c.SyncTree()
			if err != nil {
				return err
			}
			for i := uint64(0); i < t.NextIndex(); i++ {
				if !skip[i] {
					leaves = append(leaves, t.Leaf(i))
				}
			}
			total = t.NextIndex()
		}
		set, err := asp.Build(leaves)
		if err != nil {
			return err
		}
		if err := set.Save(*out); err != nil {
			return err
		}
		fmt.Printf("set of %d of %d deposits, root %s, written to %s\n", len(leaves), total, set.Root, *out)
		return nil
	case "publish":
		setPath := fs.String("set", "set.json", "set file from asp build")
		uri := fs.String("uri", "", "where wallets download the set (https URL)")
		fs.Parse(args[1:])
		set, err := asp.Load(*setPath)
		if err != nil {
			return err
		}
		if _, err := set.Tree(); err != nil {
			return err
		}
		if *uri == "" {
			return errors.New("-uri is required")
		}
		root, err := parseHex32(set.Root)
		if err != nil {
			return err
		}
		c, err := cf.dial(true)
		if err != nil {
			return err
		}
		res, err := c.Call("PublishAssociation", nil, base64.StdEncoding.EncodeToString(root), *uri)
		if err != nil {
			return err
		}
		fmt.Printf("published association root %s (tx %s, gas %d)\n", set.Root, res.Hash, res.GasUsed)
		return nil
	default:
		fmt.Fprintln(os.Stderr, aspUsage)
		os.Exit(2)
	}
	return nil
}

func parseHex32(h string) ([]byte, error) {
	var e fr.Element
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 32 {
		return nil, fmt.Errorf("bad 32-byte hex %q", h)
	}
	if err := e.SetBytesCanonical(b); err != nil {
		return nil, err
	}
	return b, nil
}
