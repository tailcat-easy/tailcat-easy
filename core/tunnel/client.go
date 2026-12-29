package tunnel

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/control"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailscale/tailcat"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/net/socks5"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
	"tailscale.com/types/nettype"
)

const (
	// defaultDialAttemptTimeout bounds the initial dial attempt before running a
	// health probe / retry so wedged DERP or WireGuard sessions recover quickly.
	defaultDialAttemptTimeout = 12 * time.Second
	// defaultDialRetryTimeout bounds subsequent retry dial attempts.
	defaultDialRetryTimeout = 15 * time.Second
	// defaultDialOverallTimeout bounds the entire dial+recovery sequence for
	// forwarders and SOCKS5 connections.
	defaultDialOverallTimeout = 45 * time.Second
	// defaultProbeTimeout bounds the live DiscoPing liveness probe used to
	// distinguish a transient slow dial from a dead/wedged tunnel client.
	defaultProbeTimeout = 4 * time.Second
	// defaultResetCooldown prevents concurrent or back-to-back dial failures from
	// repeatedly tearing down a freshly created client.
	defaultResetCooldown = 5 * time.Second
	// defaultDiscoPingTimeout bounds each DiscoPing attempt inside PingPeer.
	defaultDiscoPingTimeout = 6 * time.Second
)

// peerClient captures the subset of *tailcat.Client used by ClientManager so
// tunnel recovery logic can be exercised deterministically in unit tests.
type peerClient interface {
	DialTCPPort(ctx context.Context, port uint16) (net.Conn, error)
	DialTCP(ctx context.Context, ap netip.AddrPort) (net.Conn, error)
	DialUDPPort(ctx context.Context, port uint16) (tailcat.ConnPacketConn, error)
	DialUDP(ctx context.Context, ap netip.AddrPort) (tailcat.ConnPacketConn, error)
	Ping(ctx context.Context) (tailcat.PingResult, error)
	DiscoPing(ctx context.Context) (*ipnstate.PingResult, error)
	DERPRegion() *tailcfg.DERPRegion
	Close() error
}

var _ peerClient = (*tailcat.Client)(nil)

// ClientOptions configures the multi-peer ClientManager.
type ClientOptions struct {
	DERPMapURL string
	ForceDERP  bool
	Logf       logger.Logf
}

// PingInfo reports round-trip latency and path details to a paired peer.
type PingInfo struct {
	PeerName    string        `json:"peer_name"`
	DERPLatency time.Duration `json:"derp_latency"`
	Direct      bool          `json:"direct"`
	Endpoint    string        `json:"endpoint,omitempty"`
	RelayCode   string        `json:"relay_code,omitempty"`
	DiscoRTT    time.Duration `json:"disco_rtt,omitempty"`
	DiscoErr    string        `json:"disco_err,omitempty"`
}

type connTracker struct {
	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
}

func (t *connTracker) add(c net.Conn) bool {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		_ = c.Close()
		return false
	}
	if t.conns == nil {
		t.conns = make(map[net.Conn]struct{})
	}
	t.conns[c] = struct{}{}
	t.mu.Unlock()
	return true
}

func (t *connTracker) remove(c net.Conn) {
	t.mu.Lock()
	delete(t.conns, c)
	t.mu.Unlock()
}

func (t *connTracker) closeAll() {
	t.mu.Lock()
	t.closed = true
	all := make([]net.Conn, 0, len(t.conns))
	for c := range t.conns {
		all = append(all, c)
		delete(t.conns, c)
	}
	t.mu.Unlock()
	for _, c := range all {
		_ = c.Close()
	}
}

type trackedConn struct {
	net.Conn
	tracker *connTracker
	once    sync.Once
}

func (c *trackedConn) Close() error {
	c.once.Do(func() {
		c.tracker.remove(c.Conn)
	})
	return c.Conn.Close()
}

// track preserves TCP half-closes so SOCKS can propagate EOF in either
// direction without interrupting a reply flowing in the other direction.
func (t *connTracker) track(c net.Conn) (net.Conn, error) {
	if !t.add(c) {
		return nil, net.ErrClosed
	}
	tracked := &trackedConn{Conn: c, tracker: t}
	if half, ok := c.(nettype.HalfCloser); ok {
		return struct {
			*trackedConn
			nettype.HalfCloser
		}{tracked, half}, nil
	}
	return tracked, nil
}

type trackingListener struct {
	net.Listener
	tracker *connTracker
}

func (l *trackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return l.tracker.track(c)
}

// ForwardHandle represents an active local TCP port forwarder to a paired peer.
type ForwardHandle struct {
	PeerName   string
	LocalAddr  string
	RemoteDesc string

	ln        net.Listener
	cancel    context.CancelFunc
	tracker   connTracker
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// Close stops accepting new local connections and closes all active forwarded
// connections immediately.
func (h *ForwardHandle) Close() error {
	h.closeOnce.Do(func() {
		if h.cancel != nil {
			h.cancel()
		}
		h.closeErr = h.ln.Close()
		h.tracker.closeAll()
	})
	return h.closeErr
}

// Wait blocks until the forwarder accept loop exits.
func (h *ForwardHandle) Wait() {
	<-h.done
}

type peerSlot struct {
	mu             sync.Mutex
	cl             peerClient
	addr           string
	lastResetAt    time.Time
	consecFailures int
}

func (s *peerSlot) markSuccess(cl peerClient) {
	s.mu.Lock()
	if s.cl == cl {
		s.consecFailures = 0
	}
	s.mu.Unlock()
}

func (s *peerSlot) recordFailure(cl peerClient) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cl != cl {
		return 0
	}
	s.consecFailures++
	return s.consecFailures
}

