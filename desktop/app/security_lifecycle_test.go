package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"tailscale.com/types/key"
)

func TestAppLockLockAllAndEntryURLRevokesOrphanedSession(t *testing.T) {
	cfgDir := t.TempDir()
	ctrl, err := NewController(Options{ConfigDir: cfgDir})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	if err := ctrl.SetAppPIN("", "2468"); err != nil {
		t.Fatalf("SetAppPIN: %v", err)
	}

	httpSrv, err := StartHTTP(ctrl, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartHTTP: %v", err)
	}
	t.Cleanup(func() { _ = httpSrv.Close() })

	jar1, _ := cookiejar.New(nil)
	cl1 := &http.Client{Jar: jar1, Timeout: 5 * time.Second}
	resp, err := cl1.Get(httpSrv.EntryURL())
	if err != nil {
		t.Fatalf("GET EntryURL: %v", err)
	}
	resp.Body.Close()

	unlockResp, _ := apiJSON(t, cl1, http.MethodPost, httpSrv.BaseURL()+"/api/lock/unlock", "", map[string]string{"pin": "2468"})
	if unlockResp.StatusCode != http.StatusOK || !httpSrv.HasUnlockedSession() {
		t.Fatalf("expected unlocked session, status=%d unlocked=%v", unlockResp.StatusCode, httpSrv.HasUnlockedSession())
	}

	// Simulate window close callback calling LockAll().
	httpSrv.LockAll()
	if httpSrv.HasUnlockedSession() {
		t.Fatal("expected HasUnlockedSession=false after LockAll")
	}
	stResp, _ := apiJSON(t, cl1, http.MethodGet, httpSrv.BaseURL()+"/api/state", "", nil)
	if stResp.StatusCode != http.StatusLocked {
		t.Fatalf("expected 423 after LockAll, got %d", stResp.StatusCode)
	}

	// Unlock again, then simulate WebView2 reopening with discarded session cookies
	// (fresh cookie jar hitting EntryURL). Server must revoke orphaned unlock sessions.
	unlock2, _ := apiJSON(t, cl1, http.MethodPost, httpSrv.BaseURL()+"/api/lock/unlock", "", map[string]string{"pin": "2468"})
	if unlock2.StatusCode != http.StatusOK || !httpSrv.HasUnlockedSession() {
		t.Fatalf("re-unlock failed: %d", unlock2.StatusCode)
	}

	jar2, _ := cookiejar.New(nil)
	cl2 := &http.Client{Jar: jar2, Timeout: 5 * time.Second}
	reopenResp, err := cl2.Get(httpSrv.EntryURL())
	if err != nil {
		t.Fatalf("GET EntryURL (fresh jar): %v", err)
	}
	reopenResp.Body.Close()

	if httpSrv.HasUnlockedSession() {
		t.Fatal("expected EntryURL reopen with App Lock enabled to revoke orphaned unlock sessions")
	}
	stAfterReopen, _ := apiJSON(t, cl1, http.MethodGet, httpSrv.BaseURL()+"/api/state", "", nil)
	if stAfterReopen.StatusCode != http.StatusLocked {
		t.Fatalf("expected old session locked after EntryURL reopen, got %d", stAfterReopen.StatusCode)
	}
}

