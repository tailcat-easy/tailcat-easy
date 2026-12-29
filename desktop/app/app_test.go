//go:build !android

package app

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/internal/rendezvousservertest"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

func TestDesktopGUIHTTPAuthPairingServicesAndSingleInstance(t *testing.T) {
	rs := rendezvousservertest.NewServer()
	t.Cleanup(rs.Close)

	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	region := derpMap.Regions[1]
	if region == nil {
		t.Fatal("missing DERP test region")
	}

	cfgDir := t.TempDir()
	var showCalled atomic.Bool
	ctrl, err := NewController(Options{
		ConfigDir:     cfgDir,
		RendezvousURL: rs.WebSocketURL(),
		OnShowWindow: func() {
			showCalled.Store(true)
		},
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	// Inject hermetic DERP region into the controller's node for offline pairing test.
	ctrl.node = node.New(ctrl.node.Store(), node.Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          ctrl.appendLog,
	})

	httpSrv, err := StartHTTP(ctrl, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartHTTP: %v", err)
	}
	t.Cleanup(func() { _ = httpSrv.Close() })

	cl := &http.Client{Timeout: 10 * time.Second}

	// 1. Unauthenticated API call must be rejected.
	resp, _ := apiJSON(t, cl, http.MethodGet, httpSrv.BaseURL()+"/api/state", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// 2. Cross-origin request even with token must be rejected.
	badReq, _ := http.NewRequest(http.MethodGet, httpSrv.BaseURL()+"/api/state", nil)
	badReq.Header.Set(tokenHeaderName, ctrl.Token())
	badReq.Header.Set("Origin", "https://evil.example")
	badResp, err := cl.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin request, got %d", badResp.StatusCode)
	}

	// 3. EntryURL sets HttpOnly cookie and serves embedded index.html.
	jar, _ := cookiejar.New(nil)
	browserCl := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	pageResp, err := browserCl.Get(httpSrv.EntryURL())
	if err != nil {
		t.Fatalf("GET EntryURL: %v", err)
	}
	var htmlBuf bytes.Buffer
	_, _ = htmlBuf.ReadFrom(pageResp.Body)
	pageResp.Body.Close()
	if pageResp.StatusCode != http.StatusOK || !strings.Contains(htmlBuf.String(), "Easy Tailcat") {
		t.Fatalf("expected embedded UI HTML, got status=%d len=%d", pageResp.StatusCode, htmlBuf.Len())
	}

	// 4. Cookie-authenticated GET /api/state works cleanly and never leaks private keys.
	stResp, stBody := apiJSON(t, browserCl, http.MethodGet, httpSrv.BaseURL()+"/api/state", "", nil)
	if stResp.StatusCode != http.StatusOK || stBody["identity"] == nil {
		t.Fatalf("expected 200 state, got %d: %v", stResp.StatusCode, stBody)
	}
	identMap := stBody["identity"].(map[string]any)
	if _, leaked := identMap["node_private"]; leaked {
		t.Fatal("security violation: node_private leaked in /api/state")
	}
	if _, leaked := identMap["preshared_key"]; leaked {
		t.Fatal("security violation: preshared_key leaked in /api/state")
	}

	// 5. Add exposed Windows RDP service via HTTP API.
	svcResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/services", "", map[string]any{
		"name":        "windows-rdp",
		"listen_port": 3389,
		"target":      "127.0.0.1:3389",
		"protocol":    "tcp",
		"enabled":     true,
	})
	if svcResp.StatusCode != http.StatusOK {
		t.Fatalf("add service failed: %d", svcResp.StatusCode)
	}
	if len(ctrl.Node().Store().ListServices()) != 1 {
		t.Fatalf("expected 1 saved service")
	}

	// Same display name and port, different transport. Delete only UDP.
	added, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/services", "", map[string]any{
		"name": "windows-rdp", "listen_port": 3389, "target": "127.0.0.1:3389", "protocol": "udp", "enabled": true,
	})
	if added.StatusCode != http.StatusOK {
		t.Fatalf("add UDP: %d", added.StatusCode)
	}
	deleted, _ := apiJSON(t, browserCl, http.MethodDelete, httpSrv.BaseURL()+"/api/services/3389/udp", "", nil)
	if deleted.StatusCode != http.StatusOK {
		t.Fatalf("delete UDP: %d", deleted.StatusCode)
	}
	if got := ctrl.Node().Store().ListServices(); len(got) != 1 || got[0].Protocol != "tcp" {
		t.Fatalf("wrong service removed: %v", got)
	}

	// 6. Host pairing via HTTP API -> returns short code + SVG QR, then remote node joins!
	pairResp, pairBody := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/pair/host", "", map[string]any{
		"allow_exit_node": true,
	})
	if pairResp.StatusCode != http.StatusOK {
		t.Fatalf("pair host failed: %d %v", pairResp.StatusCode, pairBody)
	}
	pairMap := pairBody["pairing"].(map[string]any)
	code := pairMap["code"].(string)
	qrSVG := pairMap["qr_svg"].(string)
	if !strings.Contains(code, "-") || !strings.HasPrefix(qrSVG, "<svg") {
		t.Fatalf("unexpected pairing code=%q qrlen=%d", code, len(qrSVG))
	}

	// Remote Android peer joins the GUI host's short code.
	remoteSt, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = remoteSt.SetIdentityMeta("pixel-8", "android")
	remoteNode := node.New(remoteSt, node.Options{
		RendezvousURL: rs.WebSocketURL(),
		DERPRegion:    region,
		Logf:          logger.Discard,
	})
	t.Cleanup(func() { _ = remoteNode.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := remoteNode.PairJoin(ctx, code, node.PairOptions{AdvertiseServerAddr: true}); err != nil {
		t.Fatalf("remote PairJoin failed: %v", err)
	}

	// Poll GUI /api/state until pairing completes and pixel-8 appears in peers.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap := ctrl.SnapshotState()
		if snap.Pairing.Status == "paired" && len(snap.Peers) == 1 && snap.Peers[0].Name == "pixel-8" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if snap := ctrl.SnapshotState(); snap.Pairing.Status != "paired" || len(snap.Peers) != 1 {
		t.Fatalf("expected paired pixel-8 in GUI state, got status=%s peers=%d", snap.Pairing.Status, len(snap.Peers))
	}

	// 7. Strict Server XOR Client mode switching via POST /api/mode.
	// Start Server in server mode -> switch to client mode must stop Server.
	srvStartResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/server/start", "", nil)
	if srvStartResp.StatusCode != http.StatusOK {
		t.Fatalf("expected server start 200, got %d", srvStartResp.StatusCode)
	}
	if !ctrl.SnapshotState().Server.Running {
		t.Fatal("expected server running before mode switch")
	}

	toClientResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/mode", "", map[string]any{
		"mode": "client",
	})
	if toClientResp.StatusCode != http.StatusOK {
		t.Fatalf("switch to client mode failed: %d", toClientResp.StatusCode)
	}
	snapClient := ctrl.SnapshotState()
	if snapClient.Settings.Mode != "client" {
		t.Fatalf("expected persisted mode=client, got %q", snapClient.Settings.Mode)
	}
	if snapClient.Server.Running {
		t.Fatal("expected server to be stopped automatically when switching to client mode (XOR)")
	}

	// Start SOCKS5 in client mode -> switch back to server mode must stop SOCKS5.
	socksResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/socks/start", "", map[string]any{
		"listen_addr": "127.0.0.1:0",
		"exit_peer":   "pixel-8",
		"remote_dns":  true,
	})
	if socksResp.StatusCode != http.StatusOK {
		t.Fatalf("start SOCKS5 in client mode failed: %d", socksResp.StatusCode)
	}
	if !ctrl.SnapshotState().SOCKS.Running {
		t.Fatal("expected SOCKS5 running in client mode")
	}

	toServerResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/mode", "", map[string]any{
		"mode": "server",
	})
	if toServerResp.StatusCode != http.StatusOK {
		t.Fatalf("switch back to server mode failed: %d", toServerResp.StatusCode)
	}
	snapServer := ctrl.SnapshotState()
	if snapServer.Settings.Mode != "server" {
		t.Fatalf("expected persisted mode=server, got %q", snapServer.Settings.Mode)
	}
	if snapServer.SOCKS.Running {
		t.Fatal("expected SOCKS5 to be stopped automatically when switching to server mode (XOR)")
	}

	// Invalid mode must be rejected with 400.
	badModeResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/mode", "", map[string]any{
		"mode": "both",
	})
	if badModeResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mode, got %d", badModeResp.StatusCode)
	}

	// 8. Opt-in Force DERP (no direct UDP) toggle via POST /api/settings.
	if ctrl.SnapshotState().Settings.ForceDERP {
		t.Fatal("expected force_derp to default to false (opt-in)")
	}
	// Start server, toggle force_derp ON -> must persist and restart server cleanly.
	srvStart2, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/server/start", "", nil)
	if srvStart2.StatusCode != http.StatusOK {
		t.Fatalf("server start before force_derp toggle failed: %d", srvStart2.StatusCode)
	}
	derpOnResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", "", map[string]any{
		"force_derp": true,
	})
	if derpOnResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/settings force_derp=true failed: %d", derpOnResp.StatusCode)
	}
	stDERP := ctrl.SnapshotState()
	if !stDERP.Settings.ForceDERP || !stDERP.Server.Running || !stDERP.Server.ForceDERP || !ctrl.TrayState().ForceDERP {
		t.Fatalf("expected force_derp active with server running, got settings=%v srvRunning=%v srvDERP=%v tray=%v",
			stDERP.Settings.ForceDERP, stDERP.Server.Running, stDERP.Server.ForceDERP, ctrl.TrayState().ForceDERP)
	}
	derpOffResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", "", map[string]any{
		"force_derp": false,
	})
	if derpOffResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/settings force_derp=false failed: %d", derpOffResp.StatusCode)
	}
	if ctrl.SnapshotState().Settings.ForceDERP {
		t.Fatal("expected force_derp to be false after toggling off")
	}

	// 9. Server defaults to open all local ports (restrict_ports=false) while
	// keeping the local GUI control port blocked from remote peers.
	if ctrl.SnapshotState().Settings.RestrictPorts {
		t.Fatal("expected restrict_ports to default to false (all local ports open)")
	}
	guiPort := uint16(httpSrv.ln.Addr().(*net.TCPAddr).Port)
	remotePub := remoteNode.Store().Snapshot().Identity.NodePublic
	var remoteKey key.NodePublic
	if err := remoteKey.UnmarshalText([]byte(remotePub)); err != nil {
		t.Fatalf("parse remote key: %v", err)
	}
	if _, ok := ctrl.Node().Policy().ResolveService(remoteKey, guiPort, "tcp"); ok {
		t.Fatalf("security violation: remote peer allowed to reach desktop GUI loopback port %d", guiPort)
	}
	if tgt, ok := ctrl.Node().Policy().ResolveService(remoteKey, 4567, "tcp"); !ok || tgt != "127.0.0.1:4567" {
		t.Fatalf("expected remote peer to reach arbitrary port 4567 by default, got ok=%v tgt=%q", ok, tgt)
	}
	restrictResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", "", map[string]any{
		"restrict_ports": true,
	})
	if restrictResp.StatusCode != http.StatusOK || !ctrl.SnapshotState().Settings.RestrictPorts {
		t.Fatalf("expected restrict_ports=true via API, status=%d", restrictResp.StatusCode)
	}
	if _, ok := ctrl.Node().Policy().ResolveService(remoteKey, 4567, "tcp"); ok {
		t.Fatal("expected arbitrary port 4567 denied when restrict_ports=true")
	}

	// 10. Custom single DERP node validation & persistence via POST /api/settings.
	badDERPResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", "", map[string]any{
		"custom_derp": "http://bad.example.com:8443",
	})
	if badDERPResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid custom_derp URL scheme, got %d", badDERPResp.StatusCode)
	}
	goodDERPResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", "", map[string]any{
		"custom_derp":           "1.2.3.4:12345",
		"custom_derp_stun_port": 3479,
		"custom_derp_insecure":  true,
	})
	if goodDERPResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid custom_derp, got %d", goodDERPResp.StatusCode)
	}
	stCustomDERP := ctrl.SnapshotState().Settings
	if stCustomDERP.CustomDERP != "1.2.3.4:12345" || stCustomDERP.CustomDERPSTUNPort != 3479 || !stCustomDERP.CustomDERPInsecure {
		t.Fatalf("unexpected persisted custom DERP settings: %+v", stCustomDERP)
	}
	clearDERPResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", "", map[string]any{
		"custom_derp": "",
	})
	if clearDERPResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 clearing custom_derp, got %d", clearDERPResp.StatusCode)
	}
	stCleared := ctrl.SnapshotState().Settings
	if stCleared.CustomDERP != "" || stCleared.CustomDERPSTUNPort != 0 || stCleared.CustomDERPInsecure {
		t.Fatalf("expected cleared custom DERP settings, got %+v", stCleared)
	}

	// 11. Opt-in Remote Control master switch & per-peer authorization via HTTP API.
	if ctrl.SnapshotState().Settings.AllowRemoteControl || ctrl.TrayState().RemoteControlEnabled {
		t.Fatal("expected allow_remote_control to default to false (opt-in)")
	}
	rcOnResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", "", map[string]any{
		"allow_remote_control": true,
	})
	if rcOnResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 enabling allow_remote_control, got %d", rcOnResp.StatusCode)
	}
	if !ctrl.SnapshotState().Settings.AllowRemoteControl || !ctrl.SnapshotState().Server.RemoteControlActive || !ctrl.TrayState().RemoteControlEnabled {
		t.Fatal("expected allow_remote_control active across settings, server status, and tray")
	}
	// Peer pixel-8 must still be denied until explicitly granted per-peer permission.
	if ctrl.Node().Policy().AllowRemoteControl(remoteKey) {
		t.Fatal("expected pixel-8 denied for remote control before per-peer grant")
	}
	grantRCResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/peers/pixel-8/policy", "", map[string]any{
		"allow_remote_control": true,
	})
	if grantRCResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 granting peer remote control, got %d", grantRCResp.StatusCode)
	}
	if !ctrl.Node().Policy().AllowRemoteControl(remoteKey) {
		t.Fatal("expected pixel-8 authorized for remote control after both master and per-peer grants")
	}
	rcOffResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", "", map[string]any{
		"allow_remote_control": false,
	})
	if rcOffResp.StatusCode != http.StatusOK || ctrl.Node().Policy().AllowRemoteControl(remoteKey) {
		t.Fatal("expected disabling allow_remote_control master switch to revoke access immediately")
	}

	// 12. Multi-language (i18n) asset serving, validation, and persistence via POST /api/settings.
	i18nResp, err := browserCl.Get(httpSrv.BaseURL() + "/i18n.js")
	if err != nil {
		t.Fatalf("GET /i18n.js: %v", err)
	}
	var i18nBuf bytes.Buffer
	_, _ = i18nBuf.ReadFrom(i18nResp.Body)
	i18nResp.Body.Close()
	if i18nResp.StatusCode != http.StatusOK || !strings.Contains(i18nBuf.String(), "EasyTailcatI18n") {
		t.Fatalf("expected embedded i18n.js, got status=%d len=%d", i18nResp.StatusCode, i18nBuf.Len())
	}
	badLangResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", "", map[string]any{
		"language": "klingon",
	})
	if badLangResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported language, got %d", badLangResp.StatusCode)
	}
	for _, tc := range []struct {
		input string
		want  string
	}{
		{"en", "en"},
		{"zh-cn", "zh-CN"},
		{"zh-Hant", "zh-TW"},
		{"auto", ""},
	} {
		langResp, _ := apiJSON(t, browserCl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", "", map[string]any{
			"language": tc.input,
		})
		if langResp.StatusCode != http.StatusOK {
			t.Fatalf("POST /api/settings language=%q failed: %d", tc.input, langResp.StatusCode)
		}
		if got := ctrl.SnapshotState().Settings.Language; got != tc.want {
			t.Fatalf("after language=%q: settings.language=%q, want %q", tc.input, got, tc.want)
		}
		if got := ctrl.TrayState().Language; got != tc.want {
			t.Fatalf("after language=%q: tray.Language=%q, want %q", tc.input, got, tc.want)
		}
	}

	// 13. Single-instance detection should focus the existing window via /api/window/show.
	if !TryFocusExistingInstance(cfgDir, false) {
		t.Fatal("expected TryFocusExistingInstance to detect running GUI")
	}
	time.Sleep(50 * time.Millisecond)
	if !showCalled.Load() {
		t.Fatal("expected OnShowWindow callback to be triggered by second instance")
	}
}
