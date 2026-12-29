package tunbridge

import (
	"context"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"tailscale.com/types/logger"
)

// mockExitDialer intercepts arbitrary internet destinations and pipes them
// to local in-memory TCP/UDP echo listeners so we can verify gVisor TUN packet
// forwarding without root privileges or external network access.
type mockExitDialer struct {
	tcpAddr string
	udpAddr *net.UDPAddr
}

func (m *mockExitDialer) DialTCP(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", m.tcpAddr)
}

func (m *mockExitDialer) DialUDP(ctx context.Context, ap netip.AddrPort) (tailcat.ConnPacketConn, error) {
	return net.DialUDP("udp", nil, m.udpAddr)
}

// wireChannelEndpoints connects two in-memory gVisor channel endpoints back-to-back
// like a virtual L3 TUN cable between the Android OS stack and our tunbridge.Bridge.
func wireChannelEndpoints(t *testing.T, a, b *channel.Endpoint) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	pump := func(src, dst *channel.Endpoint) {
		for {
			pkt := src.ReadContext(ctx)
			if pkt == nil {
				return
			}
			view := pkt.ToView()
			pkt.DecRef()
			newPkt := stack.NewPacketBuffer(stack.PacketBufferOptions{
				Payload: buffer.MakeWithView(view),
			})
			dst.InjectInbound(header.IPv4ProtocolNumber, newPkt)
			newPkt.DecRef()
		}
	}
	go pump(a, b)
	go pump(b, a)
}

func TestTUNBridgeTCPAndUDP(t *testing.T) {
	// Start local echo servers representing internet targets behind an Exit Node.
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tcpLn.Close() })
	go func() {
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	udpPC, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = udpPC.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			n, addr, err := udpPC.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = udpPC.WriteTo(buf[:n], addr)
		}
	}()

	// Virtual L3 TUN cable between simulated Android OS network stack and Bridge.
	phoneEP := channel.New(256, DefaultMTU, "")
	bridgeEP := channel.New(256, DefaultMTU, "")
	wireChannelEndpoints(t, phoneEP, bridgeEP)

	dialer := &mockExitDialer{
		tcpAddr: tcpLn.Addr().String(),
		udpAddr: udpPC.LocalAddr().(*net.UDPAddr),
	}
	br, err := NewFromEndpoint(bridgeEP, dialer, Options{
		MTU:  DefaultMTU,
		Logf: logger.Discard,
	})
	if err != nil {
		t.Fatalf("NewFromEndpoint: %v", err)
	}
	t.Cleanup(func() { _ = br.Close() })

	// Create simulated Android OS stack sending packets into phoneEP.
	phoneStack := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	t.Cleanup(func() {
		phoneStack.Close()
		phoneStack.Wait()
	})
	if err := phoneStack.CreateNIC(1, phoneEP); err != nil {
		t.Fatalf("phone CreateNIC: %v", err)
	}
	if err := phoneStack.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddrFrom4([4]byte{10, 0, 0, 2}).WithPrefix(),
	}, stack.AddressProperties{}); err != nil {
		t.Fatalf("phone AddProtocolAddress: %v", err)
	}
	phoneStack.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: 1},
	})

	// 1. Test TCP through virtual TUN -> Bridge -> ExitDialer
	dstTCP := tcpip.FullAddress{
		NIC:  1,
		Addr: tcpip.AddrFrom4([4]byte{198, 51, 100, 10}),
		Port: 443,
	}
	tcpConn, err := gonet.DialTCP(phoneStack, dstTCP, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("phone DialTCP: %v", err)
	}
	defer tcpConn.Close()
	_ = tcpConn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := tcpConn.Write([]byte("hello-tun-tcp")); err != nil {
		t.Fatalf("tcp write: %v", err)
	}
	gotTCP := make([]byte, len("hello-tun-tcp"))
	if _, err := io.ReadFull(tcpConn, gotTCP); err != nil {
		t.Fatalf("tcp read: %v", err)
	}
	if string(gotTCP) != "hello-tun-tcp" {
		t.Fatalf("got %q, want hello-tun-tcp", string(gotTCP))
	}

	// 2. Test UDP (e.g. DNS) through virtual TUN -> Bridge -> ExitDialer
	dstUDP := tcpip.FullAddress{
		NIC:  1,
		Addr: tcpip.AddrFrom4([4]byte{1, 1, 1, 1}),
		Port: 53,
	}
	udpConn, err := gonet.DialUDP(phoneStack, nil, &dstUDP, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("phone DialUDP: %v", err)
	}
	defer udpConn.Close()
	_ = udpConn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := udpConn.Write([]byte("hello-tun-udp")); err != nil {
		t.Fatalf("udp write: %v", err)
	}
	gotUDP := make([]byte, 64)
	n, err := udpConn.Read(gotUDP)
	if err != nil {
		t.Fatalf("udp read: %v", err)
	}
	if string(gotUDP[:n]) != "hello-tun-udp" {
		t.Fatalf("got %q, want hello-tun-udp", string(gotUDP[:n]))
	}
}