func TestNativeEndpointsRequireHeaderTokenAndAndroidDNSValidation(t *testing.T) {
	// Desktop (non-Android) controller with App Lock enabled.
	deskDir := t.TempDir()
	deskCtrl, err := NewController(Options{ConfigDir: deskDir})
	if err != nil {
		t.Fatalf("NewController desktop: %v", err)
	}
	t.Cleanup(func() { _ = deskCtrl.Close() })
	if err := deskCtrl.SetAppPIN("", "1357"); err != nil {
		t.Fatalf("SetAppPIN: %v", err)
	}

	deskSrv, err := StartHTTP(deskCtrl, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartHTTP desktop: %v", err)
	}
	t.Cleanup(func() { _ = deskSrv.Close() })

	// Obtain pre-unlock session cookie via EntryURL.
	jar, _ := cookiejar.New(nil)
	cookieCl := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	r, err := cookieCl.Get(deskSrv.EntryURL())
	if err != nil {
		t.Fatalf("GET EntryURL: %v", err)
	}
	r.Body.Close()

	// Cookie-only callers (locked or unlocked) must be rejected on native-only routes.
	for _, path := range []string{"/api/android/dns", "/api/auth/entry", "/api/window/show"} {
		resp, _ := apiJSON(t, cookieCl, http.MethodPost, deskSrv.BaseURL()+path, "", map[string]any{
			"servers":         []string{"1.1.1.1"},
			"network_changed": true,
		})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("POST %s with cookie only: want 401, got %d", path, resp.StatusCode)
		}
	}

	// Even with X-EasyTailcat-Token header, /api/android/dns must return 403 when androidMode=false.
	hdrCl := &http.Client{Timeout: 5 * time.Second}
	dnsDeskResp, _ := apiJSON(t, hdrCl, http.MethodPost, deskSrv.BaseURL()+"/api/android/dns", deskCtrl.Token(), map[string]any{
		"servers": []string{"1.1.1.1"},
	})
	if dnsDeskResp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /api/android/dns on desktop: want 403, got %d", dnsDeskResp.StatusCode)
	}

	// Android controller must skip writing gui-instance.json and sanitize DNS server list.
	andDir := t.TempDir()
	andCtrl, err := NewController(Options{ConfigDir: andDir, AndroidMode: true})
	if err != nil {
		t.Fatalf("NewController android: %v", err)
	}
	t.Cleanup(func() { _ = andCtrl.Close() })

	andSrv, err := StartHTTP(andCtrl, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartHTTP android: %v", err)
	}
	t.Cleanup(func() { _ = andSrv.Close() })

	if _, err := os.Stat(filepath.Join(andDir, "gui-instance.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no gui-instance.json in androidMode, stat err=%v", err)
	}

	if runtime.GOOS == "linux" {
		got := SetFallbackDNSServers([]string{
			"evil.example.com:53",
			"1.1.1.1:0",
			"1.1.1.1:99999",
			"1.1.1.1:dns",
			"not-an-ip",
			"9.9.9.9:5353",
			"2606:4700:4700::1111",
		})
		if slices.Contains(got, "evil.example.com:53") || slices.Contains(got, "1.1.1.1:0") {
			t.Fatalf("invalid DNS server accepted: %v", got)
		}
		if !slices.Contains(got, "9.9.9.9:5353") || !slices.Contains(got, "[2606:4700:4700::1111]:53") {
			t.Fatalf("expected valid IP/IP:port entries preserved, got %v", got)
		}
	}
}

func TestControllerDERPAndStartupLoopSerialization(t *testing.T) {
	cfgDir := t.TempDir()
	ctrl, err := NewController(Options{ConfigDir: cfgDir})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	// Exercise concurrent startServerAutoLoop / cancelStartupServer under -race.
	if err := ctrl.SetMode("client"); err != nil {
		t.Fatalf("SetMode(client): %v", err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctrl.startServerAutoLoop()
			ctrl.cancelStartupServer()
		}()
	}
	wg.Wait()

	// Starting SOCKS5 must cancel any pending startup server loop.
	ctrl.mu.Lock()
	ctx, cancel := context.WithCancel(ctrl.closeCtx)
	ctrl.startupSrvCancel = cancel
	ctrl.mu.Unlock()
	if _, err := ctrl.StartSOCKS("127.0.0.1:0", "", false); err != nil {
		t.Fatalf("StartSOCKS: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("expected StartSOCKS to cancel pending startupSrvCancel")
	}

	// After Close(), SetForceDERP, SetCustomDERP, and StartServer must reject cleanly.
	if err := ctrl.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := ctrl.SetForceDERP(context.Background(), true); err == nil {
		t.Fatal("expected SetForceDERP to fail after Close")
	}
	if err := ctrl.SetCustomDERP(context.Background(), "derp.example.com:443", 3478, false); err == nil {
		t.Fatal("expected SetCustomDERP to fail after Close")
	}
	if _, err := ctrl.StartServer(context.Background()); err == nil {
		t.Fatal("expected StartServer to fail after Close")
	}
	if err := ctrl.StopServer(); err != nil {
		t.Fatalf("StopServer after Close: %v", err)
	}
}

func TestForwardDeleteWithPercentZoneID(t *testing.T) {
	cfgDir := t.TempDir()
	ctrl, err := NewController(Options{ConfigDir: cfgDir})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	pub, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.Node().Store().UpsertPeer(store.Peer{
		Name:          "edge-peer",
		NodePublicKey: string(pub),
		TailcatAddr:   "test-only",
		Policy:        store.DefaultPeerPolicy(),
	}); err != nil {
		t.Fatal(err)
	}

	httpSrv, err := StartHTTP(ctrl, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartHTTP: %v", err)
	}
	t.Cleanup(func() { _ = httpSrv.Close() })

	// Target includes an IPv6 zone identifier with '%' (e.g. %eth0) so ID contains '%'.
	af, err := ctrl.StartForward("edge-peer", "127.0.0.1:0", 0, "[fe80::1%eth0]:80", true, false)
	if err != nil {
		t.Fatalf("StartForward with zone target: %v", err)
	}
	saved := ctrl.Node().Store().ListSavedForwards()
	if len(saved) != 1 {
		t.Fatalf("expected 1 saved forward, got %d", len(saved))
	}

	cl := &http.Client{Timeout: 5 * time.Second}
	delActive, body := apiJSON(t, cl, http.MethodDelete, httpSrv.BaseURL()+"/api/forwards/"+url.PathEscape(af.ID), ctrl.Token(), nil)
	if delActive.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/forwards/%s failed: status=%d body=%v", af.ID, delActive.StatusCode, body)
	}
	delSaved, body := apiJSON(t, cl, http.MethodDelete, httpSrv.BaseURL()+"/api/saved-forwards/"+url.PathEscape(saved[0].ID), ctrl.Token(), nil)
	if delSaved.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/saved-forwards/%s failed: status=%d body=%v", saved[0].ID, delSaved.StatusCode, body)
	}
	if len(ctrl.SnapshotState().ActiveForwards) != 0 || len(ctrl.Node().Store().ListSavedForwards()) != 0 {
		t.Fatal("expected active and saved forwards with percent zone IDs to be removed")
	}
}

