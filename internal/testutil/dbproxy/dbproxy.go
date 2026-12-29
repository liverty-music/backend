// Package dbproxy provides a proxy in front of the test database that can be
// stopped or cut off, for tests of an unreachable database. The shared test
// server itself cannot be stopped.
package dbproxy

import (
	"io"
	"net"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// Proxy forwards connections to a database port.
type Proxy struct {
	listener net.Listener

	mu      sync.Mutex
	conns   []net.Conn
	stopped bool
	silent  bool
}

// Start starts a Proxy to the target port of this host. It stops when the test
// ends.
func Start(t testing.TB, target int) *Proxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &Proxy{listener: l}
	t.Cleanup(p.Stop)
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", net.JoinHostPort("localhost", strconv.Itoa(target)))
			if err != nil || !p.track(client, server) {
				_ = client.Close()
				continue
			}
			go p.forward(server, client)
			go p.forward(client, server)
		}
	}()
	return p
}

// Port is the port the Proxy listens on.
func (p *Proxy) Port() int {
	addr, _ := p.listener.Addr().(*net.TCPAddr)
	return addr.Port
}

// Stop closes the open connections and refuses new ones, as a stopped database
// does.
func (p *Proxy) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = true
	_ = p.listener.Close()
	for _, c := range p.conns {
		_ = c.Close()
	}
}

// Silence keeps every connection open, accepts new ones and passes nothing on
// in either direction, as a network that drops the packets does.
func (p *Proxy) Silence() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.silent = true
}

func (p *Proxy) track(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return false
	}
	p.conns = append(p.conns, conns...)
	return true
}

// forward copies from src to dst until either ends, dropping what it reads
// while the Proxy is silent.
func (p *Proxy) forward(dst, src net.Conn) {
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		p.mu.Lock()
		silent := p.silent
		p.mu.Unlock()
		if silent {
			if err != nil {
				// The other side is not told that this one closed.
				_, _ = io.Copy(io.Discard, dst)
				return
			}
			continue
		}
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				err = werr
			}
		}
		if err != nil {
			_ = dst.Close()
			return
		}
	}
}
