package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
)

// SetMode switches this machine strictly between "server" and "client" (XOR).
// Switching to "server" tears down all active client forwards and SOCKS5;
// switching to "client" stops the Tailcat server listener.
func (c *Controller) SetMode(mode string) error {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "server" && mode != "client" {
		return fmt.Errorf("invalid mode %q (expected server or client)", mode)
	}

	c.CancelHostPairing()
	if mode == "client" {
		c.cancelStartupServer()
		c.cancelServerStart()
	}
	defer c.notifyTray()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	if err := c.closeCtx.Err(); err != nil {
		return err
	}
	if err := c.node.Store().UpdateSettings(func(s *store.Settings) {
		s.Mode = mode
		if mode == "server" {
			s.AutoStartServer = true
		}
	}); err != nil {
		return err
	}

	if mode == "server" {
		c.stopClientsLocked()
		c.startServerAutoLoop()
	} else {
		c.cancelStartupServer()
		_ = c.node.StopServer()
	}
	c.appendLog("mode switched to %s", mode)
	return nil
}

// NotifyNetworkReady wakes any pending startup server retry loop (for example
// when Android's network/DNS comes online shortly after device boot).
func (c *Controller) NotifyNetworkReady() {
	select {
	case c.netReadyCh <- struct{}{}:
	default:
	}
}

// OnNetworkChanged is called when Android detects a switch or recovery of the
// underlying internet network (e.g. Wi-Fi <-> cellular). Because Android
// SELinux blocks Go's netlink route monitor, we debounce and refresh the
// server listener so DERP/WireGuard rebinds cleanly on the new interface.
func (c *Controller) OnNetworkChanged() {
	c.NotifyNetworkReady()
	if c.closeCtx.Err() != nil {
		return
	}
	if c.node.Store().Snapshot().Settings.Mode == "client" {
		return
	}
	c.mu.Lock()
	if c.closeCtx.Err() != nil {
		c.mu.Unlock()
		return
	}
	if c.netReconnectTimer != nil {
		c.netReconnectTimer.Stop()
	}
	c.netReconnectTimer = time.AfterFunc(2*time.Second, func() {
		if c.closeCtx.Err() != nil {
			return
		}
		c.clientMu.Lock()
		if c.closeCtx.Err() != nil || c.node.Store().Snapshot().Settings.Mode == "client" {
			c.clientMu.Unlock()
			return
		}
		if c.node.Server().Status().Running {
			c.appendLog("network changed; reconnecting server")
			_ = c.node.StopServer()
		}
		c.startServerAutoLoop()
		c.clientMu.Unlock()
	})
	c.mu.Unlock()
}

func (c *Controller) startServerAutoLoop() {
	c.mu.Lock()
	if c.closeCtx.Err() != nil {
		c.mu.Unlock()
		return
	}
	prevCancel := c.startupSrvCancel
	t := c.netReconnectTimer
	c.netReconnectTimer = nil
	loopCtx, loopCancel := context.WithCancel(c.closeCtx)
	c.startupSrvCancel = loopCancel
	c.startupSrvGen++
	gen := c.startupSrvGen
	c.mu.Unlock()

	if t != nil {
		t.Stop()
	}
	if prevCancel != nil {
		prevCancel()
	}
	go c.autoStartServerLoop(loopCtx, loopCancel, gen)
}

func (c *Controller) cancelStartupServer() {
	c.mu.Lock()
	cancel := c.startupSrvCancel
	c.startupSrvCancel = nil
	c.startupSrvGen++
	t := c.netReconnectTimer
	c.netReconnectTimer = nil
	c.mu.Unlock()
	if t != nil {
		t.Stop()
	}
	if cancel != nil {
		cancel()
	}
}

func (c *Controller) cancelServerStart() {
	c.mu.Lock()
	cancel := c.serverStartCancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// StopAllClientTunnels stops all active client port forwards, SOCKS5 proxy, and
// any active Android Exit VPN TUN bridge.
func (c *Controller) StopAllClientTunnels() {
	c.clientMu.Lock()
	c.stopClientsLocked()
	c.clientMu.Unlock()
	c.notifyTray()
}

func (c *Controller) stopClientsLocked() {
	if c.tunSrv != nil {
		c.tunSrv.StopActiveTUN()
	} else {
		_ = c.node.StopExitTUN()
	}
	c.stopSOCKSLocked()
	c.mu.Lock()
	fwds := make([]*ActiveForward, 0, len(c.forwards))
	for id, f := range c.forwards {
		fwds = append(fwds, f)
		delete(c.forwards, id)
	}
	c.mu.Unlock()
	for _, f := range fwds {
		f.cancel()
		_ = f.handle.Close()
	}
}

// ApplyStartupPolicies starts ONLY the active mode's background services
// according to persisted Settings (Server XOR Client).
func (c *Controller) ApplyStartupPolicies() {
	defer c.notifyTray()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	if c.closeCtx.Err() != nil {
		return
	}
	snap := c.node.Store().Snapshot()

	if snap.Settings.Mode != "client" {
		// In Server mode only explicitly paired & authorized peers are allowed,
		// so the server always runs automatically without a separate power toggle.
		c.startServerAutoLoop()
		return
	}

	// Local binds do not need a network handshake. Finish them before returning
	// so queued startup work cannot outlive a subsequent stop or mode change.
	for _, sf := range snap.SavedForwards {
		if sf.AutoStart {
			if _, err := c.startForwardLocked(sf.PeerName, sf.LocalAddr, sf.RemotePort, sf.RemoteTarget, false, false); err != nil {
				c.appendLog("auto-start forward %s -> %s failed: %v", sf.LocalAddr, sf.PeerName, err)
			}
		}
	}
	if snap.Settings.AutoStartSOCKS {
		if _, err := c.startSOCKSLocked(snap.Settings.SOCKSListenAddr, snap.Settings.DefaultExitPeer, snap.Settings.SOCKSRemoteDNS, false); err != nil {
			c.appendLog("auto-start SOCKS5 failed: %v", err)
		}
	}
}

// autoStartServerLoop brings up the server on startup and retries with backoff
// if the network/DNS is not yet ready (common right after Android boot).
func (c *Controller) autoStartServerLoop(ctx context.Context, loopCancel context.CancelFunc, gen uint64) {
	defer func() {
		loopCancel()
		c.mu.Lock()
		if c.startupSrvGen == gen {
			c.startupSrvCancel = nil
		}
		c.mu.Unlock()
	}()
	backoffs := []time.Duration{
		3 * time.Second,
		5 * time.Second,
		10 * time.Second,
		20 * time.Second,
		30 * time.Second,
	}
	const maxAttempts = 12
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return
		}
		snap := c.node.Store().Snapshot()
		if snap.Settings.Mode == "client" {
			return
		}
		if c.node.Server().Status().Running {
			return
		}
		attemptCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := c.StartServer(attemptCtx)
		cancel()
		if err == nil || ctx.Err() != nil {
			return
		}
		delay := backoffs[min(attempt, len(backoffs)-1)]
		c.appendLog("auto-start server failed (attempt %d/%d, retrying in %s): %v", attempt+1, maxAttempts, delay, err)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-c.netReadyCh:
			timer.Stop()
		case <-timer.C:
		}
	}
}
