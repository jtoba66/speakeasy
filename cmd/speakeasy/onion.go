package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/speakeasy-gno/speakeasy/internal/relay"
	"github.com/speakeasy-gno/speakeasy/internal/tor"
)

// startOnion publishes a Tor onion service and returns its URL as soon as
// tor has created it (so it can be advertised), plus serve, which starts
// answering on the private loopback port only tor connects to. Keys live in
// dir: the same dir keeps the same .onion address across restarts.
func startOnion(dir string) (string, func(http.Handler), error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	serve := func(h http.Handler) {
		go func() {
			if err := relay.NewHTTPServer(h).Serve(l); err != nil {
				log.Fatalf("onion listener: %v", err)
			}
		}()
	}
	t, err := tor.Start(context.Background(), tor.Config{
		DataDir: filepath.Join(dir, "tor-data"),
		Onion:   &tor.Onion{Dir: filepath.Join(dir, "service"), Target: l.Addr().String()},
	})
	if err != nil {
		l.Close()
		return "", nil, fmt.Errorf("onion service: %w", err)
	}
	stopTorOnExit(t)
	u := "http://" + t.OnionHost
	go func() {
		if err := t.WaitBootstrap(10 * time.Minute); err != nil {
			fmt.Fprintf(os.Stderr, "onion service %s not reachable yet: %v\n", u, err)
			return
		}
		fmt.Fprintf(os.Stderr, "onion service %s is reachable over Tor\n", u)
	}()
	return u, serve, nil
}

// stopTorOnExit keeps a server's tor alive for the process lifetime and
// stops it on interrupt.
func stopTorOnExit(t *tor.Tor) {
	netState.tor = t
	stopTorOnSignal()
}