func TestProxyUDPUnidirectionalStreamAndIdleClose(t *testing.T) {
	localA, localB := net.Pipe()
	remoteA, remoteB := net.Pipe()
	defer localA.Close()
	defer localB.Close()
	defer remoteA.Close()
	defer remoteB.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const idle = 120 * time.Millisecond
	proxyDone := make(chan struct{})
	go func() {
		defer close(proxyDone)
		proxyUDPWithIdleTimeout(ctx, localB, remoteA, idle)
	}()

	// Drain one-way packets arriving at remoteB without ever replying.
	received := make(chan string, 16)
	go func() {
		buf := make([]byte, 64)
		for {
			n, err := remoteB.Read(buf)
			if err != nil {
				return
			}
			received <- string(buf[:n])
		}
	}()

	// Send 6 packets spaced 45ms apart (270ms > 2*idle) in only ONE direction.
	for i := 0; i < 6; i++ {
		_ = localA.SetWriteDeadline(time.Now().Add(time.Second))
		if _, err := localA.Write([]byte("ping")); err != nil {
			t.Fatalf("unidirectional write %d failed prematurely: %v", i, err)
		}
		select {
		case got := <-received:
			if got != "ping" {
				t.Fatalf("got %q, want ping", got)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for unidirectional packet %d", i)
		}
		time.Sleep(45 * time.Millisecond)
	}

	// Verify proxy is still running right after activity.
	select {
	case <-proxyDone:
		t.Fatal("proxy closed prematurely while unidirectional stream was active")
	default:
	}

	// Stop sending and verify the idle timeout closes the proxy promptly.
	select {
	case <-proxyDone:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("proxy did not close after both directions went idle")
	}
}

type closeWriteRemoteConn struct {
	net.Conn
	closed chan struct{}
}

func (c *closeWriteRemoteConn) CloseWrite() error {
	// Intentionally leave the read direction open (simulating a remote server
	// that never replies with FIN after half-close).
	return nil
}

func (c *closeWriteRemoteConn) Close() error {
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return c.Conn.Close()
}

type hangingTCPDialer struct {
	remoteConn net.Conn
}

func (d *hangingTCPDialer) DialTCP(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
	return d.remoteConn, nil
}

func (d *hangingTCPDialer) DialUDP(ctx context.Context, ap netip.AddrPort) (tailcat.ConnPacketConn, error) {
	return nil, io.EOF
}

func TestTUNBridgeCloseTerminatesRemoteTCPConnWithoutFIN(t *testing.T) {
	phoneEP := channel.New(256, DefaultMTU, "")
	bridgeEP := channel.New(256, DefaultMTU, "")
	wireChannelEndpoints(t, phoneEP, bridgeEP)

	remoteA, remoteB := net.Pipe()
	defer remoteB.Close()
	remoteClosed := make(chan struct{})
	trackedRemote := &closeWriteRemoteConn{Conn: remoteA, closed: remoteClosed}

	br, err := NewFromEndpoint(bridgeEP, &hangingTCPDialer{remoteConn: trackedRemote}, Options{
		MTU:  DefaultMTU,
		Logf: logger.Discard,
	})
	if err != nil {
		t.Fatalf("NewFromEndpoint: %v", err)
	}

	phoneStack := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol},
	})
	t.Cleanup(func() {
		phoneStack.Close()
		phoneStack.Wait()
	})
	if err := phoneStack.CreateNIC(1, phoneEP); err != nil {
		t.Fatal(err)
	}
	if err := phoneStack.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddrFrom4([4]byte{10, 0, 0, 2}).WithPrefix(),
	}, stack.AddressProperties{}); err != nil {
		t.Fatal(err)
	}
	phoneStack.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: 1},
	})

	dstTCP := tcpip.FullAddress{
		NIC:  1,
		Addr: tcpip.AddrFrom4([4]byte{198, 51, 100, 11}),
		Port: 443,
	}
	tcpConn, err := gonet.DialTCP(phoneStack, dstTCP, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("phone DialTCP: %v", err)
	}
	defer tcpConn.Close()

	// Verify data reaches remoteB so ProxyConns is actively running.
	received := make(chan string, 1)
	go func() {
		buf := make([]byte, 16)
		n, err := remoteB.Read(buf)
		if err == nil {
			received <- string(buf[:n])
		}
	}()
	if _, err := tcpConn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-received:
		if got != "ping" {
			t.Fatalf("got %q, want ping", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TCP payload through Bridge")
	}

	// Closing Bridge must close remoteConn promptly even though remoteB never sends FIN.
	if err := br.Close(); err != nil {
		t.Fatalf("Bridge.Close: %v", err)
	}
	select {
	case <-remoteClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("Bridge.Close did not close remote TCP connection")
	}
}
