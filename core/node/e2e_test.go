//go:build !android

package node

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
	"github.com/tailcat-easy/tailcat-easy/internal/rendezvousservertest"
	"github.com/tailscale/tailcat"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/logger"
)

func startTCPEcho(t *testing.T, prefix string) (string, uint16) {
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
				buf := make([]byte, 4096)
				for {
					n, err := conn.Read(buf)
					if n > 0 {
						_, _ = conn.Write([]byte(prefix + string(buf[:n])))
					}
					if err != nil {
						return
					}
				}
			}(c)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return addr.String(), uint16(addr.Port)
}

func startUDPEcho(t *testing.T, prefix string) netip.AddrPort {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			n, raddr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo([]byte(prefix+string(buf[:n])), raddr)
		}
	}()
	return pc.LocalAddr().(*net.UDPAddr).AddrPort()
}

func pairNodes(t *testing.T, ctx context.Context, host *Node, hostOpts PairOptions, joiner *Node, joinOpts PairOptions) (*PairOutcome, *PairOutcome) {
	t.Helper()
	codeCh := make(chan string, 1)
	hostOpts.OnCode = func(code string) {
		codeCh <- code
	}

	type res struct {
		out *PairOutcome
		err error
	}
	hostCh := make(chan res, 1)
	go func() {
		out, err := host.PairHost(ctx, hostOpts)
		hostCh <- res{out, err}
	}()

	var code string
	select {
	case code = <-codeCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for pairing code")
	}

	joinOut, err := joiner.PairJoin(ctx, code, joinOpts)
	if err != nil {
		t.Fatalf("PairJoin(%s) failed: %v", code, err)
	}
	hRes := <-hostCh
	if hRes.err != nil {
		t.Fatalf("PairHost(%s) failed: %v", code, hRes.err)
	}
	return hRes.out, joinOut
}

// dialSOCKS5Connect performs a minimal SOCKS5 CONNECT handshake (no auth) with
// a domain name target (ATYP=0x03) so we test <peer>.easy magic hostnames directly.
func dialSOCKS5Connect(t *testing.T, proxyAddr, host string, port uint16) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", proxyAddr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial socks5 %s: %v", proxyAddr, err)
	}
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))

	// Greeting: version 5, 1 method, no-auth (0x00)
	if _, err := c.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		c.Close()
		t.Fatalf("socks5 greeting write: %v", err)
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(c, resp); err != nil || resp[0] != 0x05 || resp[1] != 0x00 {
		c.Close()
		t.Fatalf("socks5 greeting reply: %v %x", err, resp)
	}

	// Request: VER=5, CMD=1(CONNECT), RSV=0, ATYP=3(DOMAIN)
	req := make([]byte, 0, 7+len(host))
	req = append(req, 0x05, 0x01, 0x00, 0x03, byte(len(host)))
	req = append(req, []byte(host)...)
	portBuf := make([]byte, 2)
	binary.BigEndian.PutUint16(portBuf, port)
	req = append(req, portBuf...)
	if _, err := c.Write(req); err != nil {
		c.Close()
		t.Fatalf("socks5 connect write: %v", err)
	}

	hdr := make([]byte, 4)
	if _, err := io.ReadFull(c, hdr); err != nil {
		c.Close()
		t.Fatalf("socks5 connect reply header: %v", err)
	}
	if hdr[1] != 0x00 {
		c.Close()
		t.Fatalf("socks5 connect rejected with reply code 0x%02x", hdr[1])
	}
	// Drain bound address + port
	switch hdr[3] {
	case 0x01:
		_, _ = io.ReadFull(c, make([]byte, 4+2))
	case 0x04:
		_, _ = io.ReadFull(c, make([]byte, 16+2))
	case 0x03:
		l := make([]byte, 1)
		_, _ = io.ReadFull(c, l)
		_, _ = io.ReadFull(c, make([]byte, int(l[0])+2))
	}
	_ = c.SetDeadline(time.Time{})
	return c
}

