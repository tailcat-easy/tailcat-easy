// Package tunbridge bridges a raw L3 TUN interface (such as an Android
// VpnService file descriptor) into a Tailcat exit-node client using gVisor's
// userspace TCP/IP netstack.
package tunbridge

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/tailcat"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
	"tailscale.com/types/logger"
)

const (
	// DefaultMTU matches Tailcat's 1280-byte IPv6 WireGuard tunnel MTU.
	DefaultMTU uint32 = 1280

	defaultNICID       tcpip.NICID = 1
	tcpReceiveWindow               = 1 << 20 // 1 MiB
	maxInFlightTCP                 = 512
	maxInFlightUDP                 = 512
	defaultUDPTimeout              = 2 * time.Minute
	defaultDialTimeout             = 15 * time.Second
)

var udpBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 64<<10)
		return &b
	},
}

// ExitDialer dials arbitrary TCP and UDP destinations through a remote Tailcat
// exit node (satisfied directly by *tailcat.Client).
type ExitDialer interface {
	DialTCP(ctx context.Context, ap netip.AddrPort) (net.Conn, error)
	DialUDP(ctx context.Context, ap netip.AddrPort) (tailcat.ConnPacketConn, error)
}

// Options configures a TUN-to-Exit-Node bridge.
type Options struct {
	MTU         uint32
	DialTimeout time.Duration
	UDPTimeout  time.Duration
	Logf        logger.Logf
}

// Bridge forwards all TCP and UDP packets arriving on a gVisor LinkEndpoint
// through an ExitDialer.
type Bridge struct {
	stack  *stack.Stack
	dialer ExitDialer
	opts   Options
	logf   logger.Logf

	ctx         context.Context
	cancel      context.CancelFunc
	inFlightUDP atomic.Int32
	mu          sync.Mutex
	closed      bool
}

// NewFromEndpoint attaches a gVisor netstack to linkEP and forwards every
// inbound TCP connection and UDP flow through dialer.
func NewFromEndpoint(linkEP stack.LinkEndpoint, dialer ExitDialer, opts Options) (*Bridge, error) {
	if linkEP == nil {
		return nil, errors.New("link endpoint is required")
	}
	if dialer == nil {
		return nil, errors.New("exit dialer is required")
	}
	if opts.MTU == 0 {
		opts.MTU = DefaultMTU
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = defaultDialTimeout
	}
	if opts.UDPTimeout <= 0 {
		opts.UDPTimeout = defaultUDPTimeout
	}
	logf := opts.Logf
	if logf == nil {
		logf = log.Printf
	}

	s := stack.New(stack.Options{
		NetworkProtocols: []stack.NetworkProtocolFactory{
			ipv4.NewProtocol,
			ipv6.NewProtocol,
		},
		TransportProtocols: []stack.TransportProtocolFactory{
			tcp.NewProtocol,
			udp.NewProtocol,
			icmp.NewProtocol4,
			icmp.NewProtocol6,
		},
	})

	if tcpipErr := s.CreateNIC(defaultNICID, linkEP); tcpipErr != nil {
		s.Close()
		return nil, fmt.Errorf("create netstack NIC: %v", tcpipErr)
	}
	// Promiscuous + spoofing allow the userspace stack to accept and answer
	// packets destined for any internet IP address routed into the TUN device.
	if tcpipErr := s.SetPromiscuousMode(defaultNICID, true); tcpipErr != nil {
		s.Close()
		return nil, fmt.Errorf("enable promiscuous mode: %v", tcpipErr)
	}
	if tcpipErr := s.SetSpoofing(defaultNICID, true); tcpipErr != nil {
		s.Close()
		return nil, fmt.Errorf("enable spoofing mode: %v", tcpipErr)
	}

	s.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: defaultNICID},
		{Destination: header.IPv6EmptySubnet, NIC: defaultNICID},
	})

	ctx, cancel := context.WithCancel(context.Background())
	b := &Bridge{
		stack:  s,
		dialer: dialer,
		opts:   opts,
		logf:   logf,
		ctx:    ctx,
		cancel: cancel,
	}

	tcpFwd := tcp.NewForwarder(s, tcpReceiveWindow, maxInFlightTCP, b.handleTCPRequest)
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpFwd.HandlePacket)

	udpFwd := udp.NewForwarder(s, b.handleUDPRequest)
	s.SetTransportProtocolHandler(udp.ProtocolNumber, udpFwd.HandlePacket)

	return b, nil
}

