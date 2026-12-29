package main

import (
	"os"
	"testing"

	"github.com/tailcat-easy/tailcat-easy/core/policy"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"tailscale.com/types/key"
)

func openConfigStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestServiceConfigFailedWrite(t *testing.T) {
	dir := t.TempDir()
	s := openConfigStore(t, dir)
	before := s.Snapshot().Settings.RestrictPorts
	tmp := s.Path() + ".tmp"
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	err := s.UpdateSettings(func(v *store.Settings) { v.RestrictPorts = !before })
	if err == nil {
		t.Fatal("expected simulated write error")
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReloadIfChanged(); err != nil {
		t.Fatal(err)
	}
	if s.Snapshot().Settings.RestrictPorts != before {
		t.Error("failed update remains in memory")
	}
	if err := s.UpdateSettings(func(v *store.Settings) { v.ForceDERP = !v.ForceDERP }); err != nil {
		t.Fatal(err)
	}
	if openConfigStore(t, dir).Snapshot().Settings.RestrictPorts != before {
		t.Error("unrelated write persisted the failed update")
	}
}

func TestServiceConfigInvalidBatch(t *testing.T) {
	dir := t.TempDir()
	cmd := newRootCmd()
	cmd.SetArgs([]string{"--config-dir", dir, "serve", "--restrict-ports", "--expose", "8080", "--expose", "bad"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected invalid port")
	}
	saved := openConfigStore(t, dir)
	if saved.Snapshot().Settings.RestrictPorts {
		t.Fatal("invalid batch persisted settings")
	}
	if got := saved.ListServices(); len(got) > 0 {
		t.Errorf("invalid batch persisted %v", got)
	}
}

func TestServiceConfigInvalidProtocol(t *testing.T) {
	s := openConfigStore(t, t.TempDir())
	err := s.UpsertService(store.ServiceRule{Name: "dns", ListenPort: 5353, Protocol: "upd", Target: "localhost:5353", Enabled: true})
	if err == nil {
		t.Errorf("typo accepted: %v", s.ListServices())
	}
}

func TestServiceConfigOverlappingRules(t *testing.T) {
	s := openConfigStore(t, t.TempDir())
	k := key.NewNode().Public()
	b, err := k.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.UpsertPeer(store.Peer{Name: "test", NodePublicKey: string(b), Policy: store.PeerPolicy{Enabled: true, AllowInbound: true, AllowAllServices: true}})
	if err != nil {
		t.Fatal(err)
	}
	r := store.ServiceRule{Name: "web", ListenPort: 8080, Protocol: "both", Target: "localhost:1111", Enabled: true}
	if err = s.UpsertService(r); err != nil {
		t.Fatal(err)
	}
	r.Protocol = "tcp"
	r.Target = "localhost:2222"
	if err = s.UpsertService(r); err != nil {
		t.Fatal(err)
	}
	got, ok := policy.NewEngine(s).ResolveService(k, 8080, "tcp")
	if !ok || got != r.Target {
		t.Errorf("accepted TCP target %s, resolved %s (allowed=%v)", r.Target, got, ok)
	}
	r.Enabled = false
	if err = s.UpsertService(r); err != nil {
		t.Fatal(err)
	}
	engine := policy.NewEngine(s)
	if _, ok = engine.ResolveService(k, 8080, "tcp"); ok {
		t.Error("disabled TCP fell back to both")
	}
	if got, ok = engine.ResolveService(k, 8080, "udp"); !ok || got != "localhost:1111" {
		t.Error("UDP fallback failed")
	}
}

func TestForwardListenAddr(t *testing.T) {
	for _, host := range []string{"::1", "[::1]"} {
		if got := forwardListenAddr(host, 8080); got != "[::1]:8080" {
			t.Errorf("unexpected address %q", got)
		}
	}
}

func TestServiceConfigAmbiguousRemoval(t *testing.T) {
	s := openConfigStore(t, t.TempDir())
	for _, port := range []uint16{8080, 9090} {
		if err := s.UpsertService(store.ServiceRule{Name: "web", ListenPort: port, Target: "localhost:80"}); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.RemoveService("web"); err == nil || ok {
		t.Fatal("ambiguous delete succeeded")
	}
	if ok, err := s.RemoveServiceByKey("9090/tcp"); err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	if got := s.ListServices(); len(got) != 1 || got[0].ListenPort != 8080 {
		t.Fatalf("wrong service removed: %v", got)
	}
}