func echoRoundTrip(t *testing.T, addr, msg, want string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatalf("write %s: %v", addr, err)
	}
	buf := make([]byte, len(want))
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read %s: %v", addr, err)
	}
	if string(buf) != want {
		t.Fatalf("got %q, want %q", string(buf), want)
	}
}

func TestEndToEndMultiPairingForwardExitNodeAndRevoke(t *testing.T) {
	// 1. In-process Magic Wormhole Rendezvous + Tailscale DERP/STUN servers.
	rs := rendezvousservertest.NewServer()
	t.Cleanup(rs.Close)

	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	region := derpMap.Regions[1]
	if region == nil {
		t.Fatal("missing test DERP region 1")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// 2. Local backend services on Server A (Linux) and Server B (Android).
	linuxEchoAddr, _ := startTCPEcho(t, "linux:")
	_, linuxOpenPort := startTCPEcho(t, "open-all:")
	androidEchoAddr, _ := startTCPEcho(t, "android:")
	exitTCPAddr, exitTCPPort := startTCPEcho(t, "exit-tcp:")
	exitUDPAP := startUDPEcho(t, "exit-udp:")

	// 3. Initialize Server A ("home-linux"), Server B ("pixel-8"), Client C ("laptop").
	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = stA.SetIdentityMeta("home-linux", "linux")
	_ = stA.UpsertService(store.ServiceRule{
		Name:       "ssh-sim",
		ListenPort: 18081,
		Target:     linuxEchoAddr,
		Protocol:   "tcp",
		Enabled:    true,
	})
	nodeA := New(stA, Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          t.Logf,
	})
	t.Cleanup(func() { _ = nodeA.Close() })

	stB, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = stB.SetIdentityMeta("pixel-8", "android")
	_ = stB.UpdateSettings(func(s *store.Settings) { s.EnableExitNode = true })
	_ = stB.UpsertService(store.ServiceRule{
		Name:       "termux-ssh",
		ListenPort: 18022,
		Target:     androidEchoAddr,
		Protocol:   "tcp",
		Enabled:    true,
	})
	nodeB := New(stB, Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          t.Logf,
	})
	// Allow loopback strictly inside this hermetic test so Exit Node can reach local echo servers.
	nodeB.Policy().SetUnsafeAllowLoopback(true)
	t.Cleanup(func() { _ = nodeB.Close() })

	stC, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = stC.SetIdentityMeta("laptop", "linux")
	nodeC := New(stC, Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          t.Logf,
	})
	t.Cleanup(func() { _ = nodeC.Close() })

	// 4. Start Server A and Server B.
	addrA, err := nodeA.StartServer(ctx)
	if err != nil {
		t.Fatalf("start nodeA: %v", err)
	}
	if _, err := nodeB.StartServer(ctx); err != nil {
		t.Fatalf("start nodeB: %v", err)
	}

	// 5. Client C performs MULTI-PAIRING: pairs with BOTH home-linux and pixel-8!
	_, joinA := pairNodes(t, ctx, nodeA, PairOptions{}, nodeC, PairOptions{})
	_, joinB := pairNodes(t, ctx, nodeB, PairOptions{GrantExitNode: true}, nodeC, PairOptions{})

	if joinA.Peer.Name != "home-linux" || joinB.Peer.Name != "pixel-8" {
		t.Fatalf("unexpected paired names: %q, %q", joinA.Peer.Name, joinB.Peer.Name)
	}
	if got := len(nodeC.Store().ListPeers()); got != 2 {
		t.Fatalf("expected laptop to hold 2 paired peers, got %d", got)
	}

	// 6. Verify unpaired rogue client is rejected by Server A's AllowClient allowlist.
	rogue := &tailcat.Client{
		Server: tailcat.Addr(addrA),
		Logf:   logger.Discard,
	}
	t.Cleanup(func() { _ = rogue.Close() })
	rogueCtx, rogueCancel := context.WithTimeout(ctx, 2*time.Second)
	if _, err := rogue.Ping(rogueCtx); err == nil {
		rogueCancel()
		t.Fatal("expected unpaired rogue client to be rejected by allowlist")
	}
	rogueCancel()

	// 7. Simultaneous port forwards from Client C to BOTH paired servers.
	fwdA, err := nodeC.ForwardTCP(ctx, "home-linux", "127.0.0.1:0", 18081)
	if err != nil {
		t.Fatalf("forward home-linux: %v", err)
	}
	defer fwdA.Close()

	fwdB, err := nodeC.ForwardTCP(ctx, "pixel-8", "127.0.0.1:0", 18022)
	if err != nil {
		t.Fatalf("forward pixel-8: %v", err)
	}
	defer fwdB.Close()

	echoRoundTrip(t, fwdA.LocalAddr, "hello-A", "linux:hello-A")
	echoRoundTrip(t, fwdB.LocalAddr, "hello-B", "android:hello-B")

	// 7b. Verify unlisted local port on Server A works out-of-the-box (all ports open by default).
	fwdOpen, err := nodeC.ForwardTCP(ctx, "home-linux", "127.0.0.1:0", linuxOpenPort)
	if err != nil {
		t.Fatalf("forward unlisted port %d on home-linux: %v", linuxOpenPort, err)
	}
	defer fwdOpen.Close()
	echoRoundTrip(t, fwdOpen.LocalAddr, "any-port", "open-all:any-port")

	// 8. Single multi-peer SOCKS5 proxy on Client C reaches BOTH servers by magic name!
	socksH, err := nodeC.StartSOCKS5(ctx, tunnel.SOCKS5Options{
		ListenAddr: "127.0.0.1:0",
		ExitPeer:   "pixel-8",
	})
	if err != nil {
		t.Fatalf("StartSOCKS5: %v", err)
	}
	defer socksH.Close()

	scA := dialSOCKS5Connect(t, socksH.ListenAddr, "home-linux.easy", 18081)
	_ = scA.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = scA.Write([]byte("via-socks-A"))
	bufA := make([]byte, len("linux:via-socks-A"))
	if _, err := io.ReadFull(scA, bufA); err != nil {
		t.Fatalf("socks home-linux.easy read: %v", err)
	}
	scA.Close()
	if string(bufA) != "linux:via-socks-A" {
		t.Fatalf("got %q, want linux:via-socks-A", string(bufA))
	}

	scB := dialSOCKS5Connect(t, socksH.ListenAddr, "pixel-8.easy", 18022)
	_ = scB.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = scB.Write([]byte("via-socks-B"))
	bufB := make([]byte, len("android:via-socks-B"))
	if _, err := io.ReadFull(scB, bufB); err != nil {
		t.Fatalf("socks pixel-8.easy read: %v", err)
	}
	scB.Close()
	if string(bufB) != "android:via-socks-B" {
		t.Fatalf("got %q, want android:via-socks-B", string(bufB))
	}

	// 9. Android Exit Node (TCP + UDP) forwarding through pixel-8!
	exitAP := netip.MustParseAddrPort(exitTCPAddr)
	fwdExit, err := nodeC.ForwardTCPTarget(ctx, "pixel-8", "127.0.0.1:0", exitAP)
	if err != nil {
		t.Fatalf("ForwardTCPTarget via pixel-8 exit node: %v", err)
	}
	defer fwdExit.Close()
	echoRoundTrip(t, fwdExit.LocalAddr, fmt.Sprintf("tcp-%d", exitTCPPort), fmt.Sprintf("exit-tcp:tcp-%d", exitTCPPort))

	clB, _, err := nodeC.Clients().ClientForPeer("pixel-8")
	if err != nil {
		t.Fatalf("ClientForPeer pixel-8: %v", err)
	}
	udpConn, err := clB.DialUDP(ctx, exitUDPAP)
	if err != nil {
		t.Fatalf("DialUDP via pixel-8 exit node: %v", err)
	}
	_ = udpConn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := udpConn.Write([]byte("dns-ping")); err != nil {
		t.Fatalf("udp write: %v", err)
	}
	uBuf := make([]byte, 64)
	n, err := udpConn.Read(uBuf)
	udpConn.Close()
	if err != nil {
		t.Fatalf("udp read: %v", err)
	}
	if string(uBuf[:n]) != "exit-udp:dns-ping" {
		t.Fatalf("udp exit got %q, want exit-udp:dns-ping", string(uBuf[:n]))
	}

	// 10. Dynamically disable Exit Node permission for laptop -> new exit connection fails immediately.
	if _, err := nodeB.Store().UpdatePeerPolicy("laptop", func(p *store.PeerPolicy) {
		p.AllowExitNode = false
	}); err != nil {
		t.Fatal(err)
	}
	deniedConn, err := clB.DialTCP(ctx, exitAP)
	if err == nil {
		_ = deniedConn.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = deniedConn.Write([]byte("should-fail"))
		tmp := make([]byte, 32)
		nRead, rErr := deniedConn.Read(tmp)
		deniedConn.Close()
		if rErr == nil && nRead > 0 {
			t.Fatalf("expected exit-node connection to be denied after policy toggle, got %q", string(tmp[:nRead]))
		}
	}

	// Observe both the protected service and the idle SOCKS client.
	backend, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	if err := backend.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	stream := dialSOCKS5Connect(t, socksH.ListenAddr, "pixel-8.easy", uint16(backend.Addr().(*net.TCPAddr).Port))
	defer stream.Close()
	if _, err := stream.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	service, err := backend.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var probe [1]byte
	if _, err := io.ReadFull(service, probe[:]); err != nil || probe[0] != 'x' {
		t.Fatalf("probe failed: %v", err)
	}
	disabled := false
	if _, err := nodeB.UpdatePeerPolicy("laptop", PeerPolicyPatch{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Read(probe[:]); err == nil || os.IsTimeout(err) {
		t.Fatalf("service still open after suspension: %v", err)
	}

	if err := stream.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Read(probe[:]); err == nil || os.IsTimeout(err) {
		t.Fatalf("idle SOCKS client missed suspension: %v", err)
	}

	// 11. Revoke laptop on pixel-8 -> allowlist drops it immediately.
	if _, err := nodeB.RevokePeer("laptop"); err != nil {
		t.Fatalf("RevokePeer: %v", err)
	}
	if len(nodeB.Store().ListPeers()) != 0 {
		t.Fatalf("expected pixel-8 peer list empty after revoke")
	}
}

func TestForceDERPBlocksDirectUDP(t *testing.T) {
	// Reset global magicsock knobs AFTER all test nodes close (LIFO cleanup).
	t.Cleanup(func() { tunnel.ApplyForceDERP(false) })

	rs := rendezvousservertest.NewServer()
	t.Cleanup(rs.Close)

	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	region := derpMap.Regions[1]
	if region == nil {
		t.Fatal("missing test DERP region 1")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	echoAddr, _ := startTCPEcho(t, "derp-only:")

	stSrv, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Verify opt-in default is false.
	if stSrv.Snapshot().Settings.ForceDERP {
		t.Fatal("expected ForceDERP to be opt-in (false by default)")
	}
	_ = stSrv.SetIdentityMeta("srv-derp", "linux")
	_ = stSrv.UpdateSettings(func(s *store.Settings) { s.ForceDERP = true })
	_ = stSrv.UpsertService(store.ServiceRule{
		Name:       "echo",
		ListenPort: 19090,
		Target:     echoAddr,
		Protocol:   "tcp",
		Enabled:    true,
	})

	srvNode := New(stSrv, Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          t.Logf,
	})
	t.Cleanup(func() { _ = srvNode.Close() })

	stCli, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = stCli.SetIdentityMeta("cli-derp", "windows")
	_ = stCli.UpdateSettings(func(s *store.Settings) { s.ForceDERP = true })
	cliNode := New(stCli, Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          t.Logf,
	})
	t.Cleanup(func() { _ = cliNode.Close() })

	if _, err := srvNode.StartServer(ctx); err != nil {
		t.Fatalf("StartServer with ForceDERP: %v", err)
	}
	pairNodes(t, ctx, srvNode, PairOptions{}, cliNode, PairOptions{})

	fwd, err := cliNode.ForwardTCP(ctx, "srv-derp", "127.0.0.1:0", 19090)
	if err != nil {
		t.Fatalf("ForwardTCP under ForceDERP: %v", err)
	}
	t.Cleanup(func() { _ = fwd.Close() })

	// 1. Traffic must work reliably over DERP.
	echoRoundTrip(t, fwd.LocalAddr, "hello-derp", "derp-only:hello-derp")

	// 2. PingPeer must report NO direct UDP endpoint (strictly relayed via DERP).
	pingInfo, err := cliNode.Clients().PingPeer(ctx, "srv-derp")
	if err != nil {
		t.Fatalf("PingPeer under ForceDERP: %v", err)
	}
	if pingInfo.Direct || pingInfo.Endpoint != "" {
		t.Fatalf("expected DERP-only path (no direct UDP), got direct=%v endpoint=%q relay=%q", pingInfo.Direct, pingInfo.Endpoint, pingInfo.RelayCode)
	}

	// 3. Server status must report ForceDERP=true and connected peer strictly over DERP.
	srvSt := srvNode.Server().Status()
	if !srvSt.ForceDERP {
		t.Fatal("expected ServerStatus.ForceDERP=true")
	}
	if len(srvSt.ConnectedPeers) != 1 {
		t.Fatalf("expected 1 connected peer on server, got %d", len(srvSt.ConnectedPeers))
	}
	if srvSt.ConnectedPeers[0].Direct || srvSt.ConnectedPeers[0].CurAddr != "" {
		t.Fatalf("expected server peer strictly on DERP, got %+v", srvSt.ConnectedPeers[0])
	}
	if srvSt.ConnectedPeers[0].Relay == "" {
		t.Fatalf("expected server peer Relay code to be populated, got %+v", srvSt.ConnectedPeers[0])
	}
}