// ClientManager manages simultaneous Tailcat client tunnels to multiple paired
// remote peers, all authenticated with this node's persistent WireGuard key.
type ClientManager struct {
	store *store.Store
	opts  ClientOptions
	logf  logger.Logf

	mu    sync.Mutex
	slots map[string]*peerSlot // keyed by peer NodePublicKey

	// Optional overrides for unit tests.
	dialAttemptTimeout time.Duration
	dialRetryTimeout   time.Duration
	dialOverallTimeout time.Duration
	probeTimeout       time.Duration
	resetCooldown      time.Duration
	discoPingTimeout   time.Duration
	newClient          func(server tailcat.Addr, priv key.NodePrivate, derpURL string) peerClient
}

// NewClientManager creates a ClientManager backed by st.
func NewClientManager(st *store.Store, opts ClientOptions) *ClientManager {
	logf := opts.Logf
	if logf == nil {
		logf = log.Printf
	}
	return &ClientManager{
		store: st,
		opts:  opts,
		logf:  logf,
		slots: make(map[string]*peerSlot),
	}
}

func (m *ClientManager) getLogf() logger.Logf {
	if m.logf != nil {
		return m.logf
	}
	return log.Printf
}

func (m *ClientManager) getDialAttemptTimeout() time.Duration {
	if m.dialAttemptTimeout > 0 {
		return m.dialAttemptTimeout
	}
	return defaultDialAttemptTimeout
}

func (m *ClientManager) getDialRetryTimeout() time.Duration {
	if m.dialRetryTimeout > 0 {
		return m.dialRetryTimeout
	}
	return defaultDialRetryTimeout
}

func (m *ClientManager) getDialOverallTimeout() time.Duration {
	if m.dialOverallTimeout > 0 {
		return m.dialOverallTimeout
	}
	return defaultDialOverallTimeout
}

func (m *ClientManager) getProbeTimeout() time.Duration {
	if m.probeTimeout > 0 {
		return m.probeTimeout
	}
	return defaultProbeTimeout
}

func (m *ClientManager) getResetCooldown() time.Duration {
	if m.resetCooldown > 0 {
		return m.resetCooldown
	}
	return defaultResetCooldown
}

func (m *ClientManager) getDiscoPingTimeout() time.Duration {
	if m.discoPingTimeout > 0 {
		return m.discoPingTimeout
	}
	return defaultDiscoPingTimeout
}

func (m *ClientManager) createClient(server tailcat.Addr, priv key.NodePrivate, derpURL string) peerClient {
	if m.newClient != nil {
		return m.newClient(server, priv, derpURL)
	}
	return &tailcat.Client{
		Server:     server,
		Key:        priv,
		DERPMapURL: derpURL,
		Logf:       logger.Discard,
	}
}

func (m *ClientManager) slotForKey(nodePubKey string) *peerSlot {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.slots == nil {
		m.slots = make(map[string]*peerSlot)
	}
	slot, ok := m.slots[nodePubKey]
	if !ok {
		slot = &peerSlot{}
		m.slots[nodePubKey] = slot
	}
	return slot
}

func (m *ClientManager) peerClientForPeer(nameOrKey string) (peerClient, *peerSlot, *store.Peer, error) {
	_, _ = m.store.ReloadIfChanged()
	peer, err := m.store.FindPeer(nameOrKey)
	if err != nil {
		return nil, nil, nil, err
	}
	if !peer.Policy.Enabled {
		return nil, nil, nil, fmt.Errorf("peer %q is disabled locally", peer.Name)
	}
	if strings.TrimSpace(peer.TailcatAddr) == "" {
		return nil, nil, nil, fmt.Errorf("peer %q does not have a tailcat address (it may be a client-only device)", peer.Name)
	}

	slot := m.slotForKey(peer.NodePublicKey)
	slot.mu.Lock()
	defer slot.mu.Unlock()

	if slot.cl != nil {
		if slot.addr == peer.TailcatAddr {
			return slot.cl, slot, peer, nil
		}
		// Peer's address was refreshed via re-pairing; close the stale client
		// before starting a replacement so both do not contend on DERP.
		_ = slot.cl.Close()
		slot.cl = nil
		slot.addr = ""
		slot.consecFailures = 0
	}

	priv, err := m.store.NodePrivateKey()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load local node key: %w", err)
	}
	snap := m.store.Snapshot()
	applyForceDERPIfUnset(m.opts.ForceDERP || snap.Settings.ForceDERP)

	derpURL := m.opts.DERPMapURL
	if derpURL == "" {
		derpURL = snap.Settings.DERPMapURL
	}

	cl := m.createClient(tailcat.Addr(peer.TailcatAddr), priv, derpURL)
	slot.cl = cl
	slot.addr = peer.TailcatAddr
	slot.consecFailures = 0
	return cl, slot, peer, nil
}

