//go:build !android

package node

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/internal/rendezvousservertest"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/logger"
)

// TestCrossProcessRevokeClosesLiveSessions verifies that revoking a peer from
// a *different process* (simulated by a second Store opened on the same
// config dir, like `tailcat-easy peer revoke` while `serve` runs) tears down
// that peer's already-established proxied connections on the running server.
func TestCrossProcessRevokeClosesLiveSessions(t *testing.T) {
	rs := rendezvousservertest.NewServer()
	t.Cleanup(rs.Close)
	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	region := derpMap.Regions[1]

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Upstream echo service that reports when its connection is closed.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	upstreamClosed := make(chan struct{}, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() {
					_ = conn.Close()
					select {
					case upstreamClosed <- struct{}{}:
					default:
					}
				}()
				buf := make([]byte, 1024)
				for {
					n, err := conn.Read(buf)
					if n > 0 {
						_, _ = conn.Write(buf[:n])
					}
					if err != nil {
						return
					}
				}
			}(c)
		}
	}()
	port := uint16(ln.Addr().(*net.TCPAddr).Port)

	srvDir := t.TempDir()
	stSrv, err := store.Open(srvDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = stSrv.SetIdentityMeta("srv", "linux")
	srv := New(stSrv, Options{RendezvousURL: rs.WebSocketURL(), DERPRegion: region, Logf: t.Logf})
	t.Cleanup(func() { _ = srv.Close() })

	stCli, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = stCli.SetIdentityMeta("cli", "linux")
	cli := New(stCli, Options{RendezvousURL: rs.WebSocketURL(), DERPRegion: region, Logf: t.Logf})
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := srv.StartServer(ctx); err != nil {
		t.Fatal(err)
	}
	pairNodes(t, ctx, srv, PairOptions{}, cli, PairOptions{})

	fwd, err := cli.ForwardTCP(ctx, "srv", "127.0.0.1:0", port)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fwd.Close() })

	conn, err := net.DialTimeout("tcp", fwd.LocalAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := conn.Read(buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo before revoke: %q, %v", buf, err)
	}

	// "Other process" revokes the peer.
	other, err := store.Open(srvDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.RemovePeer("cli"); err != nil {
		t.Fatal(err)
	}

	select {
	case <-upstreamClosed:
	case <-time.After(10 * time.Second):
		t.Fatal("live session was not closed after cross-process revoke")
	}
}
