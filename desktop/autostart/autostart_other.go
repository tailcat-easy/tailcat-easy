//go:build !windows && !linux

package autostart

import "errors"

// Supported reports whether login autostart is supported on the current OS.
func Supported() bool {
	return false
}

// Enabled reports false on unsupported platforms.
func Enabled() (bool, error) {
	return false, nil
}

// SetEnabled returns an unsupported error on non-Windows/Linux platforms.
func SetEnabled(enabled bool, configDir string) error {
	return errors.New("login autostart is not implemented on this platform yet")
}
