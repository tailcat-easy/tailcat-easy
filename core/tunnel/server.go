// Package tunnel wraps github.com/tailscale/tailcat to provide a persistent
// Easy Tailcat server (with per-peer allowlist, exposed service forwarding,
// and TCP/UDP exit-node routing) and a multi-peer client manager.
package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/control"
	"github.com/tailcat-easy/tailcat-easy/core/policy"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"

	"github.com/tailscale/tailcat"
)

// ServerOptions configures an Easy Tailcat server instance.
type ServerOptions struct {
	// Region, if non-nil, overrides DERP discovery (useful for self-hosted
	// relays and hermetic integration tests).
	Region *tailcfg.DERPRegion
	// RegionID, if non-zero and Region is nil, selects a specific DERP region.
	RegionID tailcfg.DERPRegionID
	// DERPMapURL overrides the stored DERP map URL when Region is nil.
	DERPMapURL string
	// ForceDERP, when true, disallows direct P2P UDP connections and forces all
	// WireGuard traffic through DERP relays (overrides stored Settings.ForceDERP
	// when enabled).
	ForceDERP bool
	// Logf receives operational logs. If nil, log.Printf is used.
	Logf logger.Logf
	// Policy overrides the default policy.NewEngine(store).
	Policy *policy.Engine
}

// PeerStatus summarizes one currently connected remote client on the server.
type PeerStatus struct {
	Name          string `json:"name"`
	NodePublicKey string `json:"node_public_key"`
	CurAddr       string `json:"cur_addr,omitempty"`
	Relay         string `json:"relay,omitempty"`
	Direct        bool   `json:"direct"`
	Online        bool   `json:"online"`
}

// ServerStatus describes the running Easy Tailcat server state.
type ServerStatus struct {
	Running             bool         `json:"running"`
	DeviceName          string       `json:"device_name"`
	NodePublicKey       string       `json:"node_public_key"`
	TailcatAddr         string       `json:"tailcat_addr,omitempty"`
	ExitNodeActive      bool         `json:"exit_node_active"`
	RemoteControlActive bool         `json:"remote_control_active"`
	ForceDERP           bool         `json:"force_derp"`
	ConnectedPeers      []PeerStatus `json:"connected_peers,omitempty"`
}

// Server runs a persistent Tailcat listener backed by a Store and Policy Engine.
type Server struct {
	store  *store.Store
	policy *policy.Engine
	opts   ServerOptions
	logf   logger.Logf

	lifecycleMu  sync.Mutex // serialize Start and Close across watcher shutdown
	mu           sync.Mutex
	starting     bool
	startCancel  context.CancelFunc
	closingCount int
	ts           *tailcat.Server
	started      bool
	addr         tailcat.Addr
	serveCancel  context.CancelFunc
	watchDone    <-chan struct{}

	enforceMu sync.Mutex // serialize explicit and watcher-driven disconnects
	sessMu    sync.Mutex
	sessions  map[*session]struct{}

	// Optional test hooks.
	startTSFn func(ctx context.Context, ts *tailcat.Server) (tailcat.Addr, error)
	dialCtxFn func(ctx context.Context, network, addr string) (net.Conn, error)
}

// session is one live proxied connection or control channel admitted for a
// peer. still re-evaluates the policy that admitted it; when a revocation or
// policy change makes it return false, the session is closed.
type session struct {
	peer  key.NodePublic
	c     io.Closer
	still func() bool
}

// policyWatchInterval is how often a running server checks state.json for
// policy changes made by other processes (e.g. CLI `peer revoke`).
const policyWatchInterval = 2 * time.Second

// NewServer prepares an Easy Tailcat Server using st's persistent keys and rules.
func NewServer(st *store.Store, opts ServerOptions) *Server {
	logf := opts.Logf
	if logf == nil {
		logf = log.Printf
	}
	pol := opts.Policy
	if pol == nil {
		pol = policy.NewEngine(st)
	}
	return &Server{
		store:  st,
		policy: pol,
		opts:   opts,
		logf:   logf,
	}
}

