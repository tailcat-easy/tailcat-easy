package tunnel

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"tailscale.com/envknob"
	"tailscale.com/tailcfg"
)

// CustomDERPRegionID is the reserved Tailscale custom DERP region ID used when
// a single self-hosted DERP node is configured directly without derpmap.json.
const CustomDERPRegionID tailcfg.DERPRegionID = 900

var (
	forceDERPMu      sync.Mutex
	forceDERPApplied bool
	forceDERPActive  bool
)

// ApplyForceDERP configures Tailscale's magicsock runtime knobs to disallow
// direct P2P UDP connections and force 100% of WireGuard traffic through DERP
// relays when enabled is true.
//
// When enabled:
//   - TS_DEBUG_ALWAYS_USE_DERP disables binding UDP sockets altogether.
//   - TS_DEBUG_NEVER_DIRECT_UDP drops/suppresses direct UDP disco pings.
//   - TS_DEBUG_OMIT_LOCAL_ADDRS prevents advertising local interface endpoints.
//
// Callers must stop active Tailcat servers and close cached Tailcat clients
// before changing the value from its current state so all magicsock goroutines
// have synchronized via Conn.Close() before updating the knobs.
func ApplyForceDERP(enabled bool) {
	forceDERPMu.Lock()
	defer forceDERPMu.Unlock()
	if forceDERPApplied && forceDERPActive == enabled {
		return
	}
	applyForceDERPLocked(enabled)
}

// applyForceDERPIfUnset initializes the magicsock DERP-only knobs on first use
// without mutating process-global envknobs while other Tailcat engines may be live.
func applyForceDERPIfUnset(enabled bool) {
	forceDERPMu.Lock()
	defer forceDERPMu.Unlock()
	if forceDERPApplied {
		return
	}
	applyForceDERPLocked(enabled)
}

func applyForceDERPLocked(enabled bool) {
	val := ""
	if enabled {
		val = "true"
	}
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", val)
	envknob.Setenv("TS_DEBUG_NEVER_DIRECT_UDP", val)
	envknob.Setenv("TS_DEBUG_OMIT_LOCAL_ADDRS", val)
	forceDERPApplied = true
	forceDERPActive = enabled
}

// ForceDERPEnabled reports whether DERP-only enforcement is currently active.
func ForceDERPEnabled() bool {
	forceDERPMu.Lock()
	defer forceDERPMu.Unlock()
	return forceDERPActive
}

// ParseCustomDERP parses a direct single self-hosted DERP node address (such as
// "derp.example.com", "derp.example.com:8443", "https://derp.example.com:8443",
// "1.2.3.4:12345", or "[2001:db8::1]:8443") into a synthetic *tailcfg.DERPRegion
// so users do not need to host an external derpmap.json.
//
// stunPort: 0 uses Tailscale's default UDP 3478, -1 disables STUN, 1..65535 uses
// that explicit UDP port. insecure=true sets InsecureForTests so self-signed
// IP-only derper nodes work when explicitly requested.
//
// An empty rawAddr returns (nil, nil).
func ParseCustomDERP(rawAddr string, stunPort int, insecure bool) (*tailcfg.DERPRegion, error) {
	raw := strings.TrimSpace(rawAddr)
	if raw == "" {
		return nil, nil
	}
	if stunPort < -1 || stunPort > 65535 {
		return nil, fmt.Errorf("invalid custom DERP STUN port %d (expected -1, 0, or 1..65535)", stunPort)
	}

	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("parse custom DERP URL %q: %w", rawAddr, err)
		}
		if !strings.EqualFold(u.Scheme, "https") {
			return nil, fmt.Errorf("custom DERP URL %q must use https:// (or omit scheme)", rawAddr)
		}
		if u.User != nil {
			return nil, fmt.Errorf("custom DERP address %q must not include userinfo", rawAddr)
		}
		if u.Path != "" && u.Path != "/" {
			return nil, fmt.Errorf("custom DERP address %q must not include a URL path (use DERP Map URL for derpmap.json)", rawAddr)
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("custom DERP address %q must not include query or fragment", rawAddr)
		}
		raw = u.Host
	}

	raw = strings.TrimSuffix(strings.TrimSpace(raw), "/")
	if raw == "" || strings.ContainsAny(raw, " \t\r\n/?#@") {
		return nil, fmt.Errorf("invalid custom DERP address %q", rawAddr)
	}

	var host string
	port := 443

	if ip, err := netip.ParseAddr(raw); err == nil {
		// Bare IPv4 or IPv6 literal without port (e.g. "1.2.3.4" or "2001:db8::1").
		host = ip.String()
	} else if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		// Bracketed IPv6 without port (e.g. "[2001:db8::1]").
		inner := raw[1 : len(raw)-1]
		ip, err := netip.ParseAddr(inner)
		if err != nil {
			return nil, fmt.Errorf("invalid IPv6 address in custom DERP %q", rawAddr)
		}
		host = ip.String()
	} else if h, pStr, err := net.SplitHostPort(raw); err == nil {
		host = strings.TrimSpace(h)
		p, pErr := strconv.Atoi(pStr)
		if pErr != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf("invalid custom DERP port %q in %q", pStr, rawAddr)
		}
		port = p
	} else if strings.Contains(raw, ":") {
		return nil, fmt.Errorf("invalid custom DERP host:port %q (wrap IPv6 addresses in brackets like [::1]:8443)", rawAddr)
	} else {
		host = raw
	}

	if host == "" {
		return nil, fmt.Errorf("custom DERP host cannot be empty in %q", rawAddr)
	}

	node := &tailcfg.DERPNode{
		Name:             "900a",
		RegionID:         CustomDERPRegionID,
		HostName:         host,
		DERPPort:         port,
		STUNPort:         stunPort,
		InsecureForTests: insecure,
	}

	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Is4() {
			node.IPv4 = ip.String()
			node.IPv6 = "none"
		} else {
			node.IPv4 = "none"
			node.IPv6 = ip.String()
		}
	}

	return &tailcfg.DERPRegion{
		RegionID:   CustomDERPRegionID,
		RegionCode: "custom",
		RegionName: "Custom DERP (" + host + ")",
		Nodes:      []*tailcfg.DERPNode{node},
	}, nil
}
