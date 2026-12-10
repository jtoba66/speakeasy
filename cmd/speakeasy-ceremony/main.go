// Command speakeasy-ceremony contributes to a Speakeasy setup ceremony
// from a terminal: run it, type a name, keep the window open.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/speakeasy-gno/speakeasy/internal/ceremonytui"
)

// Set at release time with -ldflags "-X main.coordinator=... -X main.version=...".
var (
	coordinator = ""
	version     = "dev"
)

func main() {
	coord := flag.String("coordinator", coordinator, "coordinator URL")
	name := flag.String("name", "", "your name or handle in the public log")
	plain := flag.Bool("plain", false, "plain log lines instead of the live screen")
	yes := flag.Bool("yes", false, "join without asking for confirmation")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: speakeasy-ceremony [flags] [coordinator URL]\n\nContributes to a Speakeasy setup ceremony. Keep the window open until it\nsays your contribution was accepted.\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	if flag.NArg() > 0 {
		*coord = flag.Arg(0)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := ceremonytui.Run(ctx, ceremonytui.Options{Coordinator: *coord, Name: *name, Plain: *plain, Yes: *yes, Version: version})
	if err != nil {
		fmt.Fprintf(os.Stderr, "\n error: %v\n\n", err)
		os.Exit(1)
	}
}