// Policy returns the active policy Engine used by this server.
func (s *Server) Policy() *policy.Engine {
	return s.policy
}

// Start brings up the WireGuard + DERP server using the store's persistent
// NodePrivate and PresharedKey, reusing the previously persisted DERP region
// when available so already-paired peers can reconnect immediately.
func (s *Server) Start(ctx context.Context) (tailcat.Addr, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	s.mu.Lock()
	if s.started {
		addr := s.addr
		s.mu.Unlock()
		return addr, nil
	}
	if s.closingCount > 0 {
		s.mu.Unlock()
		return "", context.Canceled
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", err
	}
	startCtx, startCancel := context.WithCancel(ctx)
	s.starting = true
	s.startCancel = startCancel
	s.mu.Unlock()

	finished := false
	defer func() {
		if !finished {
			s.mu.Lock()
			s.starting = false
			s.startCancel = nil
			s.mu.Unlock()
		}
		startCancel()
	}()

	priv, err := s.store.NodePrivateKey()
	if err != nil {
		return "", fmt.Errorf("load node private key: %w", err)
	}
	psk, err := s.store.PresharedKey()
	if err != nil {
		return "", fmt.Errorf("load preshared key: %w", err)
	}
	snap := s.store.Snapshot()

	ApplyForceDERP(s.opts.ForceDERP || snap.Settings.ForceDERP)

	derpMapURL := s.opts.DERPMapURL
	if derpMapURL == "" {
		derpMapURL = snap.Settings.DERPMapURL
	}

	region := s.opts.Region
	regionID := s.opts.RegionID
	if region == nil && snap.Settings.CustomDERP != "" {
		customReg, parseErr := ParseCustomDERP(
			snap.Settings.CustomDERP,
			snap.Settings.CustomDERPSTUNPort,
			snap.Settings.CustomDERPInsecure,
		)
		if parseErr != nil {
			return "", fmt.Errorf("invalid custom DERP setting: %w", parseErr)
		}
		region = customReg
		regionID = 0
	}
	if region == nil && regionID == 0 && snap.Identity.LastAddr != "" {
		if ci, parseErr := tailcat.ParseAddr(tailcat.Addr(snap.Identity.LastAddr)); parseErr == nil {
			if len(ci.Region) > 0 {
				region = ci.Region[0]
			} else if ci.RegionID > 0 {
				regionID = ci.RegionID
			}
		}
	}

	serveCtx, serveCancel := context.WithCancel(context.Background())

	ts := &tailcat.Server{
		Key:          priv,
		PresharedKey: psk,
		Region:       region,
		RegionID:     regionID,
		DERPMapURL:   derpMapURL,
		Logf:         logger.Discard,
		AllowClient:  s.policy.AllowClient,
	}

	ts.OnTCP = func(port uint16) func(net.Conn) {
		if port == control.VirtualPort {
			return func(c net.Conn) {
				s.handleControlConn(ts, serveCtx, c)
			}
		}
		return func(c net.Conn) {
			s.handleServiceTCP(ts, serveCtx, port, c)
		}
	}
	ts.OnUDP = func(port uint16) func(tailcat.ConnPacketConn) {
		return func(c tailcat.ConnPacketConn) {
			s.handleServiceUDP(ts, serveCtx, port, c)
		}
	}
	// Always register OnTCPForward/OnUDPForward so Exit Node can be toggled
	// dynamically at runtime without restarting the Tailcat server. Every flow
	// is strictly gated by s.policy.AllowExitDestination before dialing anything.
	ts.OnTCPForward = func(dst netip.AddrPort) func(net.Conn) {
		return func(c net.Conn) {
			s.handleExitTCP(ts, serveCtx, dst, c)
		}
	}
	ts.OnUDPForward = func(dst netip.AddrPort) func(tailcat.ConnPacketConn) {
		return func(c tailcat.ConnPacketConn) {
			s.handleExitUDP(ts, serveCtx, dst, c)
		}
	}

	var addr tailcat.Addr
	if s.startTSFn != nil {
		addr, err = s.startTSFn(startCtx, ts)
		if err != nil {
			serveCancel()
			return "", fmt.Errorf("start tailcat server: %w", err)
		}
	} else {
		if err := ts.StartContext(startCtx); err != nil {
			serveCancel()
			return "", fmt.Errorf("start tailcat server: %w", err)
		}
		addr = ts.TailcatAddr()
	}

	s.mu.Lock()
	if startCtx.Err() != nil || s.closingCount > 0 {
		s.starting = false
		s.startCancel = nil
		finished = true
		s.mu.Unlock()
		serveCancel()
		if s.startTSFn == nil {
			_ = ts.Close()
		}
		if err := startCtx.Err(); err != nil {
			return "", err
		}
		return "", context.Canceled
	}
	if s.startTSFn == nil {
		s.ts = ts
	}
	s.addr = addr
	s.started = true
	s.serveCancel = serveCancel
	s.starting = false
	s.startCancel = nil
	if s.startTSFn == nil {
		done := make(chan struct{})
		s.watchDone = done
		go func() {
			defer close(done)
			s.watchPolicy(serveCtx, ts)
		}()
	}
	finished = true
	s.mu.Unlock()

	if err := s.store.SetLastAddr(addr); err != nil {
		s.logf("tailcat-easy: warn: save last_addr: %v", err)
	}
	return addr, nil
}

