// Package rendezvousservertest adapts the Wormhole test server for clients
// that disconnect while the server is still sending mailbox notifications.
package rendezvousservertest

import (
	"errors"
	"net"
	"net/http/httptest"
	"syscall"

	upstream "github.com/psanford/wormhole-william/rendezvous/rendezvousservertest"
)

// NewServer runs the upstream handler on a loopback listener that reports
// peer disconnects as net.ErrClosed, which the test server handles gracefully.
func NewServer() *upstream.TestServer {
	s := upstream.NewServer()
	handler := s.Config.Handler
	s.Close()
	s.Server = httptest.NewUnstartedServer(handler)
	s.Listener = listener{s.Listener}
	s.Start()
	return s
}

type listener struct{ net.Listener }

func (l listener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return conn{c}, nil
}

type conn struct{ net.Conn }

func (c conn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err != nil && (errors.Is(err, syscall.EPIPE) || errors.Is(err, reset) || errors.Is(err, aborted)) {
		return n, errors.Join(net.ErrClosed, err)
	}
	return n, err
}
