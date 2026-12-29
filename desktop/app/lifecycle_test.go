//go:build !android

package app

import (
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"tailscale.com/types/key"
)

func newLifecycleController(t *testing.T) *Controller {
	t.Helper()
	c, e := NewController(Options{ConfigDir: t.TempDir()})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func addLifecyclePeer(t *testing.T, c *Controller) {
	t.Helper()
	b, e := key.NewNode().Public().MarshalText()
	if e != nil {
		t.Fatal(e)
	}
	_, e = c.Node().Store().UpsertPeer(store.Peer{Name: "old", NodePublicKey: string(b), TailcatAddr: "test-only", Policy: store.DefaultPeerPolicy()})
	if e != nil {
		t.Fatal(e)
	}
}

func portInUse(addr string) bool {
	l, e := net.Listen("tcp", addr)
	if e != nil {
		return true
	}
	l.Close()
	return false
}

func TestControllerParallelSOCKS(t *testing.T) {
	c := newLifecycleController(t)
	start := make(chan struct{})
	results := make(chan string, 8)
	for range 8 {
		go func() {
			<-start
			m, e := c.StartSOCKS("127.0.0.1:0", "", false)
			if e != nil {
				t.Error(e)
			}
			results <- m.ListenAddr
		}()
	}
	close(start)
	var addresses []string
	for range 8 {
		addresses = append(addresses, <-results)
	}
	c.StopSOCKS()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, addr := range addresses {
		if addr != "" && portInUse(addr) {
			n++
		}
	}
	if n > 0 {
		t.Errorf("%d of 8 sockets still bound after stop and close", n)
	}
}

func TestControllerReplaceSOCKS(t *testing.T) {
	c := newLifecycleController(t)
	m, e := c.StartSOCKS("127.0.0.1:0", "", false)
	if e != nil {
		t.Fatal(e)
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	if _, e = c.StartSOCKS(l.Addr().String(), "", false); e == nil {
		t.Fatal("expected occupied port")
	}
	if !portInUse(m.ListenAddr) {
		t.Error("old listener lost on failed replacement")
	}
}

func TestControllerStartupClose(t *testing.T) {
	c := newLifecycleController(t)
	if err := c.Node().Store().UpdateSettings(func(s *store.Settings) { s.Mode = "client"; s.AutoStartSOCKS = true; s.SOCKSListenAddr = "127.0.0.1:0" }); err != nil {
		t.Fatal(err)
	}
	c.ApplyStartupPolicies()
	addr := c.socksMeta.ListenAddr
	if addr == "" || !portInUse(addr) {
		t.Fatal("auto-start did not bind")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if portInUse(addr) {
		t.Fatal("listener still active after Close")
	}
	if _, err := c.StartSOCKS("127.0.0.1:0", "", false); err == nil {
		t.Fatal("SOCKS restarted after Close")
	}
}

func TestControllerRename(t *testing.T) {
	c := newLifecycleController(t)
	addLifecyclePeer(t, c)
	s := c.Node().Store()
	f, err := c.StartForward("old", "127.0.0.1:0", 80, "", true, true)
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.startSOCKS("127.0.0.1:0", "old", false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.renamePeer("old", "new"); err != nil {
		t.Fatal(err)
	}
	if c.socksMeta.ExitPeer != "new" || c.forwards[f.ID].PeerName != "new" {
		t.Fatal("active metadata still uses old name")
	}
	snap := s.Snapshot()
	for _, name := range []string{snap.SavedForwards[0].PeerName, snap.Settings.DefaultExitPeer} {
		if _, e := s.FindPeer(name); e != nil {
			t.Error(e)
		}
	}
	if _, err = c.revokePeer("new"); err != nil {
		t.Fatal(err)
	}
	if portInUse(f.LocalAddr) || portInUse(m.ListenAddr) || s.Snapshot().Settings.AutoStartSOCKS {
		t.Fatal("revoke after rename left client state")
	}

}

func TestControllerSave(t *testing.T) {
	c := newLifecycleController(t)
	addLifecyclePeer(t, c)
	s := c.Node().Store()
	if e := os.Mkdir(s.Path()+".tmp", 0700); e != nil {
		t.Fatal(e)
	}
	if _, e := c.StartForward("old", "127.0.0.1:0", 80, "", true, true); e == nil || len(s.ListSavedForwards()) != 0 || len(c.forwards) != 0 {
		t.Error("StartForward returned success without saving")
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/socks/start", strings.NewReader(`{"listen_addr":"127.0.0.1:0","save_as_auto":true}`))
	(&HTTPServer{ctrl: c}).handleStartSOCKS(w, req)
	if w.Code < 400 || s.Snapshot().Settings.AutoStartSOCKS || c.socksMeta.Running {
		t.Errorf("failed SOCKS save returned %d or left active state", w.Code)
	}
}

func TestSOCKSSamePortRollback(t *testing.T) {
	c := newLifecycleController(t)
	m, err := c.StartSOCKS("127.0.0.1:0", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.StartSOCKS(m.ListenAddr, "", true); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(c.Node().Store().Path()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = c.startSOCKS(m.ListenAddr, "", false, true); err == nil {
		t.Fatal("expected failed save")
	}
	if !c.socksMeta.RemoteDNS || !portInUse(m.ListenAddr) {
		t.Fatal("lost previous proxy")
	}
}

func TestControllerRemovePeer(t *testing.T) {
	c := newLifecycleController(t)
	addLifecyclePeer(t, c)
	f, e := c.StartForward("old", "127.0.0.1:0", 80, "", true, true)
	if e != nil {
		t.Fatal(e)
	}
	if !portInUse(f.LocalAddr) {
		t.Fatal("expected active forward")
	}
	r := httptest.NewRequest("DELETE", "/api/peers/old", nil)
	r.SetPathValue("id", "old")
	w := httptest.NewRecorder()
	(&HTTPServer{ctrl: c}).handleRevokePeer(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	if len(c.Node().Store().ListPeers()) != 0 {
		t.Fatal("peer not removed")
	}
	if portInUse(f.LocalAddr) {
		t.Error("forward still bound after peer removal")
	}
	if len(c.Node().Store().ListSavedForwards()) > 0 {
		t.Error("stale saved forward after peer removal")
	}
}
