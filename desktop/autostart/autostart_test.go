//go:build linux

package autostart

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxAutostartToggle(t *testing.T) {
	tmpCfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpCfg)

	if !Supported() {
		t.Fatal("expected autostart to be supported on Linux")
	}
	on, err := Enabled()
	if err != nil || on {
		t.Fatalf("expected initially disabled, got on=%v err=%v", on, err)
	}

	if err := SetEnabled(true, "/tmp/custom-cfg"); err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
	on, err = Enabled()
	if err != nil || !on {
		t.Fatalf("expected enabled, got on=%v err=%v", on, err)
	}
	data, err := os.ReadFile(filepath.Join(tmpCfg, "autostart", "tailcat-easy.desktop"))
	if err != nil {
		t.Fatalf("read desktop entry: %v", err)
	}
	if !strings.Contains(string(data), "--minimized") || !strings.Contains(string(data), "/tmp/custom-cfg") {
		t.Fatalf("unexpected desktop entry content:\n%s", string(data))
	}

	if err := SetEnabled(false, ""); err != nil {
		t.Fatalf("SetEnabled(false): %v", err)
	}
	on, err = Enabled()
	if err != nil || on {
		t.Fatalf("expected disabled after removal, got on=%v err=%v", on, err)
	}
}
