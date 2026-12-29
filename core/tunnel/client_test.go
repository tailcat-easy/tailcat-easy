package tunnel

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"tailscale.com/types/key"
)

func TestValidateLoopbackListenAddr(t *testing.T) {
	valid := []string{
		"127.0.0.1:1080",
		"127.0.0.1:0",
		"127.0.1.1:8080",
		"[::1]:1080",
		"localhost:1080",
		"LOCALHOST:0",
	}
	for _, addr := range valid {
		if err := ValidateLoopbackListenAddr(addr); err != nil {
			t.Errorf("ValidateLoopbackListenAddr(%q) unexpected error: %v", addr, err)
		}
	}

	invalid := []string{
		"",
		":1080",
		"0.0.0.0:1080",
		"[::]:1080",
		"192.168.1.5:1080",
		"10.0.0.2:1080",
		"example.com:1080",
		"127.0.0.1",
		"127.0.0.1:",
	}
	for _, addr := range invalid {
		if err := ValidateLoopbackListenAddr(addr); err == nil {
			t.Errorf("ValidateLoopbackListenAddr(%q) expected error, got nil", addr)
		}
	}
}

func TestExtractMagicPeerHost(t *testing.T) {
	valid := []struct {
		host string
		want string
	}{
		{"home.easy", "home"},
		{"my-pc.easy", "my-pc"},
		{"server.tailcat", "server"},
		{"nas01.tailcat", "nas01"},
	}
	for _, tc := range valid {
		got, ok := extractMagicPeerHost(tc.host)
		if !ok || got != tc.want {
			t.Errorf("extractMagicPeerHost(%q) = (%q, %v), want (%q, true)", tc.host, got, ok, tc.want)
		}
	}

	invalid := []string{
		"",
		".easy",
		".tailcat",
		"sub.home.easy",
		"a.b.tailcat",
		"example.com",
		"easy",
	}
	for _, host := range invalid {
		if got, ok := extractMagicPeerHost(host); ok {
			t.Errorf("extractMagicPeerHost(%q) = (%q, true), want (_, false)", host, got)
		}
	}
}

func newTestPeer(t *testing.T, name, tailcatAddr string, enabled bool) store.Peer {
	t.Helper()
	pub, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	pol := store.DefaultPeerPolicy()
	pol.Enabled = enabled
	return store.Peer{
		Name:          name,
		Platform:      "linux",
		NodePublicKey: string(pub),
		TailcatAddr:   tailcatAddr,
		Policy:        pol,
	}
}

func TestClientManagerLifecycleAndCaching(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Build two valid offline Tailcat addresses to simulate re-pairing address updates.
	addr1, err := EnsurePersistentAddr(context.Background(), st, ServerOptions{Region: testDERPRegion()})
	if err != nil {
		t.Fatal(err)
	}
	st2, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	addr2, err := EnsurePersistentAddr(context.Background(), st2, ServerOptions{Region: testDERPRegion()})
	if err != nil {
		t.Fatal(err)
	}

	mgr := NewClientManager(st, ClientOptions{Logf: func(string, ...any) {}})
	defer mgr.Close()

	// Unknown peer error.
	if _, _, err := mgr.ClientForPeer("missing"); err == nil {
		t.Fatal("expected error for unknown peer")
	}

	// Disabled peer error.
	disabled := newTestPeer(t, "disabled-box", string(addr1), false)
	if _, err := st.UpsertPeer(disabled); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.ClientForPeer("disabled-box"); err == nil {
		t.Fatal("expected error for disabled peer")
	}

	// Client-only peer (no TailcatAddr) error.
	clientOnly := newTestPeer(t, "laptop-client", "", true)
	if _, err := st.UpsertPeer(clientOnly); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.ClientForPeer("laptop-client"); err == nil {
		t.Fatal("expected error for peer without TailcatAddr")
	}

	// Valid peer caches and reuses the same *tailcat.Client pointer.
	peer := newTestPeer(t, "home-pc", string(addr1), true)
	if _, err := st.UpsertPeer(peer); err != nil {
		t.Fatal(err)
	}
	cl1, p1, err := mgr.ClientForPeer("home-pc")
	if err != nil {
		t.Fatalf("ClientForPeer(home-pc): %v", err)
	}
	if p1.Name != "home-pc" || cl1 == nil {
		t.Fatalf("unexpected client/peer: cl=%v peer=%+v", cl1, p1)
	}
	cl2, _, err := mgr.ClientForPeer("home-pc")
	if err != nil {
		t.Fatalf("second ClientForPeer: %v", err)
	}
	if cl1 != cl2 {
		t.Fatal("expected cached *tailcat.Client to be reused when address is unchanged")
	}

	// ControlClient succeeds for a valid peer.
	cc, cp, err := mgr.ControlClient("home-pc")
	if err != nil || cc == nil || cp.Name != "home-pc" {
		t.Fatalf("ControlClient(home-pc): cc=%v peer=%v err=%v", cc, cp, err)
	}
	if _, _, err := mgr.ControlClient("missing"); err == nil {
		t.Fatal("expected error for ControlClient(missing)")
	}

	// Updating the peer's TailcatAddr must replace the stale cached client.
	peer.TailcatAddr = string(addr2)
	if _, err := st.UpsertPeer(peer); err != nil {
		t.Fatal(err)
	}
	cl3, _, err := mgr.ClientForPeer("home-pc")
	if err != nil {
		t.Fatalf("ClientForPeer after addr update: %v", err)
	}
	if cl3 == cl1 {
		t.Fatal("expected stale cached *tailcat.Client to be replaced when TailcatAddr changes")
	}

	// ClosePeer removes the cached client so next lookup creates a fresh one.
	mgr.ClosePeer(peer.NodePublicKey)
	cl4, _, err := mgr.ClientForPeer("home-pc")
	if err != nil {
		t.Fatalf("ClientForPeer after ClosePeer: %v", err)
	}
	if cl4 == cl3 {
		t.Fatal("expected new *tailcat.Client after ClosePeer")
	}

	if err := mgr.Close(); err != nil {
		t.Fatalf("ClientManager.Close: %v", err)
	}
}

