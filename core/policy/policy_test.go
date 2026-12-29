package policy

import (
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"tailscale.com/types/key"
)

func TestPolicyAdmissionServicesAndExitNode(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	if err := st.UpsertService(store.ServiceRule{
		Name:       "termux-ssh",
		ListenPort: 8022,
		Target:     "127.0.0.1:8022",
		Protocol:   "tcp",
		Enabled:    true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertService(store.ServiceRule{
		Name:       "vnc",
		ListenPort: 5900,
		Target:     "127.0.0.1:5900",
		Protocol:   "tcp",
		Enabled:    true,
	}); err != nil {
		t.Fatal(err)
	}

	kAllowed := key.NewNode().Public()
	kRestricted := key.NewNode().Public()
	kUnknown := key.NewNode().Public()

	kAllowedTxt, _ := kAllowed.MarshalText()
	kRestrictedTxt, _ := kRestricted.MarshalText()

	if _, err := st.UpsertPeer(store.Peer{
		Name:          "laptop",
		NodePublicKey: string(kAllowedTxt),
		Policy: store.PeerPolicy{
			Enabled:          true,
			AllowInbound:     true,
			AllowAllServices: true,
			AllowExitNode:    true,
			AllowExitLAN:     false,
		},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := st.UpsertPeer(store.Peer{
		Name:          "friend-phone",
		NodePublicKey: string(kRestrictedTxt),
		Policy: store.PeerPolicy{
			Enabled:          true,
			AllowInbound:     true,
			AllowAllServices: false,
			AllowedPorts:     []uint16{8022},
			AllowExitNode:    false,
		},
	}); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(st)

	// Admission (fail-closed)
	if !eng.AllowClient(kAllowed) {
		t.Fatal("expected kAllowed to be admitted")
	}
	if !eng.AllowClient(kRestricted) {
		t.Fatal("expected kRestricted to be admitted")
	}
	if eng.AllowClient(kUnknown) {
		t.Fatal("expected unknown peer to be rejected")
	}

	// Per-peer port filtering + default open-all-local-ports behavior
	if tgt, ok := eng.ResolveService(kAllowed, 5900, "tcp"); !ok || tgt != "127.0.0.1:5900" {
		t.Fatalf("expected laptop to access 5900, got ok=%v tgt=%q", ok, tgt)
	}
	// Unlisted local port (e.g. RDP 3389 / arbitrary UDP 5353) must be open by default for authorized peers.
	if tgt, ok := eng.ResolveService(kAllowed, 3389, "tcp"); !ok || tgt != "127.0.0.1:3389" {
		t.Fatalf("expected laptop to reach unlisted port 3389 by default, got ok=%v tgt=%q", ok, tgt)
	}
	if tgt, ok := eng.ResolveService(kAllowed, 5353, "udp"); !ok || tgt != "127.0.0.1:5353" {
		t.Fatalf("expected laptop to reach unlisted UDP port 5353 by default, got ok=%v tgt=%q", ok, tgt)
	}
	if _, ok := eng.ResolveService(kUnknown, 3389, "tcp"); ok {
		t.Fatal("expected unknown peer to still be denied unlisted port 3389")
	}
	// Blocked internal loopback control port (e.g. GUI HTTP server) must never be reachable.
	eng.SetBlockedLocalPort(18999)
	if _, ok := eng.ResolveService(kAllowed, 18999, "tcp"); ok {
		t.Fatal("expected blocked internal local port 18999 to be denied even with all ports open")
	}
	// Explicitly disabled service rule overrides default all-ports open for that port.
	if err := st.UpsertService(store.ServiceRule{
		Name:       "blocked-port",
		ListenPort: 4444,
		Target:     "127.0.0.1:4444",
		Protocol:   "tcp",
		Enabled:    false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := eng.ResolveService(kAllowed, 4444, "tcp"); ok {
		t.Fatal("expected explicitly disabled rule on port 4444 to deny access")
	}
	// RestrictPorts=true restricts back to explicitly enabled services only.
	if err := st.UpdateSettings(func(s *store.Settings) { s.RestrictPorts = true }); err != nil {
		t.Fatal(err)
	}
	if _, ok := eng.ResolveService(kAllowed, 3389, "tcp"); ok {
		t.Fatal("expected unlisted port 3389 to be denied when RestrictPorts=true")
	}
	if err := st.UpdateSettings(func(s *store.Settings) { s.RestrictPorts = false }); err != nil {
		t.Fatal(err)
	}
	if _, ok := eng.ResolveService(kRestricted, 8022, "tcp"); !ok {
		t.Fatal("expected friend-phone to access allowed port 8022")
	}
	if _, ok := eng.ResolveService(kRestricted, 5900, "tcp"); ok {
		t.Fatal("expected friend-phone to be denied port 5900")
	}
	if _, ok := eng.ResolveService(kRestricted, 3389, "tcp"); ok {
		t.Fatal("expected friend-phone with AllowedPorts=[8022] to be denied unlisted port 3389")
	}
	if _, ok := eng.ResolveService(kRestricted, 8022, "udp"); ok {
		t.Fatal("expected TCP-only service to deny UDP")
	}

	// Exit node disabled globally -> denied even for authorized peer.
	pubDst := netip.MustParseAddrPort("1.1.1.1:443")
	lanDst := netip.MustParseAddrPort("192.168.1.10:5000")
	cgnatDst := netip.MustParseAddrPort("100.64.0.5:80")
	loopDst := netip.MustParseAddrPort("127.0.0.1:8022")

	if eng.AllowExitDestination(kAllowed, pubDst) {
		t.Fatal("expected exit node to be denied when global EnableExitNode is false")
	}

	// Enable Exit Node globally.
	if err := st.UpdateSettings(func(s *store.Settings) { s.EnableExitNode = true }); err != nil {
		t.Fatal(err)
	}

	if !eng.AllowExitDestination(kAllowed, pubDst) {
		t.Fatal("expected laptop to reach public IP via exit node")
	}
	if eng.AllowExitDestination(kRestricted, pubDst) {
		t.Fatal("expected friend-phone (AllowExitNode=false) to be denied exit node")
	}
	if eng.AllowExitDestination(kAllowed, lanDst) {
		t.Fatal("expected LAN IP to be blocked when AllowExitLAN=false")
	}
	if eng.AllowExitDestination(kAllowed, cgnatDst) {
		t.Fatal("expected CGNAT IP to be blocked when AllowExitLAN=false")
	}
	if eng.AllowExitDestination(kAllowed, loopDst) {
		t.Fatal("expected loopback IP to ALWAYS be blocked on exit node")
	}

	// Grant LAN access to laptop; LAN becomes allowed while loopback stays blocked.
	if _, err := st.UpdatePeerPolicy("laptop", func(p *store.PeerPolicy) { p.AllowExitLAN = true }); err != nil {
		t.Fatal(err)
	}
	if !eng.AllowExitDestination(kAllowed, lanDst) {
		t.Fatal("expected LAN IP to be allowed when AllowExitLAN=true")
	}
	if eng.AllowExitDestination(kAllowed, loopDst) {
		t.Fatal("expected loopback IP to stay blocked even with AllowExitLAN=true")
	}

	// Opt-in Remote Control must be strictly fail-closed (requires BOTH global switch AND per-peer grant).
	if eng.AllowRemoteControl(kAllowed) || eng.AllowRemoteControl(kRestricted) || eng.AllowRemoteControl(kUnknown) {
		t.Fatal("expected remote control to default to false for all peers")
	}
	if err := st.UpdateSettings(func(s *store.Settings) { s.AllowRemoteControl = true }); err != nil {
		t.Fatal(err)
	}
	if eng.AllowRemoteControl(kAllowed) {
		t.Fatal("expected remote control to stay denied when peer lacks per-peer AllowRemoteControl")
	}
	if _, err := st.UpdatePeerPolicy("laptop", func(p *store.PeerPolicy) { p.AllowRemoteControl = true }); err != nil {
		t.Fatal(err)
	}
	if !eng.AllowRemoteControl(kAllowed) {
		t.Fatal("expected laptop to be authorized when both global and per-peer AllowRemoteControl are true")
	}
	if eng.AllowRemoteControl(kRestricted) || eng.AllowRemoteControl(kUnknown) {
		t.Fatal("expected non-granted/unknown peers to remain denied for remote control")
	}
	if err := st.UpdateSettings(func(s *store.Settings) { s.AllowRemoteControl = false }); err != nil {
		t.Fatal(err)
	}
	if eng.AllowRemoteControl(kAllowed) {
		t.Fatal("expected turning off global AllowRemoteControl to immediately deny laptop")
	}
}

func TestExitDestinationReservedAndNAT64Prefixes(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	k := key.NewNode().Public()
	kTxt, _ := k.MarshalText()
	if _, err := st.UpsertPeer(store.Peer{
		Name:          "client",
		NodePublicKey: string(kTxt),
		Policy: store.PeerPolicy{
			Enabled:       true,
			AllowInbound:  true,
			AllowExitNode: true,
			AllowExitLAN:  false,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateSettings(func(s *store.Settings) { s.EnableExitNode = true }); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(st)

	alwaysBlocked := []string{
		"0.0.0.0:80",
		"0.0.0.1:80",
		"169.254.169.254:80",
		"[fe80::1]:80",
		"255.255.255.255:53",
		"240.0.0.1:443",
		"198.18.0.1:443",
		"[64:ff9b::127.0.0.1]:80",
		"[64:ff9b::0.0.0.1]:80",
		"[64:ff9b::240.0.0.1]:443",
		"[64:ff9b::169.254.169.254]:80",
	}
	lanOnly := []string{
		"[64:ff9b::192.168.1.1]:80",
		"[64:ff9b::10.0.0.1]:443",
		"[64:ff9b:1::1]:443",
	}
	publicAllowed := []string{
		"[64:ff9b::1.1.1.1]:443",
		"[2606:4700:4700::1111]:443",
	}

	for _, raw := range alwaysBlocked {
		ap := netip.MustParseAddrPort(raw)
		if eng.AllowExitDestination(k, ap) {
			t.Errorf("AllowExitDestination(%s) with AllowExitLAN=false: got true, want false", raw)
		}
	}
	for _, raw := range lanOnly {
		ap := netip.MustParseAddrPort(raw)
		if eng.AllowExitDestination(k, ap) {
			t.Errorf("AllowExitDestination(%s) with AllowExitLAN=false: got true, want false", raw)
		}
	}
	for _, raw := range publicAllowed {
		ap := netip.MustParseAddrPort(raw)
		if !eng.AllowExitDestination(k, ap) {
			t.Errorf("AllowExitDestination(%s) with AllowExitLAN=false: got false, want true", raw)
		}
	}

	if _, err := st.UpdatePeerPolicy("client", func(p *store.PeerPolicy) { p.AllowExitLAN = true }); err != nil {
		t.Fatal(err)
	}
	for _, raw := range alwaysBlocked {
		ap := netip.MustParseAddrPort(raw)
		if eng.AllowExitDestination(k, ap) {
			t.Errorf("AllowExitDestination(%s) with AllowExitLAN=true: got true, want false", raw)
		}
	}
	for _, raw := range lanOnly {
		ap := netip.MustParseAddrPort(raw)
		if !eng.AllowExitDestination(k, ap) {
			t.Errorf("AllowExitDestination(%s) with AllowExitLAN=true: got false, want true", raw)
		}
	}
}

func TestResolveServiceAtomicWithApplyServerConfig(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	k := key.NewNode().Public()
	kTxt, _ := k.MarshalText()
	if _, err := st.UpsertPeer(store.Peer{
		Name:          "client",
		NodePublicKey: string(kTxt),
		Policy:        store.DefaultPeerPolicy(),
	}); err != nil {
		t.Fatal(err)
	}
	// Start restricted with no service rules: port 7777 is denied.
	if err := st.UpdateSettings(func(s *store.Settings) { s.RestrictPorts = true }); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(st)
	var violation atomic.Bool
	var stop atomic.Bool
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				if _, ok := eng.ResolveService(k, 7777, "tcp"); ok {
					violation.Store(true)
					return
				}
			}
		}()
	}

	// Atomically open RestrictPorts=false while installing an explicit disabled rule for 7777,
	// then flip back to RestrictPorts=true with rule removed. Port 7777 is forbidden in both states.
	for i := 0; i < 40; i++ {
		if err := st.ApplyServerConfig(func(s *store.Settings) {
			s.RestrictPorts = false
		}, []store.ServiceRule{{
			Name:       "blocked-7777",
			ListenPort: 7777,
			Target:     "127.0.0.1:7777",
			Protocol:   "tcp",
			Enabled:    false,
		}}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateSettings(func(s *store.Settings) {
			s.RestrictPorts = true
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RemoveServiceByKey("7777/tcp"); err != nil {
			t.Fatal(err)
		}
	}

	stop.Store(true)
	wg.Wait()
	if violation.Load() {
		t.Fatal("ResolveService observed partial ApplyServerConfig state and allowed forbidden port 7777")
	}
}