// resetSlotIfCurrent closes failed (if it is still the active client in slot)
// while holding slot.mu so no concurrent dial creates a replacement client on
// DERP before the old client disconnects. It returns true when the caller
// should retry with a freshly created (or already replaced) client.
func (m *ClientManager) resetSlotIfCurrent(peerName string, slot *peerSlot, failed peerClient, reason string) bool {
	slot.mu.Lock()
	defer slot.mu.Unlock()

	if slot.cl != failed {
		// Another goroutine already replaced or closed this stale client.
		return true
	}
	if !slot.lastResetAt.IsZero() && time.Since(slot.lastResetAt) < m.getResetCooldown() {
		return false
	}

	m.getLogf()("tailcat-easy: peer %q tunnel reset (%s); closing stale client before retry", peerName, reason)
	old := slot.cl
	slot.cl = nil
	slot.addr = ""
	slot.consecFailures = 0
	slot.lastResetAt = time.Now()
	if old != nil {
		_ = old.Close()
	}
	return true
}

// isRetryableDialError reports whether err looks like a transient tunnel stall,
// timeout, or transport failure rather than a definitive remote refusal (such as
// a closed service port or policy denial returning TCP RST).
func isRetryableDialError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "connection refused") || strings.Contains(msg, "connection reset") {
		return false
	}
	return true
}

func dialResilient[T any](
	m *ClientManager,
	ctx context.Context,
	nameOrKey string,
	targetDesc string,
	op func(ctx context.Context, cl peerClient) (T, error),
) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}

	resetDone := false
	for attempt := 1; attempt <= 3; attempt++ {
		cl, slot, peer, err := m.peerClientForPeer(nameOrKey)
		if err != nil {
			return zero, err
		}

		base := m.getDialAttemptTimeout()
		if attempt >= 2 {
			base = m.getDialRetryTimeout()
		}
		if dl, ok := ctx.Deadline(); ok {
			rem := time.Until(dl)
			if rem <= 0 {
				return zero, context.DeadlineExceeded
			}
			// Leave room for a probe + retry on attempt 1 when the caller gave a
			// tight deadline (e.g. 20-30s CLI commands).
			if attempt == 1 && !resetDone && rem < base+m.getProbeTimeout()+2*time.Second && rem >= 4*time.Second {
				if half := rem / 2; half < base {
					base = half
				}
			}
			if rem < base {
				base = rem
			}
		}

		attemptCtx, cancel := context.WithTimeout(ctx, base)
		res, err := op(attemptCtx, cl)
		cancel()
		if err == nil {
			slot.markSuccess(cl)
			return res, nil
		}

		// Caller canceled or overall deadline expired; never blame or reset the tunnel.
		if ctx.Err() != nil {
			return zero, err
		}
		// Definitive remote refusal (TCP RST / closed port); tunnel itself is healthy.
		if !isRetryableDialError(err) {
			return zero, err
		}

		consec := slot.recordFailure(cl)
		if attempt == 3 || (attempt == 2 && resetDone) {
			return zero, fmt.Errorf("dial %s via %s failed after %d attempt(s): %w", targetDesc, peer.Name, attempt, err)
		}

		if !resetDone {
			if consec >= 2 {
				if m.resetSlotIfCurrent(peer.Name, slot, cl, fmt.Sprintf("%d consecutive dial failures: %v", consec, err)) {
					resetDone = true
				}
			} else {
				probeLimit := m.getProbeTimeout()
				if dl, ok := ctx.Deadline(); ok {
					if rem := time.Until(dl); rem < probeLimit {
						probeLimit = rem
					}
				}
				if probeLimit <= 0 {
					return zero, fmt.Errorf("dial %s via %s failed: %w", targetDesc, peer.Name, err)
				}
				probeCtx, pCancel := context.WithTimeout(ctx, probeLimit)
				_, probeErr := cl.DiscoPing(probeCtx)
				pCancel()
				if ctx.Err() != nil {
					return zero, ctx.Err()
				}
				if probeErr != nil {
					if m.resetSlotIfCurrent(peer.Name, slot, cl, fmt.Sprintf("dial %v; health probe failed: %v", err, probeErr)) {
						resetDone = true
					}
				} else {
					m.getLogf()("tailcat-easy: dial %s via %s failed (%v), tunnel probe ok; retrying", targetDesc, peer.Name, err)
				}
			}
		}
	}

	return zero, fmt.Errorf("dial %s failed", targetDesc)
}

func (m *ClientManager) dialTCPPort(ctx context.Context, peerKey string, port uint16) (net.Conn, error) {
	return dialResilient(m, ctx, peerKey, fmt.Sprintf("tcp/%d", port), func(dCtx context.Context, cl peerClient) (net.Conn, error) {
		return cl.DialTCPPort(dCtx, port)
	})
}

