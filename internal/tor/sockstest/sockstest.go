// Package sockstest is a minimal SOCKS5 proxy (no auth, CONNECT only) for
// tests: it stands in for Tor and records every destination it was asked
// to reach, so a test can prove traffic went through it.
package sockstest

import (
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"sync"
)

// Proxy is a running test proxy.
type Proxy struct {
	Addr string // host:port to use as socks5://Addr
	l    net.Listener
	mu   sync.Mutex
	seen []string
	// Resolve maps destination hosts (e.g. a fake .onion name) to real
	// addresses, the way Tor resolves onion names itself.
	Resolve map[string]string
}

// Start listens on a free loopback port.
func Start() (*Proxy, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{Addr: l.Addr().String(), l: l, Resolve: map[string]string{}}
	go p.serve()
	return p, nil
}

// Seen lists destinations requested so far, as host:port. Hostnames are
// reported as sent: a name here means the client let the proxy resolve it.
func (p *Proxy) Seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

func (p *Proxy) Close() error { return p.l.Close() }

func (p *Proxy) serve() {
	for {
		c, err := p.l.Accept()
		if err != nil {
			return
		}
		go p.handle(c)
	}
}

func (p *Proxy) handle(c net.Conn) {
	defer c.Close()
	var hdr [2]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil || hdr[0] != 5 {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	c.Write([]byte{5, 0})
	var req [4]byte
	if _, err := io.ReadFull(c, req[:]); err != nil || req[1] != 1 {
		return
	}
	var host string
	switch req[3] {
	case 1:
		b := make([]byte, 4)
		io.ReadFull(c, b)
		host = net.IP(b).String()
	case 4:
		b := make([]byte, 16)
		io.ReadFull(c, b)
		host = net.IP(b).String()
	case 3:
		var n [1]byte
		io.ReadFull(c, n[:])
		b := make([]byte, n[0])
		io.ReadFull(c, b)
		host = string(b)
	default:
		return
	}
	var pb [2]byte
	if _, err := io.ReadFull(c, pb[:]); err != nil {
		return
	}
	dest := net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(pb[:]))))
	p.mu.Lock()
	p.seen = append(p.seen, dest)
	target := dest
	if r, ok := p.Resolve[host]; ok {
		target = r
	}
	p.mu.Unlock()
	up, err := net.Dial("tcp", target)
	if err != nil {
		c.Write([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer up.Close()
	c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	go io.Copy(up, c)
	io.Copy(c, up)
}