func TestSingleInstanceLockOwnershipAndURLHardening(t *testing.T) {
	cfgDir := t.TempDir()

	// 1. First instance acquires lock; second instance must fail to steal it.
	lock1, focused, err := acquireOrFocusInstance(cfgDir, false, 100*time.Millisecond)
	if err != nil || focused || lock1 == nil {
		t.Fatalf("first acquire: lock=%v focused=%v err=%v", lock1, focused, err)
	}
	lock2, focused2, err2 := acquireOrFocusInstance(cfgDir, false, 100*time.Millisecond)
	if err2 != nil || !focused2 || lock2 != nil {
		t.Fatalf("second acquire while held: lock=%v focused=%v err=%v", lock2, focused2, err2)
	}
	lock1.Release()

	lock3, focused3, err3 := acquireOrFocusInstance(cfgDir, false, 100*time.Millisecond)
	if err3 != nil || focused3 || lock3 == nil {
		t.Fatalf("acquire after release: lock=%v focused=%v err=%v", lock3, focused3, err3)
	}
	lock3.Release()

	// 2. Ownership check: Close() must not delete a gui-instance.json owned by another instance.
	ctrl, err := NewController(Options{ConfigDir: cfgDir})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	ctrl.WriteInstanceFile("http://127.0.0.1:41234")
	otherRec, _ := json.Marshal(instanceRecord{URL: "http://127.0.0.1:49999", Token: "other-token", PID: 999999})
	if err := os.WriteFile(filepath.Join(cfgDir, "gui-instance.json"), otherRec, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "gui-instance.json")); err != nil {
		t.Fatalf("Close deleted another instance's gui-instance.json: %v", err)
	}

	// 3. TryFocusExistingInstance rejects non-loopback URLs and refuses redirects.
	var targetHits atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL+"/steal", http.StatusFound)
	}))
	defer redirector.Close()

	for _, badURL := range []string{
		"http://example.com:8080",
		"https://127.0.0.1:8080",
		"http://127.0.0.1:8080/extra",
		redirector.URL,
	} {
		rec, _ := json.Marshal(instanceRecord{URL: badURL, Token: "secret-tok", PID: os.Getpid()})
		if err := os.WriteFile(filepath.Join(cfgDir, "gui-instance.json"), rec, 0o600); err != nil {
			t.Fatal(err)
		}
		if TryFocusExistingInstance(cfgDir, false) {
			t.Fatalf("TryFocusExistingInstance(%q) should have returned false", badURL)
		}
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target was contacted %d time(s); redirects must be disabled", targetHits.Load())
	}
}
