// Package policy evaluates per-peer admission, exposed service routing, and
// exit-node destination filtering against a persistent Store.
package policy

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"tailscale.com/types/key"
)

// Engine enforces fail-closed per-peer policies for a Tailcat server.
type Engine struct {
	store               *store.Store
	unsafeAllowLoopback atomic.Bool
	blockedLocalPort    atomic.Uint32 // optional internal loopback control port (e.g. desktop GUI API)
}

// NewEngine creates a policy Engine backed by st.
func NewEngine(st *store.Store) *Engine {
	return &Engine{store: st}
}

// SetBlockedLocalPort registers a local port (such as the desktop GUI loopback
// control server) that default all-ports forwarding must never reach.
func (e *Engine) SetBlockedLocalPort(port uint16) {
	e.blockedLocalPort.Store(uint32(port))
}

// SetUnsafeAllowLoopback toggles whether exit-node forwarding may target
// loopback addresses. This defaults to false and should only be enabled in
// hermetic tests.
func (e *Engine) SetUnsafeAllowLoopback(allow bool) {
	e.unsafeAllowLoopback.Store(allow)
}

func findPeerByKeyInSnapshot(snap *store.State, k key.NodePublic) (*store.Peer, bool) {
	b, err := k.MarshalText()
	if err != nil {
		return nil, false
	}
	target := string(b)
	for _, p := range snap.Peers {
		if p != nil && p.NodePublicKey == target {
			return p, true
		}
	}
	return nil, false
}

// AllowClient reports whether the remote node key k is allowed to join this
// server's Tailcat tunnel. Unrecognized, disabled, or non-inbound peers are
// rejected (fail-closed).
func (e *Engine) AllowClient(k key.NodePublic) bool {
	_, _ = e.store.ReloadIfChanged()
	peer, ok := e.store.FindPeerByKey(k)
	if !ok {
		return false
	}
	return peer.Policy.Enabled && peer.Policy.AllowInbound
}

// ResolveService checks whether peer k is allowed to reach listenPort for proto
// ("tcp" or "udp") and returns the forwarding target address (e.g.
// "127.0.0.1:8022" or "192.168.1.10:5000").
//
// Resolution order:
//  1. Fail-closed peer admission & per-peer AllowedPorts checks.
//  2. Explicit ServiceRules matching listenPort take precedence (allowing custom
//     LAN targets, port remapping, protocol restriction, or explicit disabling).
//  3. When Settings.RestrictPorts is false (the default), any other local port
//     resolves directly to 127.0.0.1:<listenPort> (excluding any internal
//     blocked local control port).
func (e *Engine) ResolveService(k key.NodePublic, listenPort uint16, proto string) (target string, allowed bool) {
	_, _ = e.store.ReloadIfChanged()
	if listenPort == 0 {
		return "", false
	}

	// Evaluate peer, services, and settings from one consistent snapshot so
	// atomic Store.ApplyServerConfig updates are never observed partially.
	snap := e.store.Snapshot()
	peer, ok := findPeerByKeyInSnapshot(&snap, k)
	if !ok || !peer.Policy.Enabled || !peer.Policy.AllowInbound {
		return "", false
	}

	if !peer.Policy.AllowAllServices && !slices.Contains(peer.Policy.AllowedPorts, listenPort) {
		return "", false
	}

	normProto := strings.ToLower(strings.TrimSpace(proto))
	ruleMatchedPort := false
	var fallback store.ServiceRule
	for _, svc := range snap.Services {
		if svc.ListenPort != listenPort {
			continue
		}
		ruleMatchedPort = true
		// A protocol-specific rule overrides both, even when disabled.
		switch svc.NormalizedProtocol() {
		case normProto:
			if !svc.Enabled {
				return "", false
			}
			return svc.Target, true
		case "both":
			fallback = svc
		}
	}
	if ruleMatchedPort {
		if fallback.Enabled {
			return fallback.Target, true
		}
		return "", false
	}

	if snap.Settings.RestrictPorts {
		return "", false
	}
	if blocked := uint16(e.blockedLocalPort.Load()); blocked != 0 && listenPort == blocked {
		return "", false
	}
	return fmt.Sprintf("127.0.0.1:%d", listenPort), true
}

