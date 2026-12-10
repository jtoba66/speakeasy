package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/consensys/gnark/backend/groth16"

	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// devOrigin heads vk.gno files written from single-party keys.
const devOrigin = "Development keys from a single-party setup; replace with ceremony output before real funds."

func cmdSetup(args []string) error {
	fs := newFlags("setup")
	keys := fs.String("keys", "keys/dev", "directory for proving and verifying keys")
	gno := fs.String("gno", "realm/r/speakeasy/pool/vk.gno", "output path for the pool realm's verifying keys")
	vaultGno := fs.String("vault-gno", "realm/r/speakeasy/vault/vk.gno", "output path for the vault realm's verifying keys")
	fs.Parse(args)
	if filepath.Clean(*keys) == ceremonyKeys {
		return fmt.Errorf("setup makes single-party development keys; it never writes to %s", ceremonyKeys)
	}

	fmt.Fprintln(os.Stderr, "WARNING: single-party setup. Development only; whoever ran it can forge proofs.")
	vks := map[string]groth16.VerifyingKey{}
	for _, name := range []string{zk.Insert, zk.Withdraw, zk.Transact} {
		k, err := zk.Setup(name)
		if err != nil {
			return err
		}
		if err := k.Save(*keys, name); err != nil {
			return err
		}
		vks[name] = k.VK
		fmt.Fprintf(os.Stderr, "%s: %d constraints\n", name, k.CS.GetNbConstraints())
	}
	if err := os.WriteFile(*gno, []byte(zk.GnoSource("pool", "speakeasy setup", devOrigin, vks, []string{zk.Insert, zk.Withdraw})), 0o644); err != nil {
		return err
	}
	return os.WriteFile(*vaultGno, []byte(zk.GnoSource("vault", "speakeasy setup", devOrigin, vks, []string{zk.Insert, zk.Transact})), 0o644)
}