func (m *ClientManager) dialTCP(ctx context.Context, peerKey string, target netip.AddrPort) (net.Conn, error) {
	return dialResilient(m, ctx, peerKey, "tcp/"+target.String(), func(dCtx context.Context, cl peerClient) (net.Conn, error) {
		return cl.DialTCP(dCtx, target)
	})
}

func (m *ClientManager) dialUDPPort(ctx context.Context, peerKey string, port uint16) (tailcat.ConnPacketConn, error) {
	return dialResilient(m, ctx, peerKey, fmt.Sprintf("udp/%d", port), func(dCtx context.Context, cl peerClient) (tailcat.ConnPacketConn, error) {
		return cl.DialUDPPort(dCtx, port)
	})
}

func (m *ClientManager) dialUDP(ctx context.Context, peerKey string, target netip.AddrPort) (tailcat.ConnPacketConn, error) {
	return dialResilient(m, ctx, peerKey, "udp/"+target.String(), func(dCtx context.Context, cl peerClient) (tailcat.ConnPacketConn, error) {
		return cl.DialUDP(dCtx, target)
	})
}

// DialTCP opens a resilient TCP connection to target through peerNameOrKey's
// exit node, automatically recovering from stale or reset client tunnels.
func (m *ClientManager) DialTCP(ctx context.Context, peerNameOrKey string, target netip.AddrPort) (net.Conn, error) {
	return m.dialTCP(ctx, peerNameOrKey, target)
}

// DialUDP opens a resilient UDP packet connection to target through
// peerNameOrKey's exit node, automatically recovering from stale or reset client tunnels.
func (m *ClientManager) DialUDP(ctx context.Context, peerNameOrKey string, target netip.AddrPort) (tailcat.ConnPacketConn, error) {
	return m.dialUDP(ctx, peerNameOrKey, target)
}

// ClientForPeer resolves a paired peer by name or public key and returns a
// reusable Tailcat client configured with this node's persistent identity.
func (m *ClientManager) ClientForPeer(nameOrKey string) (*tailcat.Client, *store.Peer, error) {
	cl, _, peer, err := m.peerClientForPeer(nameOrKey)
	if err != nil {
		return nil, nil, err
	}
	tc, _ := cl.(*tailcat.Client)
	return tc, peer, nil
}

func isNumericOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func resolveRelayLabel(reg *tailcfg.DERPRegion, dp *ipnstate.PingResult) string {
	if dp != nil && dp.DERPRegionCode != "" && !isNumericOnly(dp.DERPRegionCode) {
		return dp.DERPRegionCode
	}
	if reg != nil {
		if reg.RegionCode != "" && !isNumericOnly(reg.RegionCode) {
			return reg.RegionCode
		}
		for _, n := range reg.Nodes {
			if n != nil && strings.TrimSpace(n.HostName) != "" {
				return strings.TrimSpace(n.HostName)
			}
		}
	}
	if dp != nil {
		if dp.DERPRegionCode != "" {
			return dp.DERPRegionCode
		}
		if dp.DERPRegionID > 0 {
			return strconv.Itoa(int(dp.DERPRegionID))
		}
	}
	if reg != nil && reg.RegionID > 0 {
		return strconv.Itoa(int(reg.RegionID))
	}
	return ""
}

func (m *ClientManager) discoProbeOnce(ctx context.Context, cl peerClient) (*ipnstate.PingResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limit := m.getProbeTimeout()
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		if rem <= 0 {
			return nil, context.DeadlineExceeded
		}
		// Leave at least half the remaining caller budget for reset + fresh Ping/DiscoPing.
		if half := rem / 2; half < limit {
			limit = half
		}
	}
	pCtx, cancel := context.WithTimeout(ctx, limit)
	dp, err := cl.DiscoPing(pCtx)
	cancel()
	if err != nil {
		return nil, err
	}
	if dp == nil {
		return nil, errors.New("empty disco ping response")
	}
	return dp, nil
}

func (m *ClientManager) discoPingWithRetry(ctx context.Context, cl peerClient) (*ipnstate.PingResult, error) {
	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, err
		}
		limit := m.getDiscoPingTimeout()
		if dl, ok := ctx.Deadline(); ok {
			rem := time.Until(dl)
			if rem <= 0 {
				if lastErr != nil {
					return nil, lastErr
				}
				return nil, context.DeadlineExceeded
			}
			if attempt == 1 && rem < limit*2 && rem >= 2*time.Second {
				limit = rem / 2
			}
			if rem < limit {
				limit = rem
			}
		}
		pCtx, cancel := context.WithTimeout(ctx, limit)
		dp, err := cl.DiscoPing(pCtx)
		cancel()
		if err == nil && dp != nil {
			return dp, nil
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = errors.New("empty disco ping response")
		}
	}
	return nil, lastErr
}