// AllowExitDestination checks whether peer k may route exit-node traffic to dst.
// Loopback, unspecified, and multicast targets are always blocked on exit-node
// forwarding (localhost services are accessed directly via server ports).
// Private/LAN/CGNAT/link-local addresses are blocked unless the peer's policy
// explicitly enables AllowExitLAN.
func (e *Engine) AllowExitDestination(k key.NodePublic, dst netip.AddrPort) bool {
	_, _ = e.store.ReloadIfChanged()
	snap := e.store.Snapshot()
	if !snap.Settings.EnableExitNode {
		return false
	}

	peer, ok := findPeerByKeyInSnapshot(&snap, k)
	if !ok || !peer.Policy.Enabled || !peer.Policy.AllowInbound || !peer.Policy.AllowExitNode {
		return false
	}

	addr := dst.Addr().Unmap()
	return e.allowExitAddr(addr, peer.Policy.AllowExitLAN)
}

func (e *Engine) allowExitAddr(addr netip.Addr, allowLAN bool) bool {
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return false
	}
	if addr.IsLoopback() {
		return e.unsafeAllowLoopback.Load()
	}
	if addr.Is4() {
		if thisNetPrefix.Contains(addr) || reservedV4Prefix.Contains(addr) || benchmarkV4Prefix.Contains(addr) {
			return false
		}
	} else if addr.Is6() {
		if nat64WellKnownPrefix.Contains(addr) {
			// RFC 6052 well-known NAT64 prefix embeds the destination IPv4 in the
			// trailing 32 bits; apply identical IPv4 destination rules so NAT64
			// gateways cannot be abused to reach loopback, link-local, or RFC1918 targets.
			b := addr.As16()
			embedded := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
			return e.allowExitAddr(embedded, allowLAN)
		}
		if nat64LocalPrefix.Contains(addr) && !allowLAN {
			return false
		}
	}

	if isPrivateOrLAN(addr) && !allowLAN {
		return false
	}
	return true
}

// AllowRemoteControl reports whether peer k is authorized to invoke opt-in
// remote device control RPCs (command execution, filesystem access, system info)
// on this machine. Fail-closed: BOTH Settings.AllowRemoteControl AND the peer's
// Policy.AllowRemoteControl must be true.
func (e *Engine) AllowRemoteControl(k key.NodePublic) bool {
	_, _ = e.store.ReloadIfChanged()
	snap := e.store.Snapshot()
	if !snap.Settings.AllowRemoteControl {
		return false
	}
	peer, ok := findPeerByKeyInSnapshot(&snap, k)
	if !ok || !peer.Policy.Enabled || !peer.Policy.AllowInbound || !peer.Policy.AllowRemoteControl {
		return false
	}
	return true
}

var (
	cgnatPrefix          = netip.MustParsePrefix("100.64.0.0/10")
	thisNetPrefix        = netip.MustParsePrefix("0.0.0.0/8")
	reservedV4Prefix     = netip.MustParsePrefix("240.0.0.0/4") // includes 255.255.255.255
	benchmarkV4Prefix    = netip.MustParsePrefix("198.18.0.0/15")
	nat64WellKnownPrefix = netip.MustParsePrefix("64:ff9b::/96")
	nat64LocalPrefix     = netip.MustParsePrefix("64:ff9b:1::/48")
)

func isPrivateOrLAN(addr netip.Addr) bool {
	if addr.IsPrivate() {
		return true
	}
	if addr.Is4() && cgnatPrefix.Contains(addr) {
		return true
	}
	return false
}