func TestCustomDERPSingleNodeEndToEnd(t *testing.T) {
	rs := rendezvousservertest.NewServer()
	t.Cleanup(rs.Close)

	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	testNode := derpMap.Regions[1].Nodes[0]
	customAddr := fmt.Sprintf("127.0.0.1:%d", testNode.DERPPort)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, openPort := startTCPEcho(t, "custom-derp:")

	stSrv, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = stSrv.SetIdentityMeta("cn-server", "linux")

	// Notice: NO DERPRegion and NO DERPMapURL override! Purely configured via SetCustomDERP.
	srvNode := New(stSrv, Options{
		RendezvousURL: rs.WebSocketURL(),
		Logf:          t.Logf,
	})
	t.Cleanup(func() { _ = srvNode.Close() })

	if err := srvNode.SetCustomDERP(ctx, customAddr, testNode.STUNPort, true); err != nil {
		t.Fatalf("SetCustomDERP(%s): %v", customAddr, err)
	}

	addr, err := srvNode.StartServer(ctx)
	if err != nil {
		t.Fatalf("StartServer with custom single DERP: %v", err)
	}
	ci, err := tailcat.ParseAddr(tailcat.Addr(addr))
	if err != nil {
		t.Fatalf("ParseAddr: %v", err)
	}
	if len(ci.Region) != 1 || len(ci.Region[0].Nodes) != 1 {
		t.Fatalf("expected 1 embedded custom DERP region/node in server address, got %+v", ci.Region)
	}
	embedded := ci.Region[0].Nodes[0]
	if embedded.HostName != "127.0.0.1" || embedded.DERPPort != testNode.DERPPort || embedded.STUNPort != testNode.STUNPort || !embedded.InsecureForTests {
		t.Fatalf("unexpected embedded custom DERP node: %+v (want host=127.0.0.1 derp=%d stun=%d insecure=true)",
			embedded, testNode.DERPPort, testNode.STUNPort)
	}

	// Client has ZERO DERP configuration — it automatically inherits the custom DERP from pairing.
	stCli, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = stCli.SetIdentityMeta("mobile-client", "android")
	cliNode := New(stCli, Options{
		RendezvousURL: rs.WebSocketURL(),
		Logf:          t.Logf,
	})
	t.Cleanup(func() { _ = cliNode.Close() })

	pairNodes(t, ctx, srvNode, PairOptions{}, cliNode, PairOptions{})

	fwd, err := cliNode.ForwardTCP(ctx, "cn-server", "127.0.0.1:0", openPort)
	if err != nil {
		t.Fatalf("ForwardTCP via custom single DERP: %v", err)
	}
	t.Cleanup(func() { _ = fwd.Close() })

	echoRoundTrip(t, fwd.LocalAddr, "ping-cn", "custom-derp:ping-cn")
}