// PingPeer tests connectivity to a paired peer and checks whether a direct
// peer-to-peer UDP path was negotiated.
func (m *ClientManager) PingPeer(ctx context.Context, nameOrKey string) (*PingInfo, error) {
	cl, slot, peer, err := m.peerClientForPeer(nameOrKey)
	if err != nil {
		return nil, err
	}

	pr, err := cl.Ping(ctx)
	if err != nil {
		if ctx.Err() == nil && m.resetSlotIfCurrent(peer.Name, slot, cl, fmt.Sprintf("ping failed: %v", err)) {
			cl, slot, peer, err = m.peerClientForPeer(peer.NodePublicKey)
			if err != nil {
				return nil, err
			}
			pr, err = cl.Ping(ctx)
		}
		if err != nil {
			return nil, fmt.Errorf("ping %s: %w", peer.Name, err)
		}
	}

	var (
		dp       *ipnstate.PingResult
		discoErr error
	)
	if pr.Latency < time.Millisecond {
		// On a reused cached client, Ping may return in sub-millisecond time
		// without a fresh round-trip. Run a single bounded probe first so a
		// dead cached client leaves enough caller budget for reset + fresh Ping.
		dp, discoErr = m.discoProbeOnce(ctx, cl)
		if discoErr != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("ping %s: %w", peer.Name, ctx.Err())
			}
			if !m.resetSlotIfCurrent(peer.Name, slot, cl, fmt.Sprintf("cached ping disco failed: %v", discoErr)) {
				return nil, fmt.Errorf("ping %s: %w", peer.Name, discoErr)
			}
			freshCl, freshSlot, freshPeer, fErr := m.peerClientForPeer(peer.NodePublicKey)
			if fErr != nil {
				return nil, fErr
			}
			cl, slot, peer = freshCl, freshSlot, freshPeer
			freshPR, pErr := cl.Ping(ctx)
			if pErr != nil {
				return nil, fmt.Errorf("ping %s: %w", peer.Name, pErr)
			}
			pr = freshPR
			dp, discoErr = m.discoPingWithRetry(ctx, cl)
		}
	} else {
		dp, discoErr = m.discoPingWithRetry(ctx, cl)
	}

	info := &PingInfo{
		PeerName:    peer.Name,
		DERPLatency: pr.Latency,
		RelayCode:   resolveRelayLabel(cl.DERPRegion(), dp),
	}
	if dp != nil {
		slot.markSuccess(cl)
		info.Direct = dp.Endpoint != ""
		info.Endpoint = dp.Endpoint
		info.DiscoRTT = time.Duration(dp.LatencySeconds * float64(time.Second))
		if info.DERPLatency < time.Millisecond && info.DiscoRTT > 0 && !info.Direct {
			info.DERPLatency = info.DiscoRTT
		}
	} else if discoErr != nil {
		info.DiscoErr = discoErr.Error()
	}
	return info, nil
}

// ControlClient returns an opt-in remote device control RPC client targeting
// the named paired peer over the encrypted Tailcat tunnel.
func (m *ClientManager) ControlClient(nameOrKey string) (*control.Client, *store.Peer, error) {
	_, _, peer, err := m.peerClientForPeer(nameOrKey)
	if err != nil {
		return nil, nil, err
	}
	peerKey := peer.NodePublicKey
	peerName := peer.Name
	cc := control.NewClient(func(ctx context.Context) (net.Conn, error) {
		return m.dialTCPPort(ctx, peerKey, control.VirtualPort)
	}).WithOnTransportError(func(err error) {
		slot := m.slotForKey(peerKey)
		slot.mu.Lock()
		cur := slot.cl
		slot.mu.Unlock()
		if cur != nil {
			m.resetSlotIfCurrent(peerName, slot, cur, fmt.Sprintf("control RPC transport error: %v", err))
		}
	})
	return cc, peer, nil
}

// ForwardTCP binds localAddr (e.g. "127.0.0.1:8022" or "127.0.0.1:0") and
// forwards each incoming TCP connection to remotePort on the named paired peer.
func (m *ClientManager) ForwardTCP(ctx context.Context, peerName, localAddr string, remotePort uint16) (*ForwardHandle, error) {
	if remotePort == 0 {
		return nil, errors.New("remote port must be > 0")
	}
	_, _, peer, err := m.peerClientForPeer(peerName)
	if err != nil {
		return nil, err
	}
	peerKey := peer.NodePublicKey
	dialFn := func(dialCtx context.Context) (net.Conn, error) {
		return m.dialTCPPort(dialCtx, peerKey, remotePort)
	}
	return m.startForward(ctx, peer.Name, localAddr, fmt.Sprintf("%s:%d", peer.Name, remotePort), dialFn)
}

// ForwardTCPTarget binds localAddr and forwards each TCP connection through
// the named paired peer's exit node to an arbitrary remote IP:port.
func (m *ClientManager) ForwardTCPTarget(ctx context.Context, peerName, localAddr string, remoteTarget netip.AddrPort) (*ForwardHandle, error) {
	if !remoteTarget.IsValid() || remoteTarget.Port() == 0 {
		return nil, errors.New("valid remote IP:port target is required")
	}
	_, _, peer, err := m.peerClientForPeer(peerName)
	if err != nil {
		return nil, err
	}
	peerKey := peer.NodePublicKey
	dialFn := func(dialCtx context.Context) (net.Conn, error) {
		return m.dialTCP(dialCtx, peerKey, remoteTarget)
	}
	return m.startForward(ctx, peer.Name, localAddr, fmt.Sprintf("%s -> %s", peer.Name, remoteTarget), dialFn)
}

