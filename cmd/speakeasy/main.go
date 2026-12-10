// Command speakeasy is the CLI for the shielded pool: deposit, withdraw, run a
// relayer, and the developer tools for keys and test vectors.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/speakeasy-gno/speakeasy/internal/chain"

	"github.com/consensys/gnark/logger"
)

func main() {
	if p := os.Getenv("SPEAKEASY_PROXY"); p != "" {
		if err := chain.UseProxy(p); err != nil {
			fmt.Fprintln(os.Stderr, "speakeasy:", err)
			os.Exit(1)
		}
	}
	logger.Disable()
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "setup":
		err = cmdSetup(os.Args[2:])
	case "testvectors":
		err = cmdTestVectors(os.Args[2:])
	case "status":
		err = cmdStatus(os.Args[2:])
	case "deposit":
		err = cmdDeposit(os.Args[2:])
	case "insert":
		err = cmdInsert(os.Args[2:])
	case "notes":
		err = cmdNotes(os.Args[2:])
	case "withdraw":
		err = cmdWithdraw(os.Args[2:])
	case "deploy":
		err = cmdDeploy(os.Args[2:])
	case "ceremony":
		err = cmdCeremony(os.Args[2:])
	case "vault":
		err = cmdVault(os.Args[2:])
	case "asp":
		err = cmdASP(os.Args[2:])
	case "web":
		err = cmdWeb(os.Args[2:])
	case "address":
		err = cmdAddress(os.Args[2:])
	case "relay":
		err = cmdRelay(os.Args[2:])
	case "call":
		err = cmdCall(os.Args[2:])
	default:
		usage()
	}
	stopTor()
	if err != nil {
		fmt.Fprintln(os.Stderr, "speakeasy:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: speakeasy <command> [flags]\n\ncommands:\n  status       show pool root and deposit count\n  deposit      deposit 1 GNOT notes (-n; -insert to include them yourself)\n  insert       move queued deposits into the tree (relayers do this automatically)\n  notes        list wallet notes\n  withdraw     withdraw a note (-to ADDR [-relayer URL])\n  vault        variable amounts and private transfers (see speakeasy vault)\n  asp          association-set provider tools (Privacy Pools)\n  relay        run a withdrawal relayer\n  address      print the signing key's address\n  web          serve the web app\n  deploy       deploy the pool realm under -pool\n  setup        generate development keys and vk.gno (single party)\n  ceremony     multi-party key generation\n  testvectors  regenerate realm filetests\n  call         call any realm function with the signing key (e.g. a token faucet or Approve)")
	os.Exit(2)
}

// flagSetT names the flag set type for helpers in other files.
type flagSetT = flag.FlagSet

func newFlags(name string) *flag.FlagSet { return flag.NewFlagSet(name, flag.ExitOnError) }
