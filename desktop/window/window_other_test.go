//go:build !windows

package window

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBrowserCommandFor(t *testing.T) {
	name, args := browserCommandFor("darwin", "http://127.0.0.1:8080")
	if name != "open" || len(args) != 1 || args[0] != "http://127.0.0.1:8080" {
		t.Fatalf("darwin command = %q %v", name, args)
	}
	name, args = browserCommandFor("linux", "http://127.0.0.1:9090")
	if name != "xdg-open" || len(args) != 1 || args[0] != "http://127.0.0.1:9090" {
		t.Fatalf("linux command = %q %v", name, args)
	}
}

func TestManagerOpenAndClose(t *testing.T) {
	m := NewManager(true)
	if !m.debug {
		t.Fatal("expected debug=true")
	}

	// Place a fake launcher binary in a temp PATH so Manager.Open exercises
	// both successful launch and missing-launcher fallback without opening a real browser.
	binDir := t.TempDir()
	outFile := filepath.Join(binDir, "opened.txt")
	launcherName := "xdg-open"
	if runtime.GOOS == "darwin" {
		launcherName = "open"
	}
	script := "#!/bin/sh\nprintf '%s' \"$1\" > \"" + outFile + "\"\n"
	launcherPath := filepath.Join(binDir, launcherName)
	if err := os.WriteFile(launcherPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub launcher: %v", err)
	}

	t.Setenv("PATH", binDir)
	wantURL := "http://127.0.0.1:12345/api/auth/entry?nonce=test"
	m.Open(wantURL)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(outFile); err == nil && strings.TrimSpace(string(raw)) == wantURL {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("stub launcher was not invoked: %v", err)
	}
	if string(raw) != wantURL {
		t.Fatalf("opened URL = %q, want %q", string(raw), wantURL)
	}

	// SetOnClose and missing launcher in PATH must gracefully succeed without panicking.
	m.SetOnClose(func() {})
	t.Setenv("PATH", t.TempDir())
	m.Open(wantURL)
	m.Close()
}
