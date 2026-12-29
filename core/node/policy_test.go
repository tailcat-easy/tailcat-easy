package node

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunbridge"
	"github.com/tailscale/tailcat"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

func TestPeerPolicyPatch(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := New(st, Options{})
	defer n.Close()
	pub, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	pol := store.DefaultPeerPolicy()
	pol.AllowRemoteControl = true
	pol.AllowExitNode = true
	if _, err := st.UpsertPeer(store.Peer{Name: "tablet", NodePublicKey: string(pub), Policy: pol}); err != nil {
		t.Fatal(err)
	}
	off := false
	ports := []uint16{22, 65535}
	p, err := n.UpdatePeerPolicy("tablet", PeerPolicyPatch{AllowRemoteControl: &off, AllowedPorts: &ports})
	if err != nil {
		t.Fatal(err)
	}
	if p.Policy.AllowRemoteControl || !p.Policy.AllowExitNode || !slices.Equal(p.Policy.AllowedPorts, ports) {
		t.Fatalf("patch: %+v", p.Policy)
	}
	ports[0] = 0
	var invalid *store.ValidationError
	if _, err = n.UpdatePeerPolicy("tablet", PeerPolicyPatch{Enabled: &off, AllowedPorts: &ports}); !errors.As(err, &invalid) {
		t.Fatalf("bad ports: %v", err)
	}
	p, err = st.FindPeer("tablet")
	if err != nil || !p.Policy.Enabled || !slices.Equal(p.Policy.AllowedPorts, []uint16{22, 65535}) {
		t.Fatalf("invalid update changed peer: %+v, %v", p, err)
	}
	p, err = n.UpdatePeerPolicy("tablet", PeerPolicyPatch{Enabled: &off, AllowedPorts: &[]uint16{}})
	if err != nil || p.Policy.Enabled || p.Policy.AllowInbound || len(p.Policy.AllowedPorts) != 0 {
		t.Fatalf("disable: %+v, %v", p, err)
	}
	opts := PairOptions{AllowedPorts: ports}
	if _, err = n.PairHost(t.Context(), opts); !errors.As(err, &invalid) {
		t.Fatalf("host: %v", err)
	}
	if _, err = n.PairJoin(t.Context(), "", opts); !errors.As(err, &invalid) {
		t.Fatalf("join: %v", err)
	}
}

type noopExitDialer struct{}

func (noopExitDialer) DialTCP(context.Context, netip.AddrPort) (net.Conn, error) {
	return nil, errors.New("noop")
}
func (noopExitDialer) DialUDP(context.Context, netip.AddrPort) (tailcat.ConnPacketConn, error) {
	return nil, errors.New("noop")
}

func TestNodeTUNLifecycleAndDERPSerialization(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetLastAddr("tcOLD_ADDR"); err != nil {
		t.Fatal(err)
	}
	n := New(st, Options{Logf: logger.Discard})

	pub, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	pol := store.DefaultPeerPolicy()
	pol.AllowExitNode = true
	peer, err := st.UpsertPeer(store.Peer{Name: "home", NodePublicKey: string(pub), Policy: pol})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate an active TUN bridge keyed by peer.NodePublicKey.
	br, err := tunbridge.NewFromEndpoint(channel.New(16, tunbridge.DefaultMTU, ""), noopExitDialer{}, tunbridge.Options{Logf: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	n.tunMu.Lock()
	n.tunBridge = br
	n.tunPeer = peer.Name
	n.tunPeerKey = peer.NodePublicKey
	n.tunMu.Unlock()

	// Another process renames "home" -> "office" on disk.
	other, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.RenamePeer("home", "office"); err != nil {
		t.Fatal(err)
	}

	// Node.RenamePeer must reload disk changes and update tunPeer by immutable key.
	renamed, err := n.RenamePeer("office", "studio")
	if err != nil {
		t.Fatalf("Node.RenamePeer after external rename: %v", err)
	}
	if renamed.Name != "studio" || n.ActiveExitTUNPeer() != "studio" {
		t.Fatalf("got peer=%q activeTUN=%q, want studio", renamed.Name, n.ActiveExitTUNPeer())
	}

	// Disabling the active Exit TUN peer must stop the TUN bridge and clear ActiveExitTUNPeer.
	off := false
	if _, err := n.UpdatePeerPolicy("studio", PeerPolicyPatch{Enabled: &off}); err != nil {
		t.Fatalf("UpdatePeerPolicy disable: %v", err)
	}
	if got := n.ActiveExitTUNPeer(); got != "" {
		t.Fatalf("ActiveExitTUNPeer() = %q after disabling peer, want empty", got)
	}

	// Atomic SetCustomDERP updates settings and clears LastAddr in one transaction.
	if err := n.SetCustomDERP(context.Background(), "derp.example.com:8443", 3478, true); err != nil {
		t.Fatalf("SetCustomDERP: %v", err)
	}
	snap := st.Snapshot()
	if snap.Settings.CustomDERP != "derp.example.com:8443" || snap.Identity.LastAddr != "" {
		t.Fatalf("expected custom DERP saved and LastAddr cleared, got derp=%q last=%q",
			snap.Settings.CustomDERP, snap.Identity.LastAddr)
	}

	// Calling SetCustomDERP with identical values must be a no-op and preserve LastAddr.
	if err := st.SetLastAddr("tcNEW_ADDR"); err != nil {
		t.Fatal(err)
	}
	if err := n.SetCustomDERP(context.Background(), "derp.example.com:8443", 3478, true); err != nil {
		t.Fatalf("SetCustomDERP unchanged: %v", err)
	}
	if got := st.Snapshot().Identity.LastAddr; got != "tcNEW_ADDR" {
		t.Fatalf("unchanged SetCustomDERP cleared LastAddr: got %q", got)
	}

	// After Close(), StartServer, SetCustomDERP, SetForceDERP, and StartExitTUN must fail without mutating state.
	if err := n.Close(); err != nil {
		t.Fatalf("Node.Close: %v", err)
	}
	if _, err := n.StartServer(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("StartServer after Close = %v, want context.Canceled", err)
	}
	if err := n.SetCustomDERP(context.Background(), "", 0, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("SetCustomDERP after Close = %v, want context.Canceled", err)
	}
	if got := st.Snapshot().Settings.CustomDERP; got != "derp.example.com:8443" {
		t.Fatalf("SetCustomDERP after Close mutated store: got %q", got)
	}
	if err := n.SetForceDERP(context.Background(), true); !errors.Is(err, context.Canceled) {
		t.Fatalf("SetForceDERP after Close = %v, want context.Canceled", err)
	}
	if st.Snapshot().Settings.ForceDERP {
		t.Fatal("SetForceDERP after Close mutated store")
	}
	if err := n.StartExitTUN("studio", -1, 1280); !errors.Is(err, context.Canceled) {
		t.Fatalf("StartExitTUN after Close = %v, want context.Canceled", err)
	}
	// Idempotent Close and StopServer should return promptly.
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = n.StopServer()
		_ = n.Close()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("StopServer/Close hung after Close")
	}
}
