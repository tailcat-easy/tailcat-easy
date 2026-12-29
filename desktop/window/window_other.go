//go:build !windows

// Package window manages opening the Easy Tailcat UI on non-Windows systems.
package window

import (
	"log"
	"os/exec"
	"runtime"
	"sync"
)

// Manager opens the local Easy Tailcat UI URL in the default browser on
// Linux/macOS (without requiring GTK or CGO).
type Manager struct {
	debug bool

	mu      sync.Mutex
	onClose func()
}

// NewManager creates a cross-platform window manager.
func NewManager(debug bool) *Manager {
	return &Manager{debug: debug}
}

// SetOnClose registers a callback invoked when a native window closes.
// External browsers do not report close events, so this is stored for API parity.
func (m *Manager) SetOnClose(fn func()) {
	m.mu.Lock()
	m.onClose = fn
	m.mu.Unlock()
}

func browserCommandFor(goos, targetURL string) (string, []string) {
	switch goos {
	case "darwin":
		return "open", []string{targetURL}
	default:
		return "xdg-open", []string{targetURL}
	}
}

// Open launches targetURL in the OS default browser if available.
func (m *Manager) Open(targetURL string) {
	name, args := browserCommandFor(runtime.GOOS, targetURL)
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		log.Printf("easy-tailcat: open UI manually at %s (browser launch skipped: %v)", targetURL, err)
		return
	}
	go func() {
		_ = cmd.Wait()
	}()
}

// Close is a no-op when using an external browser.
func (m *Manager) Close() {}