// Addr returns the live Tailcat address once started.
func (s *Server) Addr() tailcat.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// The network stack queues TCP FINs asynchronously. After closing the
// protected sessions, allow a short, bounded flush before removing the
// WireGuard route. Never wait for a response from the disconnected peer.
const disconnectFlush = 100 * time.Millisecond

// DisconnectPeer forcefully disconnects an active peer by its NodePublicKey string.
// Callers revoking a peer should remove or disable the peer in Store first so it
// cannot immediately reconnect.
func (s *Server) DisconnectPeer(nodePubKey string) (bool, error) {
	var k key.NodePublic
	if err := k.UnmarshalText([]byte(nodePubKey)); err != nil {
		return false, fmt.Errorf("parse node public key: %w", err)
	}
	s.enforceMu.Lock()
	defer s.enforceMu.Unlock()
	s.mu.Lock()
	ts := s.ts
	s.mu.Unlock()
	closed := s.closeSessions(func(sess *session) bool { return sess.peer == k })
	if ts == nil {
		return false, nil
	}
	if closed > 0 {
		time.Sleep(disconnectFlush)
	}
	return ts.DisconnectClient(k), nil
}

// track registers a live session for peer and returns a func that unregisters
// it. The closers are closed if a later policy change revokes the access that
// still() re-checks.
func (s *Server) track(peer key.NodePublic, still func() bool, closers ...io.Closer) func() {
	sess := &session{peer: peer, c: multiCloser(closers), still: still}
	s.sessMu.Lock()
	if s.sessions == nil {
		s.sessions = make(map[*session]struct{})
	}
	s.sessions[sess] = struct{}{}
	s.sessMu.Unlock()
	// The policy can change while we dial the backend. Register first so a
	// concurrent disconnect cannot miss a newly established session.
	if !still() {
		s.closeSessions(func(candidate *session) bool { return candidate == sess })
	}
	return func() {
		s.sessMu.Lock()
		delete(s.sessions, sess)
		s.sessMu.Unlock()
	}
}

