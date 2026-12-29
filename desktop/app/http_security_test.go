package app

import (
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"
)

func TestSecurityHeadersAndSingleUseBootstrapNonce(t *testing.T) {
	cfgDir := t.TempDir()
	ctrl, err := NewController(Options{ConfigDir: cfgDir})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	httpSrv, err := StartHTTP(ctrl, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartHTTP: %v", err)
	}
	t.Cleanup(func() { _ = httpSrv.Close() })

	entryURL := httpSrv.EntryURL()
	if !strings.Contains(entryURL, "/?nonce=") {
		t.Fatalf("EntryURL must use single-use nonce query param, got %q", entryURL)
	}
	if strings.Contains(entryURL, ctrl.Token()) {
		t.Fatal("EntryURL must never expose the long-lived session token")
	}

	// Query-string ?token=<secret> must be rejected.
	rawCl := &http.Client{Timeout: 5 * time.Second}
	tokResp, err := rawCl.Get(httpSrv.BaseURL() + "/?token=" + ctrl.Token())
	if err != nil {
		t.Fatal(err)
	}
	tokResp.Body.Close()
	if tokResp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET /?token=...: want 403, got %d", tokResp.StatusCode)
	}

	// First use of EntryURL succeeds, sets HttpOnly cookie, and serves strict CSP headers.
	jar1, _ := cookiejar.New(nil)
	cl1 := &http.Client{Jar: jar1, Timeout: 5 * time.Second}
	resp, err := cl1.Get(entryURL)
	if err != nil {
		t.Fatalf("GET EntryURL: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET EntryURL: want 200, got %d", resp.StatusCode)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("unexpected Content-Security-Policy header: %q", csp)
	}
	if ref := resp.Header.Get("Referrer-Policy"); ref != "no-referrer" {
		t.Fatalf("unexpected Referrer-Policy header: %q", ref)
	}

	assets, err := uiFS.ReadDir("ui")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range assets {
		asset := "/" + entry.Name()
		mime := "application/javascript"
		if strings.HasSuffix(asset, ".css") {
			mime = "text/css"
		} else if !strings.HasSuffix(asset, ".js") {
			continue
		}
		for _, tc := range []struct {
			client *http.Client
			status int
		}{{rawCl, 401}, {cl1, 200}} {
			res, err := tc.client.Get(httpSrv.BaseURL() + asset)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != tc.status || (tc.status == 200 && !strings.HasPrefix(res.Header.Get("Content-Type"), mime)) {
				t.Fatalf("%s: %d %v", asset, res.StatusCode, res.Header.Get("Content-Type"))
			}
		}
	}

	// Replaying the exact same EntryURL in another client must fail with 403.
	jar2, _ := cookiejar.New(nil)
	cl2 := &http.Client{Jar: jar2, Timeout: 5 * time.Second}
	replayResp, err := cl2.Get(entryURL)
	if err != nil {
		t.Fatalf("replay GET EntryURL: %v", err)
	}
	replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusForbidden {
		t.Fatalf("replayed EntryURL: want 403, got %d", replayResp.StatusCode)
	}

	// POST /api/auth/entry with X-EasyTailcat-Token mints a fresh single-use URL.
	mintResp, mintBody := apiJSON(t, rawCl, http.MethodPost, httpSrv.BaseURL()+"/api/auth/entry", ctrl.Token(), map[string]any{})
	if mintResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/auth/entry: want 200, got %d (%v)", mintResp.StatusCode, mintBody)
	}
	freshURL, _ := mintBody["entry_url"].(string)
	if !strings.Contains(freshURL, "/?nonce=") || freshURL == entryURL {
		t.Fatalf("unexpected fresh entry_url: %q", freshURL)
	}
	freshResp, err := cl2.Get(freshURL)
	if err != nil {
		t.Fatalf("GET fresh entry_url: %v", err)
	}
	freshResp.Body.Close()
	if freshResp.StatusCode != http.StatusOK {
		t.Fatalf("GET fresh entry_url: want 200, got %d", freshResp.StatusCode)
	}
}