func TestClientManagerValidationErrors(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	addr, err := EnsurePersistentAddr(context.Background(), st, ServerOptions{Region: testDERPRegion()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertPeer(newTestPeer(t, "srv", string(addr), true)); err != nil {
		t.Fatal(err)
	}

	mgr := NewClientManager(st, ClientOptions{Logf: func(string, ...any) {}})
	defer mgr.Close()

	ctx := context.Background()

	if _, err := mgr.ForwardTCP(ctx, "srv", "127.0.0.1:0", 0); err == nil {
		t.Fatal("expected error for remotePort=0")
	}
	if _, err := mgr.ForwardTCP(ctx, "unknown", "127.0.0.1:0", 80); err == nil {
		t.Fatal("expected error for unknown peer in ForwardTCP")
	}
	if _, err := mgr.ForwardTCP(ctx, "srv", "0.0.0.0:8080", 80); err == nil {
		t.Fatal("expected error for non-loopback localAddr in ForwardTCP")
	}

	if _, err := mgr.ForwardTCPTarget(ctx, "srv", "127.0.0.1:0", netip.AddrPort{}); err == nil {
		t.Fatal("expected error for invalid target in ForwardTCPTarget")
	}
	if _, err := mgr.ForwardTCPTarget(ctx, "srv", "127.0.0.1:0", netip.MustParseAddrPort("1.1.1.1:0")); err == nil {
		t.Fatal("expected error for port 0 target in ForwardTCPTarget")
	}
	if _, err := mgr.ForwardTCPTarget(ctx, "unknown", "127.0.0.1:0", netip.MustParseAddrPort("1.1.1.1:80")); err == nil {
		t.Fatal("expected error for unknown peer in ForwardTCPTarget")
	}

	if _, err := mgr.StartSOCKS5(ctx, SOCKS5Options{ListenAddr: "0.0.0.0:1080"}); err == nil {
		t.Fatal("expected error for non-loopback SOCKS5 listen address")
	}
	if _, err := mgr.StartSOCKS5(ctx, SOCKS5Options{ListenAddr: "127.0.0.1:0", ExitPeer: "unknown"}); err == nil {
		t.Fatal("expected error for unknown ExitPeer in StartSOCKS5")
	}

	// dialSOCKS validation error branches.
	if _, err := mgr.dialSOCKS(ctx, "tcp", "not-host-port", SOCKS5Options{}); err == nil {
		t.Fatal("expected error for malformed addr in dialSOCKS")
	}
	if _, err := mgr.dialSOCKS(ctx, "tcp", "example.com:0", SOCKS5Options{}); err == nil {
		t.Fatal("expected error for port 0 in dialSOCKS")
	}
	if _, err := mgr.dialSOCKS(ctx, "tcp", "server.tailcat:80", SOCKS5Options{}); err == nil {
		t.Fatal("expected error for server.tailcat without ExitPeer")
	}
	if _, err := mgr.dialSOCKS(ctx, "tcp", "unknown.easy:80", SOCKS5Options{}); err == nil {
		t.Fatal("expected error for unknown magic peer in dialSOCKS")
	}
	if _, err := mgr.dialSOCKS(ctx, "tcp", "1.1.1.1:80", SOCKS5Options{}); err == nil {
		t.Fatal("expected error for non-magic destination without ExitPeer")
	}
	if _, err := mgr.resolveHost(ctx, "example.com", "", SOCKS5Options{RemoteDNS: true, RemoteDNSServer: "bad-dns"}); err == nil {
		t.Fatal("expected error for invalid RemoteDNSServer")
	}
}

func startTCPEchoServer(t *testing.T) (net.Listener, *net.TCPAddr) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()
	return ln, ln.Addr().(*net.TCPAddr)
}

func TestForwardHandleCloseTerminatesActiveConns(t *testing.T) {
	_, echoAddr := startTCPEchoServer(t)

	mgr := &ClientManager{logf: func(string, ...any) {}}
	h, err := mgr.startForward(context.Background(), "peer-a", "", "echo", func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", echoAddr.String())
	})
	if err != nil {
		t.Fatalf("startForward: %v", err)
	}
	defer h.Close()

	conn, err := net.DialTimeout("tcp", h.LocalAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial forwarder: %v", err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("echo read got %q err=%v", string(buf), err)
	}

	if err := h.Close(); err != nil {
		t.Fatalf("ForwardHandle.Close: %v", err)
	}
	h.Wait()

	// Active connection must be closed promptly once ForwardHandle closes.
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	var one [1]byte
	if _, err := conn.Read(one[:]); err == nil {
		t.Fatal("expected active forwarded connection to close after ForwardHandle.Close()")
	}
}