// Close stops forwarding and tears down the userspace netstack.
func (b *Bridge) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	b.mu.Unlock()

	b.cancel()
	b.stack.Close()
	b.stack.Wait()
	return nil
}

func (b *Bridge) handleTCPRequest(r *tcp.ForwarderRequest) {
	if b.ctx.Err() != nil {
		r.Complete(true)
		return
	}
	id := r.ID()
	dst, ok := addrPortFromID(id)
	if !ok {
		r.Complete(true)
		return
	}

	var wq waiter.Queue
	ep, tcpipErr := r.CreateEndpoint(&wq)
	if tcpipErr != nil {
		r.Complete(true)
		return
	}
	r.Complete(false)

	localConn := gonet.NewTCPConn(&wq, ep)
	go func() {
		dialCtx, cancel := context.WithTimeout(b.ctx, b.opts.DialTimeout)
		remoteConn, err := b.dialer.DialTCP(dialCtx, dst)
		cancel()
		if err != nil {
			b.logf("tunbridge: dial exit tcp %s: %v", dst, err)
			_ = localConn.Close()
			return
		}
		if b.ctx.Err() != nil {
			_ = localConn.Close()
			_ = remoteConn.Close()
			return
		}
		stop := context.AfterFunc(b.ctx, func() {
			_ = localConn.Close()
			_ = remoteConn.Close()
		})
		defer stop()
		tailcat.ProxyConns(localConn, remoteConn)
	}()
}

func (b *Bridge) handleUDPRequest(r *udp.ForwarderRequest) bool {
	if b.ctx.Err() != nil {
		return false
	}
	id := r.ID()
	dst, ok := addrPortFromID(id)
	if !ok {
		return false
	}

	if b.inFlightUDP.Add(1) > maxInFlightUDP {
		b.inFlightUDP.Add(-1)
		return false
	}

	var wq waiter.Queue
	ep, tcpipErr := r.CreateEndpoint(&wq)
	if tcpipErr != nil {
		b.inFlightUDP.Add(-1)
		return false
	}

	localConn := gonet.NewUDPConn(&wq, ep)
	go func() {
		defer b.inFlightUDP.Add(-1)
		dialCtx, cancel := context.WithTimeout(b.ctx, b.opts.DialTimeout)
		remoteConn, err := b.dialer.DialUDP(dialCtx, dst)
		cancel()
		if err != nil {
			b.logf("tunbridge: dial exit udp %s: %v", dst, err)
			_ = localConn.Close()
			return
		}
		proxyUDPWithIdleTimeout(b.ctx, localConn, remoteConn, b.opts.UDPTimeout)
	}()
	return true
}

func proxyUDPWithIdleTimeout(ctx context.Context, local net.Conn, remote net.Conn, idle time.Duration) {
	defer local.Close()
	defer remote.Close()

	var lastActive atomic.Int64
	lastActive.Store(time.Now().UnixNano())

	// Poll read deadlines in shorter slices so an active unidirectional stream
	// refreshes lastActive for both directions without prematurely closing.
	step := idle / 4
	if step < 20*time.Millisecond {
		step = 20 * time.Millisecond
	}
	if step > 5*time.Second {
		step = 5 * time.Second
	}
	if step > idle {
		step = idle
	}

	done := make(chan struct{}, 2)
	copyDir := func(dst, src net.Conn) {
		defer func() { done <- struct{}{} }()
		bp := udpBufPool.Get().(*[]byte)
		defer udpBufPool.Put(bp)
		buf := *bp
		for {
			_ = src.SetReadDeadline(time.Now().Add(step))
			n, err := src.Read(buf)
			if n > 0 {
				lastActive.Store(time.Now().UnixNano())
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				var netErr net.Error
				if errors.As(err, &netErr) && netErr.Timeout() {
					if ctx.Err() != nil {
						return
					}
					if time.Since(time.Unix(0, lastActive.Load())) < idle {
						continue
					}
				}
				return
			}
		}
	}

	go copyDir(remote, local)
	go copyDir(local, remote)

	select {
	case <-ctx.Done():
	case <-done:
	}
}

func addrPortFromID(id stack.TransportEndpointID) (netip.AddrPort, bool) {
	addr, ok := netip.AddrFromSlice(id.LocalAddress.AsSlice())
	if !ok {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(addr.Unmap(), id.LocalPort), true
}
