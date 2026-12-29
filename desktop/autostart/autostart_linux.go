//go:build linux

// Package autostart manages launching Easy Tailcat automatically at login
// (minimized into the system tray).
package autostart

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Supported reports whether login autostart is supported on the current OS.
func Supported() bool {
	return runtime.GOOS != "android" && os.Getenv("EASY_TAILCAT_ANDROID") != "1"
}

func desktopFilePath() (string, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cfgDir, "autostart", "tailcat-easy.desktop"), nil
}

// Enabled checks whether the XDG autostart desktop entry exists.
func Enabled() (bool, error) {
	p, err := desktopFilePath()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// SetEnabled creates or removes the XDG autostart entry for Easy Tailcat.
func SetEnabled(enabled bool, configDir string) error {
	p, err := desktopFilePath()
	if err != nil {
		return err
	}
	if !enabled {
		err := os.Remove(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	execLine := fmt.Sprintf("%q --minimized", exePath)
	if strings.TrimSpace(configDir) != "" {
		execLine += fmt.Sprintf(" --config-dir %q", strings.TrimSpace(configDir))
	}
	content := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=Easy Tailcat
Comment=Account-free P2P tunneling and Exit Node over Tailcat
Exec=%s
Terminal=false
X-GNOME-Autostart-enabled=true
`, execLine)
	return os.WriteFile(p, []byte(content), 0o644)
}