// ValidateLoopbackListenAddr ensures an unauthenticated local listener address
// binds strictly to a loopback interface (127.0.0.0/8, ::1, or localhost) rather
// than a wildcard or LAN address.
func ValidateLoopbackListenAddr(addr string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("invalid listen address %q: %w", addr, err)
	}
	if strings.TrimSpace(port) == "" {
		return fmt.Errorf("invalid listen address %q: port is required", addr)
	}
	if host == "" {
		return fmt.Errorf("listen address %q must bind a loopback host (e.g. 127.0.0.1:%s or [::1]:%s)", addr, port, port)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() {
		return fmt.Errorf("listen address %q must be a loopback address (e.g. 127.0.0.1:%s or [::1]:%s)", addr, port, port)
	}
	return nil
}

func (m *ClientManager) startForward(
	ctx context.Context,
	peerName string,
	localAddr string,
	remoteDesc string,
	dialFn func(context.Context) (net.Conn, error),
) (*ForwardHandle, error) {
	localAddr = strings.TrimSpace(localAddr)
	if localAddr == "" {
		localAddr = "127.0.0.1:0"
	}
	if err := ValidateLoopbackListenAddr(localAddr); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", localAddr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", localAddr, err)
	}

	hCtx, hCancel := context.WithCancel(ctx)
	h := &ForwardHandle{
		PeerName:   peerName,
		LocalAddr:  ln.Addr().String(),
		RemoteDesc: remoteDesc,
		ln:         ln,
		cancel:     hCancel,
		done:       make(chan struct{}),
	}

	stopWatch := context.AfterFunc(ctx, func() {
		_ = h.Close()
	})

	go func() {
		defer close(h.done)
		defer stopWatch()
		defer h.Close()
		for {
			localConn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(lc net.Conn) {
				if !h.tracker.add(lc) {
					return
				}
				defer func() {
					h.tracker.remove(lc)
					_ = lc.Close()
				}()

				dialStart := time.Now()
				dialCtx, cancel := context.WithTimeout(hCtx, m.getDialOverallTimeout())
				remoteConn, err := dialFn(dialCtx)
				cancel()
				if err != nil {
					if hCtx.Err() == nil {
						m.getLogf()("tailcat-easy: forward %s -> %s failed after %s: %v",
							h.LocalAddr, remoteDesc, time.Since(dialStart).Round(time.Millisecond), err)
					}
					return
				}
				if !h.tracker.add(remoteConn) {
					return
				}
				defer func() {
					h.tracker.remove(remoteConn)
					_ = remoteConn.Close()
				}()
				tailcat.ProxyConns(lc, remoteConn)
			}(localConn)
		}
	}()

	return h, nil
}

// SOCKS5Options configures a multi-peer-aware SOCKS5 proxy.
type SOCKS5Options struct {
	// ListenAddr is the local address to bind (default "127.0.0.1:1080").
	ListenAddr string
	// AllowNonLoopback explicitly permits binding SOCKS5 to non-loopback
	// interfaces. Because SOCKS5 is unauthenticated, this defaults to false.
	AllowNonLoopback bool
	// ExitPeer is the optional paired peer name whose exit node carries
	// general internet/IP traffic. Even if empty, magic hostnames like
	// "<peer-name>.easy:<port>" still route to any paired peer's exposed services.
	ExitPeer string
	// RemoteDNS, when true and ExitPeer is set, resolves hostnames via DNS
	// through ExitPeer's exit node (using RemoteDNSServer, default 1.1.1.1:53)
	// instead of the local OS resolver.
	RemoteDNS bool
	// RemoteDNSServer overrides the DNS server dialed through ExitPeer (default 1.1.1.1:53).
	RemoteDNSServer string
}

