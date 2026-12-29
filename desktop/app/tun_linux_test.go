//go:build linux

package app

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestAndroidDNSFallbackAndTunControlSocket(t *testing.T) {
	cfgDir := t.TempDir()
	sockPath := filepath.Join(cfgDir, "tun-control.sock")

	ctrl, err := NewController(Options{
		ConfigDir:      cfgDir,
		TunControlSock: sockPath,
		AndroidMode:    true,
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	snap := ctrl.SnapshotState()
	if !snap.AndroidMode {
		t.Fatal("expected AndroidMode=true in SnapshotState")
	}

	// Verify POST /api/android/dns updates fallback DNS list cleanly.
	httpSrv, err := StartHTTP(ctrl, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartHTTP: %v", err)
	}
	t.Cleanup(func() { _ = httpSrv.Close() })

	cl := &http.Client{Timeout: 5 * time.Second}
	dnsResp, dnsBody := apiJSON(t, cl, http.MethodPost, httpSrv.BaseURL()+"/api/android/dns", ctrl.Token(), map[string]any{
		"servers": []string{"9.9.9.9", "1.0.0.1:53"},
	})
	if dnsResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/android/dns status=%d body=%v", dnsResp.StatusCode, dnsBody)
	}
	srvs, _ := dnsBody["servers"].([]any)
	if len(srvs) < 2 || srvs[0] != "9.9.9.9:53" || srvs[1] != "1.0.0.1:53" {
		t.Fatalf("unexpected normalized DNS servers: %v", srvs)
	}

	// Verify Unix domain socket accepts SCM_RIGHTS FD and returns structured JSON error
	// when peer is unknown (confirming FD parsing, closed safely, and protocol round-trip).
	sendTunCmd := func(req tunControlRequest, fd int) tunControlResponse {
		t.Helper()
		conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sockPath, Net: "unix"})
		if err != nil {
			t.Fatalf("DialUnix: %v", err)
		}
		defer conn.Close()
		payload, _ := json.Marshal(req)
		var oob []byte
		if fd >= 0 {
			oob = syscall.UnixRights(fd)
		}
		if _, _, err := conn.WriteMsgUnix(payload, oob, nil); err != nil {
			t.Fatalf("WriteMsgUnix: %v", err)
		}
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		if err != nil {
			t.Fatalf("ReadBytes: %v", err)
		}
		var resp tunControlResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatalf("Unmarshal resp: %v", err)
		}
		return resp
	}

	// Send "stop" (no FD) -> should succeed cleanly.
	stopResp := sendTunCmd(tunControlRequest{Action: "stop"}, -1)
	if !stopResp.OK {
		t.Fatalf("expected stop OK, got %+v", stopResp)
	}

	// Send "start" with a real pipe FD over SCM_RIGHTS to an unknown peer -> should reject cleanly without leaking.
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatalf("Socketpair: %v", err)
	}
	defer syscall.Close(fds[0])
	defer syscall.Close(fds[1])

	startResp := sendTunCmd(tunControlRequest{Action: "start", Peer: "nonexistent-peer", MTU: 1280}, fds[0])
	if startResp.OK || startResp.Error == "" {
		t.Fatalf("expected error for unknown peer, got %+v", startResp)
	}
}
