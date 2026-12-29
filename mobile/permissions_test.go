package mobile

import (
	"encoding/json"
	"errors"
	"net"
	"slices"
	"testing"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"tailscale.com/types/key"
)

func TestPermissionsSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	e, err := NewEngine(dir, "phone", "android")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if e.RemoteControlEnabled() {
		t.Fatal("remote control enabled by default")
	}
	if err := e.SetRemoteControlEnabled(true); err != nil {
		t.Fatal(err)
	}
	if err := e.SetRestrictPorts(true); err != nil {
		t.Fatal(err)
	}
	if err := e.SetLanguage("zh_Hant"); err != nil {
		t.Fatal(err)
	}
	if err := e.SetLanguage("invalid"); err == nil {
		t.Fatal("invalid language accepted")
	}
	if err := e.ConfigureRelays(" wss://relay.example.test ", " https://map.example.test "); err != nil {
		t.Fatal(err)
	}
	if err := e.ConfigureRelays(" ", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewEngine(dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if !reopened.RestrictPorts() || !reopened.RemoteControlEnabled() || reopened.Language() != "zh-TW" {
		t.Fatal("permission or language settings lost on restart")
	}
	settings := reopened.node.Store().Snapshot().Settings
	if settings.RendezvousURL != "wss://relay.example.test" || settings.DERPMapURL != "https://map.example.test" {
		t.Fatal("blank relay update changed stored addresses")
	}
}

func TestPeerPermissionsAndRevoke(t *testing.T) {
	e, err := NewEngine(t.TempDir(), "phone", "android")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	pub, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.node.Store().UpsertPeer(store.Peer{Name: "tablet", NodePublicKey: string(pub), TailcatAddr: "tc-test", Policy: store.DefaultPeerPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.SetPeerRemoteControl("tablet", true); err != nil {
		t.Fatal(err)
	}
	if err := e.UpdatePeerPolicy("tablet", true, true, false, false, "22, 443"); err != nil {
		t.Fatal(err)
	}
	if err := e.UpdatePeerPolicy("tablet", false, false, false, false, "22,0"); err == nil {
		t.Fatal("accepted port zero")
	}
	raw, err := e.ListPeersJSON()
	if err != nil {
		t.Fatal(err)
	}
	var peers []store.Peer
	if err := json.Unmarshal([]byte(raw), &peers); err != nil || len(peers) != 1 {
		t.Fatalf("list peers: %v, count %d", err, len(peers))
	}
	p := peers[0].Policy
	if !p.Enabled || !p.AllowRemoteControl || !p.AllowExitNode || p.AllowAllServices || !slices.Equal(p.AllowedPorts, []uint16{22, 443}) {
		t.Fatalf("unexpected permissions: %+v", p)
	}
	if e.RemoteControlEnabled() {
		t.Fatal("per-peer update changed master switch")
	}

	fwd, err := e.StartForward("tablet", "127.0.0.1:0", 22)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := e.StartSOCKS5("127.0.0.1:0", string(pub), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.RevokePeer("tablet"); err != nil {
		t.Fatal(err)
	}
	if len(e.forwards) != 0 || e.socksProxy != nil {
		t.Fatal("revoked routes retained")
	}
	for _, addr := range []string{fwd, proxy} {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("revoked listener %s still in use: %v", addr, err)
		}
		l.Close()
	}
	if err := e.SetPeerRemoteControl("tablet", true); !errors.Is(err, store.ErrPeerNotFound) {
		t.Fatalf("revoked peer still reachable: %v", err)
	}
}

func TestMobileServiceSelection(t *testing.T) {
	e, err := NewEngine(t.TempDir(), "phone", "android")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, port := range []int{-1, 0, 65536} {
		if err := e.UpsertService("example", port, "localhost:80", "tcp", true); err == nil {
			t.Fatalf("accepted service port %d", port)
		}
		if _, err := e.StartForward("unknown", "127.0.0.1:0", port); err == nil || errors.Is(err, store.ErrPeerNotFound) {
			t.Fatalf("invalid forward port %d reached peer lookup: %v", port, err)
		}
	}
	for _, proto := range []string{"tcp", "udp"} {
		if err := e.UpsertService("dns", 5353, "127.0.0.1:53", proto, true); err != nil {
			t.Fatal(err)
		}
	}
	if removed, err := e.RemoveService("dns"); removed || !errors.Is(err, store.ErrAmbiguousService) {
		t.Fatalf("ambiguous removal: %t %v", removed, err)
	}
	if removed, err := e.RemoveService("5353/udp"); !removed || err != nil {
		t.Fatalf("qualified removal: %t %v", removed, err)
	}
	if left := e.node.Store().ListServices(); len(left) != 1 || left[0].Protocol != "tcp" {
		t.Fatalf("remaining services: %+v", left)
	}
}