func TestForwardAutoRecoversAfterServerRestartE2E(t *testing.T) {
	rs := rendezvousservertest.NewServer()
	t.Cleanup(rs.Close)

	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	region := derpMap.Regions[1]
	if region == nil {
		t.Fatal("missing test DERP region 1")
	}

	var soak time.Duration
	if raw := os.Getenv("TAILCAT_TEST_SOAK"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			t.Fatalf("invalid TAILCAT_TEST_SOAK %q", raw)
		}
		soak = d
	}
	ctx, cancel := context.WithTimeout(context.Background(), soak+90*time.Second)
	defer cancel()

	_, openPort := startTCPEcho(t, "restart-echo:")

	srvDir := t.TempDir()
	stSrv1, err := store.Open(srvDir)
	if err != nil {
		t.Fatal(err)
	}
	_ = stSrv1.SetIdentityMeta("restart-srv", "linux")
	srv1 := New(stSrv1, Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          t.Logf,
	})
	t.Cleanup(func() { _ = srv1.Close() })
	if _, err := srv1.StartServer(ctx); err != nil {
		t.Fatalf("StartServer 1: %v", err)
	}

	stCli, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = stCli.SetIdentityMeta("restart-cli", "linux")
	cliNode := New(stCli, Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          t.Logf,
	})
	t.Cleanup(func() { _ = cliNode.Close() })

	pairNodes(t, ctx, srv1, PairOptions{}, cliNode, PairOptions{})

	fwd, err := cliNode.ForwardTCP(ctx, "restart-srv", "127.0.0.1:0", openPort)
	if err != nil {
		t.Fatalf("ForwardTCP: %v", err)
	}
	t.Cleanup(func() { _ = fwd.Close() })

	// 1. Traffic flows before server restart.
	echoRoundTrip(t, fwd.LocalAddr, "before", "restart-echo:before")

	// Reuse one client and forward across all restarts. The normal test runs once.
	until := time.Now().Add(soak)
	for cycle := 1; ; cycle++ {
		if err := srv1.Close(); err != nil {
			t.Fatalf("close before restart %d: %v", cycle, err)
		}
		next, err := store.Open(srvDir)
		if err != nil {
			t.Fatal(err)
		}
		srv1 = New(next, Options{RendezvousURL: rs.WebSocketURL(), DERPRegion: region, Logf: t.Logf})
		if _, err := srv1.StartServer(ctx); err != nil {
			t.Fatalf("restart %d: %v", cycle, err)
		}
		checkRestartEcho(t, fwd.LocalAddr, cycle)
		if !time.Now().Before(until) {
			t.Logf("verified %d restarts", cycle)
			break
		}
		echoRoundTrip(t, fwd.LocalAddr, "steady", "restart-echo:steady")
	}
}

func checkRestartEcho(t *testing.T, addr string, cycle int) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial forwarder after server restart: %v", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(35 * time.Second))
	msg := fmt.Sprintf("after-%d", cycle)
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatalf("write after server restart: %v", err)
	}
	want := "restart-echo:" + msg
	buf := make([]byte, len(want))
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read after server restart (forward failed to auto-recover): %v", err)
	}
	if string(buf) != want {
		t.Fatalf("got %q, want %q", string(buf), want)
	}
}