func TestForwardHandleContextCancelStopsListener(t *testing.T) {
	_, echoAddr := startTCPEchoServer(t)

	ctx, cancel := context.WithCancel(context.Background())
	mgr := &ClientManager{logf: func(string, ...any) {}}
	h, err := mgr.startForward(ctx, "peer-a", "127.0.0.1:0", "echo", func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", echoAddr.String())
	})
	if err != nil {
		t.Fatalf("startForward: %v", err)
	}

	cancel()
	h.Wait()

	if _, err := net.DialTimeout("tcp", h.LocalAddr, 200*time.Millisecond); err == nil {
		t.Fatal("expected listener to stop accepting connections after context cancel")
	}
}

func TestSOCKS5HandleCloseTerminatesActiveConns(t *testing.T) {
	_, echoAddr := startTCPEchoServer(t)

	mgr := &ClientManager{logf: func(string, ...any) {}}
	h, err := mgr.startSOCKS5WithDialer(context.Background(), SOCKS5Options{
		ListenAddr: "127.0.0.1:0",
	}, func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", echoAddr.String())
	})
	if err != nil {
		t.Fatalf("startSOCKS5WithDialer: %v", err)
	}
	defer h.Close()

	conn := connectSOCKS(t, h.ListenAddr, uint16(echoAddr.Port))

	// Verify data flows before Close().
	if _, err := conn.Write([]byte("world")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "world" {
		t.Fatalf("socks5 echo got %q err=%v", string(got), err)
	}

	if err := h.Close(); err != nil {
		t.Fatalf("SOCKS5Handle.Close: %v", err)
	}
	h.Wait()

	// Active SOCKS5 connection must terminate promptly after Close().
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	var one [1]byte
	if _, err := conn.Read(one[:]); err == nil {
		t.Fatal("expected active SOCKS5 connection to close after SOCKS5Handle.Close()")
	}
}

func connectSOCKS(t *testing.T, listenAddr string, port uint16) *net.TCPConn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", listenAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial socks5: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	// SOCKS5 greeting (no auth)
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	greetResp := make([]byte, 2)
	if _, err := io.ReadFull(conn, greetResp); err != nil || greetResp[0] != 0x05 || greetResp[1] != 0x00 {
		t.Fatalf("unexpected SOCKS5 greeting response: %x err=%v", greetResp, err)
	}

	// SOCKS5 CONNECT 127.0.0.1:<echoPort>
	req := []byte{0x05, 0x01, 0x00, 0x01, 127, 0, 0, 1, 0, 0}
	binary.BigEndian.PutUint16(req[8:10], port)
	if _, err := conn.Write(req); err != nil {
		t.Fatal(err)
	}
	connectResp := make([]byte, 10)
	if _, err := io.ReadFull(conn, connectResp); err != nil || connectResp[1] != 0x00 {
		t.Fatalf("unexpected SOCKS5 connect response: %x err=%v", connectResp, err)
	}

	return conn.(*net.TCPConn)
}