// SOCKS5Handle represents a running local SOCKS5 proxy.
type SOCKS5Handle struct {
	route         *atomic.Pointer[SOCKS5Options]
	requestedAddr string
	ListenAddr    string
	ExitPeer      string

	ln        net.Listener
	cancel    context.CancelFunc
	tracker   connTracker
	done      chan struct{}
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// Close shuts down the SOCKS5 listener, cancels in-flight dials, and closes
// all active proxied connections immediately.
func (h *SOCKS5Handle) Close() error {
	h.closeOnce.Do(func() {
		h.closed.Store(true)
		if h.cancel != nil {
			h.cancel()
		}
		h.closeErr = h.ln.Close()
		h.tracker.closeAll()
	})
	return h.closeErr
}

func (h *SOCKS5Handle) alive() bool {
	if h == nil || h.closed.Load() || h.done == nil {
		return false
	}
	select {
	case <-h.done:
		return false
	default:
		return true
	}
}

func sameListenAddr(requested string, old *SOCKS5Handle) bool {
	if old == nil {
		return false
	}
	if requested == old.ListenAddr {
		return true
	}
	reqHost, reqPort, err := net.SplitHostPort(requested)
	if err != nil || reqPort == "" || reqPort == "0" {
		return false
	}
	oldHost, oldPort, err := net.SplitHostPort(old.ListenAddr)
	if err != nil || reqPort != oldPort {
		return false
	}
	if old.requestedAddr != "" && strings.EqualFold(requested, old.requestedAddr) {
		return true
	}
	if reqIP, err1 := netip.ParseAddr(reqHost); err1 == nil {
		if oldIP, err2 := netip.ParseAddr(oldHost); err2 == nil {
			return reqIP.Unmap() == oldIP.Unmap()
		}
	}
	if reqTCP, err1 := net.ResolveTCPAddr("tcp", requested); err1 == nil {
		if oldTCP, err2 := net.ResolveTCPAddr("tcp", old.ListenAddr); err2 == nil {
			return reqTCP.Port == oldTCP.Port && reqTCP.IP.Equal(oldTCP.IP) && reqTCP.Zone == oldTCP.Zone
		}
	}
	return false
}

// Wait blocks until the SOCKS5 server stops.
func (h *SOCKS5Handle) Wait() {
	<-h.done
}

// StartSOCKS5 starts a local SOCKS5 proxy that supports BOTH:
//   - Multi-peer direct service routing via "<peer-name>.easy:<port>" or
//     "<peer-name>.tailcat:<port>" (reaching any paired peer without switching proxies)
//   - Exit-node routing for normal hostnames and IPs via opts.ExitPeer.
func (m *ClientManager) StartSOCKS5(ctx context.Context, opts SOCKS5Options) (*SOCKS5Handle, error) {
	return m.ReplaceSOCKS5(ctx, nil, opts, nil)
}

// ReplaceSOCKS5 keeps the old listener until the new binding and optional
// persistence step succeed. The owner must serialize replacements and stops.
// On the same address, existing streams finish on their original route.
func (m *ClientManager) ReplaceSOCKS5(ctx context.Context, old *SOCKS5Handle, opts SOCKS5Options, save func(string) error) (*SOCKS5Handle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opts.ListenAddr = strings.TrimSpace(opts.ListenAddr)
	if opts.ListenAddr == "" {
		opts.ListenAddr = "127.0.0.1:1080"
	}
	if !opts.AllowNonLoopback {
		if err := ValidateLoopbackListenAddr(opts.ListenAddr); err != nil {
			return nil, err
		}
	}
	route := opts
	if opts.ExitPeer != "" {
		_, _, peer, err := m.peerClientForPeer(opts.ExitPeer)
		if err != nil {
			return nil, err
		}
		// A rename must not invalidate an active route.
		route.ExitPeer = peer.NodePublicKey
		opts.ExitPeer = peer.Name
	}
	if old != nil && old.route != nil && old.alive() && sameListenAddr(opts.ListenAddr, old) {
		if save != nil {
			if err := save(old.ListenAddr); err != nil {
				return nil, err
			}
		}
		old.route.Store(&route)
		old.ExitPeer = opts.ExitPeer
		return old, nil
	}
	current := new(atomic.Pointer[SOCKS5Options])
	current.Store(&route)
	h, err := m.startSOCKS5WithDialer(ctx, opts, func(dCtx context.Context, network, addr string) (net.Conn, error) {
		return m.dialSOCKS(dCtx, network, addr, *current.Load())
	})
	if err != nil {
		return nil, err
	}
	h.route = current
	if save != nil {
		if err := save(h.ListenAddr); err != nil {
			_ = h.Close()
			return nil, err
		}
	}
	if old != nil {
		_ = old.Close()
	}
	return h, nil
}

func (m *ClientManager) startSOCKS5WithDialer(
	ctx context.Context,
	opts SOCKS5Options,
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) (*SOCKS5Handle, error) {
	listenAddr := strings.TrimSpace(opts.ListenAddr)
	if listenAddr == "" {
		listenAddr = "127.0.0.1:1080"
	}
	if !opts.AllowNonLoopback {
		if err := ValidateLoopbackListenAddr(listenAddr); err != nil {
			return nil, err
		}
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen socks5 %s: %w", listenAddr, err)
	}

	hCtx, hCancel := context.WithCancel(ctx)
	h := &SOCKS5Handle{
		requestedAddr: listenAddr,
		ListenAddr:    ln.Addr().String(),
		ExitPeer:      opts.ExitPeer,
		ln:            ln,
		cancel:        hCancel,
		done:          make(chan struct{}),
	}

	ss := &socks5.Server{
		Logf: logger.Discard,
		Dialer: func(_ context.Context, network, addr string) (net.Conn, error) {
			// Derive from hCtx (not socks5's short default deadline) so initial
			// WireGuard handshakes and stale-client recovery can finish while
			// h.Close() still aborts in-flight dials.
			tCtx, cancel := context.WithTimeout(hCtx, m.getDialOverallTimeout())
			defer cancel()
			c, err := dialFn(tCtx, network, addr)
			if err != nil {
				return nil, err
			}
			return h.tracker.track(c)
		},
	}

	stopWatch := context.AfterFunc(ctx, func() {
		_ = h.Close()
	})

	go func() {
		defer close(h.done)
		defer stopWatch()
		defer h.Close()
		_ = ss.Serve(&trackingListener{Listener: ln, tracker: &h.tracker})
	}()

	return h, nil
}

func (m *ClientManager) dialSOCKS(ctx context.Context, network, addr string, opts SOCKS5Options) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	portNum, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || portNum == 0 {
		return nil, fmt.Errorf("invalid port %q", portStr)
	}
	port := uint16(portNum)
	isUDP := strings.HasPrefix(network, "udp")

	// Multi-peer magic hostnames: "<peer>.easy" or "<peer>.tailcat"
	lowerHost := strings.ToLower(strings.TrimSuffix(host, "."))
	if peerName, ok := extractMagicPeerHost(lowerHost); ok {
		if peerName == "server" {
			if opts.ExitPeer == "" {
				return nil, errors.New("server.tailcat requires an exit/default peer")
			}
			peerName = opts.ExitPeer
		}
		_, _, peer, err := m.peerClientForPeer(peerName)
		if err != nil {
			return nil, err
		}
		if isUDP {
			return m.dialUDPPort(ctx, peer.NodePublicKey, port)
		}
		return m.dialTCPPort(ctx, peer.NodePublicKey, port)
	}

	if opts.ExitPeer == "" {
		return nil, fmt.Errorf("no exit peer configured; use <peer-name>.easy:%d or specify an exit node", port)
	}
	_, _, exitPeer, err := m.peerClientForPeer(opts.ExitPeer)
	if err != nil {
		return nil, err
	}

	ip, err := netip.ParseAddr(host)
	if err != nil {
		ip, err = m.resolveHost(ctx, host, exitPeer.NodePublicKey, opts)
		if err != nil {
			return nil, err
		}
	}
	dst := netip.AddrPortFrom(ip.Unmap(), port)
	if isUDP {
		return m.dialUDP(ctx, exitPeer.NodePublicKey, dst)
	}
	return m.dialTCP(ctx, exitPeer.NodePublicKey, dst)
}