// trackIfAllowed registers a live session and immediately re-checks ctx and
// still() so a concurrent Server.Close(), DisconnectPeer(), or EnforcePolicy()
// that ran before registration cannot be missed.
func (s *Server) trackIfAllowed(ctx context.Context, peer key.NodePublic, still func() bool, closers ...io.Closer) (func(), bool) {
	sess := &session{peer: peer, c: multiCloser(closers), still: still}
	s.sessMu.Lock()
	if s.sessions == nil {
		s.sessions = make(map[*session]struct{})
	}
	s.sessions[sess] = struct{}{}
	s.sessMu.Unlock()
	if ctx.Err() != nil || !still() {
		s.closeSessions(func(candidate *session) bool { return candidate == sess })
		return nil, false
	}
	return func() {
		s.sessMu.Lock()
		delete(s.sessions, sess)
		s.sessMu.Unlock()
	}, true
}

type cancelCloser func()

func (f cancelCloser) Close() error {
	if f != nil {
		f()
	}
	return nil
}

func (s *Server) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if s.dialCtxFn != nil {
		return s.dialCtxFn(ctx, network, addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

// closeSessions closes (and unregisters) every live session matching match.
func (s *Server) closeSessions(match func(*session) bool) int {
	s.sessMu.Lock()
	var victims []*session
	for sess := range s.sessions {
		if match(sess) {
			victims = append(victims, sess)
			delete(s.sessions, sess)
		}
	}
	s.sessMu.Unlock()
	for _, sess := range victims {
		_ = sess.c.Close()
	}
	return len(victims)
}

// EnforcePolicy re-evaluates every live session and connected peer against
// the current policy, closing sessions whose access was revoked and
// disconnecting peers that are no longer admitted.
func (s *Server) EnforcePolicy() {
	s.mu.Lock()
	ts := s.ts
	s.mu.Unlock()
	s.enforcePolicy(ts)
}

func (s *Server) enforcePolicy(ts *tailcat.Server) {
	s.enforceMu.Lock()
	defer s.enforceMu.Unlock()
	s.sessMu.Lock()
	all := make([]*session, 0, len(s.sessions))
	for sess := range s.sessions {
		all = append(all, sess)
	}
	s.sessMu.Unlock()

	revoked := make(map[*session]bool)
	for _, sess := range all {
		if !sess.still() {
			revoked[sess] = true
		}
	}
	closed := s.closeSessions(func(sess *session) bool { return revoked[sess] })
	if closed > 0 {
		s.logf("tailcat-easy: closed %d session(s) after policy change", closed)
	}

	if ts == nil {
		return
	}
	if closed > 0 {
		time.Sleep(disconnectFlush)
	}
	for _, ps := range ts.Status().Peer {
		if ps == nil {
			continue
		}
		if !s.policy.AllowClient(ps.PublicKey) {
			if extra := s.closeSessions(func(sess *session) bool { return sess.peer == ps.PublicKey }); extra > 0 {
				s.logf("tailcat-easy: closed %d session(s) after policy change", extra)
				time.Sleep(disconnectFlush)
			}
			if ts.DisconnectClient(ps.PublicKey) {
				s.logf("tailcat-easy: disconnected %s after policy change", ps.PublicKey.ShortString())
			}
		}
	}
}

// watchPolicy periodically picks up state.json changes (including ones made
// by other processes, e.g. `tailcat-easy peer revoke` while the GUI or
// `serve` is running) and enforces them on live sessions.
func (s *Server) watchPolicy(ctx context.Context, ts *tailcat.Server) {
	t := time.NewTicker(policyWatchInterval)
	defer t.Stop()
	lastGen := s.store.Generation()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		_, _ = s.store.ReloadIfChanged()
		if gen := s.store.Generation(); gen != lastGen {
			lastGen = gen
			s.enforcePolicy(ts)
		}
	}
}

type multiCloser []io.Closer

func (m multiCloser) Close() error {
	var errs []error
	for _, c := range m {
		if c != nil {
			if err := c.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// Status returns a snapshot of the running server and its currently connected peers.
func (s *Server) Status() ServerStatus {
	snap := s.store.Snapshot()
	s.mu.Lock()
	ts := s.ts
	started := s.started
	addr := s.addr
	s.mu.Unlock()

	st := ServerStatus{
		Running:             started,
		DeviceName:          snap.Identity.DeviceName,
		NodePublicKey:       snap.Identity.NodePublic,
		TailcatAddr:         string(addr),
		ExitNodeActive:      snap.Settings.EnableExitNode,
		RemoteControlActive: snap.Settings.AllowRemoteControl,
		ForceDERP:           s.opts.ForceDERP || snap.Settings.ForceDERP,
	}
	if ts == nil {
		return st
	}

	ipn := ts.Status()
	st.ConnectedPeers = extractPeerStatuses(ipn, s.store)
	return st
}

// Close shuts down the underlying Tailcat server, cancels any in-flight Start,
// waits for policy monitoring to exit, and terminates all active sessions.
func (s *Server) Close() error {
	s.mu.Lock()
	s.closingCount++
	if s.starting && s.startCancel != nil {
		s.startCancel()
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.closingCount--
		s.mu.Unlock()
	}()

	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	s.mu.Lock()
	ts := s.ts
	cancel := s.serveCancel
	done := s.watchDone
	s.watchDone = nil
	s.ts = nil
	s.serveCancel = nil
	s.started = false
	s.addr = ""
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.closeSessions(func(*session) bool { return true })
	// The watcher can still be enforcing a policy change when canceled.
	// Let it finish using this transport and logger before Close returns.
	if done != nil {
		<-done
	}
	if ts == nil {
		return nil
	}
	return ts.Close()
}

func (s *Server) handleControlConn(ts *tailcat.Server, ctx context.Context, c net.Conn) {
	peerKey, ok := ts.PeerKey(c.RemoteAddr())
	if !ok {
		_ = c.Close()
		return
	}
	peerLabel := peerKey.ShortString()
	if p, found := s.store.FindPeerByKey(peerKey); found {
		peerLabel = p.Name
	}
	if !s.policy.AllowRemoteControl(peerKey) {
		s.logf("tailcat-easy: deny remote control from %s (disabled or peer not authorized)", peerLabel)
		control.WriteDenied(c, "remote control is disabled on this device or not authorized for this peer")
		return
	}
	still := func() bool { return s.policy.AllowRemoteControl(peerKey) }
	untrack, ok := s.trackIfAllowed(ctx, peerKey, still, c)
	if !ok {
		return
	}
	defer untrack()
	snap := s.store.Snapshot()
	control.ServeConn(ctx, c, control.HandlerConfig{
		DeviceName: snap.Identity.DeviceName,
		PeerLabel:  peerLabel,
		Auditf:     s.logf,
	})
}

func (s *Server) handleServiceTCP(ts *tailcat.Server, ctx context.Context, port uint16, c net.Conn) {
	peerKey, ok := ts.PeerKey(c.RemoteAddr())
	if !ok {
		_ = c.Close()
		return
	}
	s.handleServiceTCPForPeer(ctx, peerKey, port, c)
}

func (s *Server) handleServiceTCPForPeer(ctx context.Context, peerKey key.NodePublic, port uint16, c net.Conn) {
	target, allowed := s.policy.ResolveService(peerKey, port, "tcp")
	if !allowed {
		s.logf("tailcat-easy: deny tcp port %d from %s", port, peerKey.ShortString())
		_ = c.Close()
		return
	}
	still := func() bool {
		_, ok := s.policy.ResolveService(peerKey, port, "tcp")
		return ok
	}
	dialCtx, cancelDial := context.WithCancel(ctx)
	defer cancelDial()
	untrackDial, ok := s.trackIfAllowed(ctx, peerKey, still, c, cancelCloser(cancelDial))
	if !ok {
		return
	}
	v4Ctx, v4Cancel := context.WithTimeout(dialCtx, 10*time.Second)
	upstream, err := s.dialContext(v4Ctx, "tcp", target)
	v4Cancel()
	if err != nil && dialCtx.Err() == nil {
		if host, portStr, splitErr := net.SplitHostPort(target); splitErr == nil && host == "127.0.0.1" {
			v6Ctx, v6Cancel := context.WithTimeout(dialCtx, 2*time.Second)
			if v6Conn, v6Err := s.dialContext(v6Ctx, "tcp", net.JoinHostPort("::1", portStr)); v6Err == nil {
				upstream = v6Conn
				err = nil
			}
			v6Cancel()
		}
	}
	untrackDial()
	if err != nil {
		s.logf("tailcat-easy: dial tcp service %s (port %d): %v", target, port, err)
		_ = c.Close()
		return
	}
	untrack, ok := s.trackIfAllowed(ctx, peerKey, still, c, upstream)
	if !ok {
		return
	}
	defer untrack()
	tailcat.ProxyConns(c, upstream)
}

func (s *Server) handleServiceUDP(ts *tailcat.Server, ctx context.Context, port uint16, c tailcat.ConnPacketConn) {
	peerKey, ok := ts.PeerKey(c.RemoteAddr())
	if !ok {
		_ = c.Close()
		return
	}
	target, allowed := s.policy.ResolveService(peerKey, port, "udp")
	if !allowed {
		s.logf("tailcat-easy: deny udp port %d from %s", port, peerKey.ShortString())
		_ = c.Close()
		return
	}
	still := func() bool {
		_, ok := s.policy.ResolveService(peerKey, port, "udp")
		return ok
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, 10*time.Second)
	defer cancelDial()
	untrackDial, ok := s.trackIfAllowed(ctx, peerKey, still, c, cancelCloser(cancelDial))
	if !ok {
		return
	}
	rawUpstream, err := s.dialContext(dialCtx, "udp", target)
	untrackDial()
	if err != nil {
		s.logf("tailcat-easy: dial udp service %s: %v", target, err)
		_ = c.Close()
		return
	}
	upstream, ok := rawUpstream.(tailcat.ConnPacketConn)
	if !ok {
		s.logf("tailcat-easy: udp service %s returned non-packet conn %T", target, rawUpstream)
		_ = rawUpstream.Close()
		_ = c.Close()
		return
	}
	untrack, ok := s.trackIfAllowed(ctx, peerKey, still, c, upstream)
	if !ok {
		return
	}
	defer untrack()
	tailcat.ProxyPacketConns(c, upstream)
}

func (s *Server) handleExitTCP(ts *tailcat.Server, ctx context.Context, dst netip.AddrPort, c net.Conn) {
	peerKey, ok := ts.PeerKey(c.RemoteAddr())
	if !ok {
		_ = c.Close()
		return
	}
	s.handleExitTCPForPeer(ctx, peerKey, dst, c)
}

func (s *Server) handleExitTCPForPeer(ctx context.Context, peerKey key.NodePublic, dst netip.AddrPort, c net.Conn) {
	if !s.policy.AllowExitDestination(peerKey, dst) {
		s.logf("tailcat-easy: deny exit tcp %s from %s", dst, peerKey.ShortString())
		_ = c.Close()
		return
	}
	still := func() bool { return s.policy.AllowExitDestination(peerKey, dst) }
	dialCtx, cancelDial := context.WithTimeout(ctx, 15*time.Second)
	defer cancelDial()
	untrackDial, ok := s.trackIfAllowed(ctx, peerKey, still, c, cancelCloser(cancelDial))
	if !ok {
		return
	}
	upstream, err := s.dialContext(dialCtx, "tcp", dst.String())
	untrackDial()
	if err != nil {
		s.logf("tailcat-easy: dial exit tcp %s: %v", dst, err)
		_ = c.Close()
		return
	}
	untrack, ok := s.trackIfAllowed(ctx, peerKey, still, c, upstream)
	if !ok {
		return
	}
	defer untrack()
	tailcat.ProxyConns(c, upstream)
}

func (s *Server) handleExitUDP(ts *tailcat.Server, ctx context.Context, dst netip.AddrPort, c tailcat.ConnPacketConn) {
	peerKey, ok := ts.PeerKey(c.RemoteAddr())
	if !ok {
		_ = c.Close()
		return
	}
	still := func() bool { return s.policy.AllowExitDestination(peerKey, dst) }
	if ctx.Err() != nil || !still() {
		s.logf("tailcat-easy: deny exit udp %s from %s", dst, peerKey.ShortString())
		_ = c.Close()
		return
	}
	upstream, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(dst))
	if err != nil {
		s.logf("tailcat-easy: dial exit udp %s: %v", dst, err)
		_ = c.Close()
		return
	}
	untrack, ok := s.trackIfAllowed(ctx, peerKey, still, c, upstream)
	if !ok {
		return
	}
	defer untrack()
	tailcat.ProxyPacketConns(c, upstream)
}

// EnsurePersistentAddr computes or returns this node's persistent Tailcat
// address without requiring a long-running Server to already be started.
// If state.json already has a LastAddr (for example from a running serve
// process or a prior pairing) and no custom Region override is provided, it
// reuses that address so paired peers always reach the same DERP region.
func EnsurePersistentAddr(ctx context.Context, st *store.Store, opts ServerOptions) (tailcat.Addr, error) {
	snap := st.Snapshot()
	region := opts.Region
	if region == nil && snap.Settings.CustomDERP != "" {
		customReg, err := ParseCustomDERP(
			snap.Settings.CustomDERP,
			snap.Settings.CustomDERPSTUNPort,
			snap.Settings.CustomDERPInsecure,
		)
		if err != nil {
			return "", fmt.Errorf("invalid custom DERP setting: %w", err)
		}
		region = customReg
	}
	if region == nil && opts.RegionID == 0 && snap.Identity.LastAddr != "" {
		if _, err := tailcat.ParseAddr(tailcat.Addr(snap.Identity.LastAddr)); err == nil {
			return tailcat.Addr(snap.Identity.LastAddr), nil
		}
	}

	priv, err := st.NodePrivateKey()
	if err != nil {
		return "", err
	}
	psk, err := st.PresharedKey()
	if err != nil {
		return "", err
	}

	ci := tailcat.ConnInfo{
		ServerPublic:      tailcat.NodePublic{NodePublic: priv.Public()},
		ServerDiscoPublic: tailcat.DiscoPublicForNode(priv),
		PresharedKey:      psk,
	}

	if region != nil {
		ci.Region = []*tailcfg.DERPRegion{region}
	} else {
		if opts.RegionID > 0 {
			ci.RegionID = opts.RegionID
		} else {
			ci.RegionID = -1 // auto-pick best latency region
		}
		derpURL := opts.DERPMapURL
		if derpURL == "" {
			derpURL = snap.Settings.DERPMapURL
		}
		var expandOpts []any
		expandOpts = append(expandOpts, tailcat.ExpandForServer)
		if derpURL != "" {
			expandOpts = append(expandOpts, tailcat.DERPMapURL(derpURL))
		}
		if err := ci.Expand(ctx, expandOpts...); err != nil {
			return "", fmt.Errorf("resolve DERP region for server address: %w", err)
		}
	}

	addr := ci.Addr()
	if addr == "" {
		return "", errors.New("failed to build tailcat address")
	}
	if err := st.SetLastAddr(addr); err != nil {
		return "", err
	}
	return addr, nil
}

func extractPeerStatuses(ipn *ipnstate.Status, st *store.Store) []PeerStatus {
	if ipn == nil || len(ipn.Peer) == 0 {
		return nil
	}
	out := make([]PeerStatus, 0, len(ipn.Peer))
	for k, ps := range ipn.Peer {
		name := k.ShortString()
		pubText, _ := k.MarshalText()
		if p, ok := st.FindPeerByKey(k); ok {
			name = p.Name
		}
		out = append(out, PeerStatus{
			Name:          name,
			NodePublicKey: string(pubText),
			CurAddr:       ps.CurAddr,
			Relay:         ps.Relay,
			Direct:        ps.CurAddr != "",
			Online:        ps.Online,
		})
	}
	return out
}