// A FIN must reach the other end even while the reverse direction is idle.
// Replies can still be sent until both writers have finished.
func TestSOCKS5HalfClose(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	deadline := time.Now().Add(5 * time.Second)
	if err := listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	mgr := &ClientManager{}
	h, err := mgr.startSOCKS5WithDialer(t.Context(), SOCKS5Options{ListenAddr: "127.0.0.1:0"}, (&net.Dialer{}).DialContext)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	client := connectSOCKS(t, h.ListenAddr, uint16(listener.Addr().(*net.TCPAddr).Port))
	backend, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	for _, conn := range []*net.TCPConn{client, backend} {
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	if err := backend.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	var buf [1]byte
	if _, err := client.Read(buf[:]); err != io.EOF {
		t.Fatalf("expected client EOF, got %v", err)
	}
	if _, err := client.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(backend, buf[:]); err != nil || buf[0] != 'x' {
		t.Fatalf("lost reverse data: %q, %v", buf, err)
	}
	if _, err := backend.Read(buf[:]); err != io.EOF {
		t.Fatalf("expected backend EOF, got %v", err)
	}
}

func TestClientManagerCloseKeepsSlotsInPlace(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	addr, err := EnsurePersistentAddr(context.Background(), st, ServerOptions{Region: testDERPRegion()})
	if err != nil {
		t.Fatal(err)
	}
	peer := newTestPeer(t, "srv-slot", string(addr), true)
	if _, err := st.UpsertPeer(peer); err != nil {
		t.Fatal(err)
	}

	mgr := NewClientManager(st, ClientOptions{Logf: func(string, ...any) {}})
	slotBefore := mgr.slotForKey(peer.NodePublicKey)
	if _, _, err := mgr.ClientForPeer("srv-slot"); err != nil {
		t.Fatalf("ClientForPeer: %v", err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	slotAfter := mgr.slotForKey(peer.NodePublicKey)
	if slotBefore != slotAfter {
		t.Fatal("ClientManager.Close replaced peerSlot pointer, which can orphan concurrent lookups")
	}
	slotAfter.mu.Lock()
	cl := slotAfter.cl
	slotAfter.mu.Unlock()
	if cl != nil {
		t.Fatal("expected slot client to be cleared after Close")
	}
}

func TestReplaceSOCKS5CanonicalSameAddressAndDeadHandle(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewClientManager(st, ClientOptions{Logf: func(string, ...any) {}})
	defer mgr.Close()

	// Pick a free ephemeral port on localhost and release it immediately.
	probe, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Skipf("cannot bind localhost: %v", err)
	}
	_, port, err := net.SplitHostPort(probe.Addr().String())
	_ = probe.Close()
	if err != nil {
		t.Fatal(err)
	}
	localhostAddr := "localhost:" + port

	ctx := context.Background()
	h1, err := mgr.ReplaceSOCKS5(ctx, nil, SOCKS5Options{ListenAddr: localhostAddr}, nil)
	if err != nil {
		t.Fatalf("first ReplaceSOCKS5(%s): %v", localhostAddr, err)
	}
	defer h1.Close()

	// Re-applying with the same non-canonical "localhost:<port>" must reuse h1 without EADDRINUSE.
	h2, err := mgr.ReplaceSOCKS5(ctx, h1, SOCKS5Options{ListenAddr: localhostAddr, RemoteDNS: true}, nil)
	if err != nil {
		t.Fatalf("second ReplaceSOCKS5(%s): %v", localhostAddr, err)
	}
	if h2 != h1 {
		t.Fatal("expected ReplaceSOCKS5 with same localhost address to reuse active handle")
	}

	// Re-applying with the bound canonical address must also reuse h1.
	h3, err := mgr.ReplaceSOCKS5(ctx, h2, SOCKS5Options{ListenAddr: h2.ListenAddr, RemoteDNS: false}, nil)
	if err != nil {
		t.Fatalf("third ReplaceSOCKS5(%s): %v", h2.ListenAddr, err)
	}
	if h3 != h1 {
		t.Fatal("expected ReplaceSOCKS5 with bound canonical address to reuse active handle")
	}

	// Closing h3 makes it dead; ReplaceSOCKS5 must NOT return the dead handle.
	if err := h3.Close(); err != nil {
		t.Fatal(err)
	}
	h3.Wait()

	h4, err := mgr.ReplaceSOCKS5(ctx, h3, SOCKS5Options{ListenAddr: localhostAddr}, nil)
	if err != nil {
		t.Fatalf("ReplaceSOCKS5 after close: %v", err)
	}
	defer h4.Close()
	if h4 == h3 {
		t.Fatal("ReplaceSOCKS5 reused a closed SOCKS5Handle")
	}
	conn, err := net.DialTimeout("tcp", h4.ListenAddr, time.Second)
	if err != nil {
		t.Fatalf("new SOCKS5 listener unreachable: %v", err)
	}
	_ = conn.Close()
}
