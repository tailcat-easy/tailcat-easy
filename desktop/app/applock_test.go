//go:build !android

package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/node"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/logger"
)

func TestAppLockEndToEndAndBackgroundStartup(t *testing.T) {
	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	region := derpMap.Regions[1]
	if region == nil {
		t.Fatal("missing DERP test region")
	}

	cfgDir := t.TempDir()
	ctrl, err := NewController(Options{
		ConfigDir:   cfgDir,
		AndroidMode: true,
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	ctrl.node = node.New(ctrl.node.Store(), node.Options{
		DERPRegion: region,
		Logf:       ctrl.appendLog,
	})

	httpSrv, err := StartHTTP(ctrl, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartHTTP: %v", err)
	}
	t.Cleanup(func() { _ = httpSrv.Close() })

	// Create browser session 1 (no PIN configured yet).
	jar1, _ := cookiejar.New(nil)
	cl1 := &http.Client{Jar: jar1, Timeout: 10 * time.Second}
	resp, err := cl1.Get(httpSrv.EntryURL())
	if err != nil {
		t.Fatalf("GET EntryURL: %v", err)
	}
	var htmlBuf bytes.Buffer
	_, _ = htmlBuf.ReadFrom(resp.Body)
	resp.Body.Close()
	if strings.Contains(htmlBuf.String(), `data-app-locked="true"`) {
		t.Fatal("expected unlocked HTML when no PIN is configured")
	}

	// Reject non-numeric or short PINs.
	for _, bad := range []string{"123", "abcd", "12a4", "1234567890123"} {
		r, body := apiJSON(t, cl1, http.MethodPost, httpSrv.BaseURL()+"/api/lock/pin", "", map[string]string{
			"new_pin": bad,
		})
		if r.StatusCode != http.StatusBadRequest || body["code"] != "invalid_pin" {
			t.Fatalf("PIN %q: expected 400 invalid_pin, got %d %v", bad, r.StatusCode, body)
		}
	}

	// Enable a numeric PIN ("258042").
	setResp, setBody := apiJSON(t, cl1, http.MethodPost, httpSrv.BaseURL()+"/api/lock/pin", "", map[string]string{
		"new_pin": "258042",
	})
	if setResp.StatusCode != http.StatusOK || setBody["app_lock_enabled"] != true {
		t.Fatalf("set PIN failed: %d %v", setResp.StatusCode, setBody)
	}

	// Verify state.json stores a hash (not plaintext) and /api/state never leaks app_pin_hash.
	rawState, err := os.ReadFile(filepath.Join(cfgDir, "state.json"))
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	if strings.Contains(string(rawState), "258042") {
		t.Fatal("plaintext PIN leaked into state.json")
	}
	if !strings.Contains(string(rawState), `"app_pin_hash"`) {
		t.Fatal("expected app_pin_hash in state.json")
	}

	stResp, stBody := apiJSON(t, cl1, http.MethodGet, httpSrv.BaseURL()+"/api/state", "", nil)
	if stResp.StatusCode != http.StatusOK {
		t.Fatalf("caller should remain unlocked after setting PIN, got %d", stResp.StatusCode)
	}
	if stBody["app_lock_enabled"] != true {
		t.Fatalf("expected app_lock_enabled=true, got %v", stBody["app_lock_enabled"])
	}
	settingsMap := stBody["settings"].(map[string]any)
	if _, leaked := settingsMap["app_pin_hash"]; leaked {
		t.Fatal("security violation: app_pin_hash leaked in /api/state")
	}

	// Background startup policies MUST still start Server mode automatically when a PIN is set.
	ctrl.ApplyStartupPolicies()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ctrl.SnapshotState().Server.Running {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ctrl.SnapshotState().Server.Running {
		t.Fatal("expected ApplyStartupPolicies to start server automatically even when App Lock PIN is set")
	}

	// Fresh app launch via EntryURL must start locked (even on a previously unlocked browser).
	jar2, _ := cookiejar.New(nil)
	cl2 := &http.Client{Jar: jar2, Timeout: 10 * time.Second}
	launchResp, err := cl2.Get(httpSrv.EntryURL())
	if err != nil {
		t.Fatalf("GET EntryURL (cl2): %v", err)
	}
	htmlBuf.Reset()
	_, _ = htmlBuf.ReadFrom(launchResp.Body)
	launchResp.Body.Close()
	if !strings.Contains(htmlBuf.String(), `data-app-locked="true"`) {
		t.Fatal("expected server-rendered data-app-locked=\"true\" on fresh launch when PIN is set")
	}

	// Lock status works and reports locked=true without exposing sensitive state.
	lsResp, lsBody := apiJSON(t, cl2, http.MethodGet, httpSrv.BaseURL()+"/api/lock/status", "", nil)
	if lsResp.StatusCode != http.StatusOK || lsBody["enabled"] != true || lsBody["locked"] != true {
		t.Fatalf("unexpected /api/lock/status: %d %v", lsResp.StatusCode, lsBody)
	}

	// Protected UI APIs and cookie-based quit must return 423 Locked.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/state", nil},
		{http.MethodPost, "/api/mode", map[string]string{"mode": "client"}},
		{http.MethodPost, "/api/app/quit", map[string]any{}},
	} {
		r, body := apiJSON(t, cl2, tc.method, httpSrv.BaseURL()+tc.path, "", tc.body)
		if r.StatusCode != http.StatusLocked || body["locked"] != true {
			t.Fatalf("%s %s while locked: expected 423, got %d %v", tc.method, tc.path, r.StatusCode, body)
		}
	}

	// Native Android background service hooks using X-EasyTailcat-Token must keep working while locked.
	nativeCl := &http.Client{Timeout: 5 * time.Second}
	dnsResp, _ := apiJSON(t, nativeCl, http.MethodPost, httpSrv.BaseURL()+"/api/android/dns", ctrl.Token(), map[string]any{
		"servers": []string{"1.1.1.1"},
	})
	if dnsResp.StatusCode != http.StatusOK {
		t.Fatalf("expected /api/android/dns to succeed while UI is locked, got %d", dnsResp.StatusCode)
	}

	// Wrong PIN fails with 401 wrong_pin.
	wrongResp, wrongBody := apiJSON(t, cl2, http.MethodPost, httpSrv.BaseURL()+"/api/lock/unlock", "", map[string]string{
		"pin": "000000",
	})
	if wrongResp.StatusCode != http.StatusUnauthorized || wrongBody["code"] != "wrong_pin" {
		t.Fatalf("expected 401 wrong_pin, got %d %v", wrongResp.StatusCode, wrongBody)
	}

	// Correct PIN unlocks cl2 and returns state.
	okResp, okBody := apiJSON(t, cl2, http.MethodPost, httpSrv.BaseURL()+"/api/lock/unlock", "", map[string]string{
		"pin": "258042",
	})
	if okResp.StatusCode != http.StatusOK || okBody["unlocked"] != true || okBody["state"] == nil {
		t.Fatalf("unlock failed: %d %v", okResp.StatusCode, okBody)
	}
	st2Resp, _ := apiJSON(t, cl2, http.MethodGet, httpSrv.BaseURL()+"/api/state", "", nil)
	if st2Resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 /api/state after unlock, got %d", st2Resp.StatusCode)
	}

	// Changing PIN rejects wrong current PIN, then succeeds and revokes cl1's old unlock session.
	badChg, badChgBody := apiJSON(t, cl2, http.MethodPost, httpSrv.BaseURL()+"/api/lock/pin", "", map[string]string{
		"current_pin": "111111",
		"new_pin":     "7788",
	})
	if badChg.StatusCode != http.StatusUnauthorized || badChgBody["code"] != "wrong_pin" {
		t.Fatalf("expected 401 wrong_pin on change, got %d %v", badChg.StatusCode, badChgBody)
	}

	chgResp, _ := apiJSON(t, cl2, http.MethodPost, httpSrv.BaseURL()+"/api/lock/pin", "", map[string]string{
		"current_pin": "258042",
		"new_pin":     "7788",
	})
	if chgResp.StatusCode != http.StatusOK {
		t.Fatalf("change PIN failed: %d", chgResp.StatusCode)
	}

	// Old session cl1 must now be locked.
	cl1Locked, _ := apiJSON(t, cl1, http.MethodGet, httpSrv.BaseURL()+"/api/state", "", nil)
	if cl1Locked.StatusCode != http.StatusLocked {
		t.Fatalf("expected old session cl1 to be locked after PIN change, got %d", cl1Locked.StatusCode)
	}

	// Explicit lock-now locks cl2 immediately, then new PIN unlocks it.
	lockResp, _ := apiJSON(t, cl2, http.MethodPost, httpSrv.BaseURL()+"/api/lock", "", nil)
	if lockResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/lock failed: %d", lockResp.StatusCode)
	}
	cl2Locked, _ := apiJSON(t, cl2, http.MethodGet, httpSrv.BaseURL()+"/api/state", "", nil)
	if cl2Locked.StatusCode != http.StatusLocked {
		t.Fatalf("expected cl2 locked after /api/lock, got %d", cl2Locked.StatusCode)
	}

	reUnlock, _ := apiJSON(t, cl2, http.MethodPost, httpSrv.BaseURL()+"/api/lock/unlock", "", map[string]string{
		"pin": "7788",
	})
	if reUnlock.StatusCode != http.StatusOK {
		t.Fatalf("unlock with new PIN failed: %d", reUnlock.StatusCode)
	}

	// Disable PIN requires valid current PIN.
	disResp, disBody := apiJSON(t, cl2, http.MethodPost, httpSrv.BaseURL()+"/api/lock/pin", "", map[string]string{
		"current_pin": "7788",
		"new_pin":     "",
	})
	if disResp.StatusCode != http.StatusOK || disBody["app_lock_enabled"] != false {
		t.Fatalf("disable PIN failed: %d %v", disResp.StatusCode, disBody)
	}

	// After disabling, cl1 can access /api/state again without unlocking.
	cl1After, _ := apiJSON(t, cl1, http.MethodGet, httpSrv.BaseURL()+"/api/state", "", nil)
	if cl1After.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after disabling App Lock, got %d", cl1After.StatusCode)
	}

	// Confirm state.json no longer contains app_pin_hash.
	rawAfter, err := os.ReadFile(filepath.Join(cfgDir, "state.json"))
	if err != nil {
		t.Fatalf("read state.json after disable: %v", err)
	}
	var parsed struct {
		Settings struct {
			AppPinHash string `json:"app_pin_hash"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(rawAfter, &parsed); err != nil {
		t.Fatalf("unmarshal state.json: %v", err)
	}
	if parsed.Settings.AppPinHash != "" {
		t.Fatalf("expected empty app_pin_hash after disable, got %q", parsed.Settings.AppPinHash)
	}
}

func TestAppLockRateLimiting(t *testing.T) {
	cfgDir := t.TempDir()
	ctrl, err := NewController(Options{ConfigDir: cfgDir})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	if err := ctrl.SetAppPIN("", "1234"); err != nil {
		t.Fatalf("SetAppPIN: %v", err)
	}

	httpSrv, err := StartHTTP(ctrl, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartHTTP: %v", err)
	}
	t.Cleanup(func() { _ = httpSrv.Close() })

	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	r, err := cl.Get(httpSrv.EntryURL())
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()

	// 4 wrong attempts -> 401; 5th wrong attempt -> 429 rate_limited.
	for i := 1; i <= 4; i++ {
		resp, body := apiJSON(t, cl, http.MethodPost, httpSrv.BaseURL()+"/api/lock/unlock", "", map[string]string{
			"pin": "9999",
		})
		if resp.StatusCode != http.StatusUnauthorized || body["code"] != "wrong_pin" {
			t.Fatalf("attempt %d: expected 401 wrong_pin, got %d %v", i, resp.StatusCode, body)
		}
	}
	resp5, body5 := apiJSON(t, cl, http.MethodPost, httpSrv.BaseURL()+"/api/lock/unlock", "", map[string]string{
		"pin": "9999",
	})
	if resp5.StatusCode != http.StatusTooManyRequests || body5["code"] != "rate_limited" {
		t.Fatalf("attempt 5: expected 429 rate_limited, got %d %v", resp5.StatusCode, body5)
	}
	if sec, ok := body5["retry_after_sec"].(float64); !ok || sec <= 0 {
		t.Fatalf("expected positive retry_after_sec, got %v", body5["retry_after_sec"])
	}
}

func TestAppLockConcurrentBruteForceAndNativeLock(t *testing.T) {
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

	// Fire 8 concurrent wrong unlock attempts: at most 4 may return 401; attempts 5..8 must be 429.
	const total = 8
	codes := make(chan int, total)
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cl := &http.Client{Timeout: 10 * time.Second}
			resp, _ := apiJSON(t, cl, http.MethodPost, httpSrv.BaseURL()+"/api/lock/unlock", ctrl.Token(), map[string]string{
				"pin": "0000",
			})
			codes <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(codes)

	var n401, n429 int
	for c := range codes {
		switch c {
		case http.StatusUnauthorized:
			n401++
		case http.StatusTooManyRequests:
			n429++
		default:
			t.Fatalf("unexpected status %d", c)
		}
	}
	if n401 != 4 || n429 != 4 {
		t.Fatalf("concurrent unlock bypass detected: got %d x 401 and %d x 429 (want 4 and 4)", n401, n429)
	}

	// Reset lockout timer directly for subsequent unlock & native-lock test.
	httpSrv.lockMu.Lock()
	httpSrv.failedAttempts = 0
	httpSrv.lockedUntil = time.Time{}
	httpSrv.lockMu.Unlock()

	jar, _ := cookiejar.New(nil)
	browserCl := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	r, err := browserCl.Get(httpSrv.EntryURL())
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()

	if httpSrv.HasUnlockedSession() {
		t.Fatal("expected HasUnlockedSession=false before unlock")
	}
	unlockResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/lock/unlock", "", map[string]string{
		"pin": "2468",
	})
	if unlockResp.StatusCode != http.StatusOK || !httpSrv.HasUnlockedSession() {
		t.Fatalf("expected unlock success and HasUnlockedSession=true, got %d", unlockResp.StatusCode)
	}

	// Rate-limit must also apply to POST /api/lock/pin CurrentPIN checks.
	for i := 1; i <= 5; i++ {
		resp, body := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/lock/pin", "", map[string]string{
			"current_pin": "9999",
			"new_pin":     "5555",
		})
		want := http.StatusUnauthorized
		if i == 5 {
			want = http.StatusTooManyRequests
		}
		if resp.StatusCode != want {
			t.Fatalf("set-pin attempt %d: want %d, got %d (%v)", i, want, resp.StatusCode, body)
		}
	}

	// Native Android background hook calling POST /api/lock with token header (no cookie)
	// must revoke all active browser/WebView unlock sessions.
	nativeCl := &http.Client{Timeout: 5 * time.Second}
	lockResp, _ := apiJSON(t, nativeCl, http.MethodPost, httpSrv.BaseURL()+"/api/lock", ctrl.Token(), map[string]any{})
	if lockResp.StatusCode != http.StatusOK {
		t.Fatalf("native POST /api/lock failed: %d", lockResp.StatusCode)
	}
	if httpSrv.HasUnlockedSession() {
		t.Fatal("expected HasUnlockedSession=false after native POST /api/lock")
	}
	stResp, _ := apiJSON(t, browserCl, http.MethodGet, httpSrv.BaseURL()+"/api/state", "", nil)
	if stResp.StatusCode != http.StatusLocked {
		t.Fatalf("expected browser session locked (423) after native lock, got %d", stResp.StatusCode)
	}
}

func TestLoopbackBindEnforced(t *testing.T) {
	cfgDir := t.TempDir()
	ctrl, err := NewController(Options{ConfigDir: cfgDir})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	for _, bad := range []string{":0", "0.0.0.0:0", "[::]:0"} {
		if srv, err := StartHTTP(ctrl, bad); err == nil {
			_ = srv.Close()
			t.Fatalf("StartHTTP(%q) expected loopback error, succeeded", bad)
		}
	}

	httpSrv, err := StartHTTP(ctrl, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartHTTP loopback: %v", err)
	}
	t.Cleanup(func() { _ = httpSrv.Close() })

	cl := &http.Client{Timeout: 5 * time.Second}
	for _, bad := range []string{":1080", "0.0.0.0:1080", "192.168.1.5:1080"} {
		resp, _ := apiJSON(t, cl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", ctrl.Token(), map[string]any{
			"socks_listen_addr": bad,
		})
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("POST /api/settings socks_listen_addr=%q: want 400, got %d", bad, resp.StatusCode)
		}
	}
}
