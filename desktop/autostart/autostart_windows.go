//go:build windows

// Package autostart manages launching Easy Tailcat automatically at login
// (minimized into the system tray).
package autostart

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const (
	runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	valueName  = "EasyTailcat"
)

// Supported reports whether login autostart is supported on the current OS.
func Supported() bool {
	return true
}

// Enabled checks whether Easy Tailcat is registered in HKCU\...\Run.
func Enabled() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer k.Close()

	val, _, err := k.GetStringValue(valueName)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return strings.TrimSpace(val) != "", nil
}

// SetEnabled enables or disables automatic startup on Windows login.
// When enabled, Easy Tailcat is registered with "--minimized" so it starts
// directly inside the system tray without popping up a window.
func SetEnabled(enabled bool, configDir string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return fmt.Errorf("open windows startup registry key: %w", err)
	}
	defer k.Close()

	if !enabled {
		err := k.DeleteValue(valueName)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	cmd := fmt.Sprintf(`"%s" --minimized`, exePath)
	if strings.TrimSpace(configDir) != "" {
		cmd += fmt.Sprintf(` --config-dir "%s"`, strings.TrimSpace(configDir))
	}
	return k.SetStringValue(valueName, cmd)
}