func (m *ClientManager) resolveHost(ctx context.Context, host string, exitPeerKey string, opts SOCKS5Options) (netip.Addr, error) {
	resolver := net.DefaultResolver
	if opts.RemoteDNS {
		dnsTarget := strings.TrimSpace(opts.RemoteDNSServer)
		if dnsTarget == "" {
			dnsTarget = "1.1.1.1:53"
		}
		dnsAP, err := netip.ParseAddrPort(dnsTarget)
		if err != nil {
			return netip.Addr{}, fmt.Errorf("invalid remote DNS server %q: %w", dnsTarget, err)
		}
		resolver = &net.Resolver{
			PreferGo: true,
			Dial: func(dCtx context.Context, network, _ string) (net.Conn, error) {
				if strings.HasPrefix(network, "udp") {
					return m.dialUDP(dCtx, exitPeerKey, dnsAP)
				}
				return m.dialTCP(dCtx, exitPeerKey, dnsAP)
			},
		}
	}

	ips, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return netip.Addr{}, err
	}
	if len(ips) == 0 {
		return netip.Addr{}, fmt.Errorf("no IP addresses found for %q", host)
	}
	// Prefer IPv4 since it rides Tailcat's NAT64 mapping and many exit nodes
	// (especially mobile carriers / home routers) have reliable IPv4 egress.
	for _, ip := range ips {
		if ip.Unmap().Is4() {
			return ip.Unmap(), nil
		}
	}
	return ips[0].Unmap(), nil
}

func extractMagicPeerHost(lowerHost string) (string, bool) {
	for _, suffix := range []string{".easy", ".tailcat"} {
		if strings.HasSuffix(lowerHost, suffix) {
			name := strings.TrimSuffix(lowerHost, suffix)
			if name != "" && !strings.Contains(name, ".") {
				return name, true
			}
		}
	}
	return "", false
}

// ClosePeer closes and removes the cached client for a specific peer (e.g. when revoked).
func (m *ClientManager) ClosePeer(nodePubKey string) {
	m.mu.Lock()
	slot := m.slots[nodePubKey]
	m.mu.Unlock()
	if slot == nil {
		return
	}
	slot.mu.Lock()
	cl := slot.cl
	slot.cl = nil
	slot.addr = ""
	slot.consecFailures = 0
	if cl != nil {
		_ = cl.Close()
	}
	slot.mu.Unlock()
}

// Close shuts down all open peer client tunnels in place so concurrent lookups
// serialize on each slot's mutex rather than creating clients in orphaned slots.
func (m *ClientManager) Close() error {
	m.mu.Lock()
	slots := make([]*peerSlot, 0, len(m.slots))
	for _, slot := range m.slots {
		slots = append(slots, slot)
	}
	m.mu.Unlock()

	var firstErr error
	for _, slot := range slots {
		slot.mu.Lock()
		cl := slot.cl
		slot.cl = nil
		slot.addr = ""
		slot.consecFailures = 0
		if cl != nil {
			if err := cl.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		slot.mu.Unlock()
	}
	return firstErr
}
