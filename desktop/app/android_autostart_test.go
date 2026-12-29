package app

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAndroidBootAutostartToggle(t *testing.T) {
	cfgDir := t.TempDir()
	xdgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	t.Setenv("EASY_TAILCAT_ANDROID", "1")

	ctrl, err := NewController(Options{
		ConfigDir:   cfgDir,
		AndroidMode: true,
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	httpSrv, err := StartHTTP(ctrl, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("StartHTTP: %v", err)
	}
	t.Cleanup(func() { _ = httpSrv.Close() })

	cl := &http.Client{Timeout: 5 * time.Second}

	// Initially supported on Android and disabled by default.
	st := ctrl.SnapshotState()
	if !st.AndroidMode {
		t.Fatal("expected AndroidMode=true")
	}
	if !st.AutostartSupported {
		t.Fatal("expected AutostartSupported=true in AndroidMode")
	}
	if st.AutostartEnabled || st.Settings.AutoStartOnBoot {
		t.Fatal("expected Android boot autostart disabled by default")
	}

	// Enable via POST /api/autostart.
	resp, body := apiJSON(t, cl, http.MethodPost, httpSrv.BaseURL()+"/api/autostart", ctrl.Token(), map[string]any{
		"enabled": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/autostart enable: status=%d body=%v", resp.StatusCode, body)
	}

	st = ctrl.SnapshotState()
	if !st.AutostartEnabled || !st.Settings.AutoStartOnBoot {
		t.Fatalf("expected autostart enabled after POST, got enabled=%v setting=%v", st.AutostartEnabled, st.Settings.AutoStartOnBoot)
	}

	// Verify state.json contains settings.auto_start_on_boot=true (read by Android BootReceiver).
	raw, err := os.ReadFile(filepath.Join(cfgDir, "state.json"))
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	var parsed struct {
		Settings struct {
			AutoStartOnBoot bool `json:"auto_start_on_boot"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("parse state.json: %v", err)
	}
	if !parsed.Settings.AutoStartOnBoot {
		t.Fatalf("expected settings.auto_start_on_boot=true in state.json:\n%s", string(raw))
	}

	// Must NOT create Linux XDG .desktop entry on Android.
	if _, err := os.Stat(filepath.Join(xdgDir, "autostart", "tailcat-easy.desktop")); !os.IsNotExist(err) {
		t.Fatalf("unexpected XDG desktop file created in AndroidMode: err=%v", err)
	}

	// Toggle off via POST /api/autostart.
	resp, body = apiJSON(t, cl, http.MethodPost, httpSrv.BaseURL()+"/api/autostart", ctrl.Token(), map[string]any{
		"enabled": false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/autostart disable: status=%d body=%v", resp.StatusCode, body)
	}
	st = ctrl.SnapshotState()
	if st.AutostartEnabled || st.Settings.AutoStartOnBoot {
		t.Fatalf("expected autostart disabled after POST, got enabled=%v setting=%v", st.AutostartEnabled, st.Settings.AutoStartOnBoot)
	}

	// Keep-awake setting persists to state.json for EasyTailcatService.
	resp, body = apiJSON(t, cl, http.MethodPost, httpSrv.BaseURL()+"/api/settings", ctrl.Token(), map[string]any{
		"keep_awake": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/settings keep_awake=true: status=%d body=%v", resp.StatusCode, body)
	}
	if !ctrl.SnapshotState().Settings.KeepAwake {
		t.Fatal("expected KeepAwake=true in snapshot")
	}
	raw, err = os.ReadFile(filepath.Join(cfgDir, "state.json"))
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	var keepParsed struct {
		Settings struct {
			KeepAwake bool `json:"keep_awake"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(raw, &keepParsed); err != nil || !keepParsed.Settings.KeepAwake {
		t.Fatalf("expected settings.keep_awake=true in state.json: err=%v raw=%s", err, string(raw))
	}

	// Switch to client mode so /api/android/dns network_changed doesn't dial external DERP in unit test.
	resp, _ = apiJSON(t, cl, http.MethodPost, httpSrv.BaseURL()+"/api/mode", ctrl.Token(), map[string]any{
		"mode": "client",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/mode client: status=%d", resp.StatusCode)
	}
	resp, body = apiJSON(t, cl, http.MethodPost, httpSrv.BaseURL()+"/api/android/dns", ctrl.Token(), map[string]any{
		"servers":         []string{"1.1.1.1"},
		"network_changed": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/android/dns network_changed: status=%d body=%v", resp.StatusCode, body)
	}
}
