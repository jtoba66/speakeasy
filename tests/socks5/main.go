// Command socks5 is a logging SOCKS5 proxy standing in for Tor in the CLI
// end-to-end test: it prints its address, then one line per destination.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/speakeasy-gno/speakeasy/internal/tor/sockstest"
)

func main() {
	out := flag.String("log", "", "file that receives one destination per line")
	flag.Parse()
	p, err := sockstest.Start()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(p.Addr)
	n := 0
	for range time.Tick(100 * time.Millisecond) {
		seen := p.Seen()
		if len(seen) == n {
			continue
		}
		f, err := os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for _, d := range seen[n:] {
			fmt.Fprintln(f, d)
		}
		f.Close()
		n = len(seen)
	}
}
