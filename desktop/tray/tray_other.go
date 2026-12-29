//go:build !windows

// Package tray provides a signal-driven lifecycle controller on non-Windows
// platforms so the desktop GUI server runs cleanly without GTK/CGO.
package tray

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// State captures the live status displayed inside the system tray menu.
type State struct {
	Mode                 string // "server" or "client"
	Language             string // "", "en", "zh-CN", or "zh-TW"
	ServerRunning        bool
	ExitNodeEnabled      bool
	RemoteControlEnabled bool
	ForceDERP            bool
	AutostartOn          bool
	ActiveForwards       int
	SOCKSRunning         bool
	ConnectedPeers       int
}

// Callbacks connects lifecycle events to the Easy Tailcat desktop controller.
type Callbacks struct {
	OnReady              func()
	OnOpenWindow         func()
	OnToggleExitNode     func()
	OnRemoteControlClick func()
	OnToggleForceDERP    func()
	OnToggleAutostart    func()
	OnQuitRequest        func() bool
	OnQuit               func()
	GetState             func() State
}

// Controller manages lifecycle shutdown on non-Windows platforms.
type Controller struct {
	cb   Callbacks
	once sync.Once
	done chan struct{}
}

// New creates a lifecycle Controller.
func New(cb Callbacks) *Controller {
	return &Controller{
		cb:   cb,
		done: make(chan struct{}),
	}
}

// Run blocks until Quit is called or SIGINT/SIGTERM is received.
func (c *Controller) Run() {
	if c.cb.OnReady != nil {
		go c.cb.OnReady()
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	select {
	case <-sigCh:
	case <-c.done:
	}

	if c.cb.OnQuit != nil {
		c.cb.OnQuit()
	}
}

// Quit signals Run to exit cleanly.
func (c *Controller) Quit() {
	c.once.Do(func() {
		close(c.done)
	})
}

// Sync is a no-op when running without a native tray icon.
func (c *Controller) Sync(st State) {}
