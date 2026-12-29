package app

import (
	"context"
	"strings"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/desktop/autostart"
)

// StartServer starts this device's persistent Tailcat server.
func (c *Controller) StartServer(ctx context.Context) (string, error) {
	defer c.notifyTray()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	if err := c.closeCtx.Err(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	c.stopClientsLocked()
	startCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.closeCtx, cancel)
	defer stop()
	c.mu.Lock()
	c.serverStartCancel = cancel
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.serverStartCancel = nil
		c.mu.Unlock()
	}()
	addr, err := c.node.StartServer(startCtx)
	if err != nil {
		c.appendLog("server start failed: %v", err)
		return "", err
	}
	c.appendLog("server started (listening via DERP/WireGuard)")
	return addr, nil
}

// StopServer stops this device's Tailcat server.
func (c *Controller) StopServer() error {
	c.cancelStartupServer()
	c.cancelServerStart()
	defer c.notifyTray()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	c.cancelStartupServer()
	err := c.node.StopServer()
	if err != nil {
		c.appendLog("server stop error: %v", err)
		return err
	}
	c.appendLog("server stopped")
	return nil
}

// ToggleExitNode flips Settings.EnableExitNode.
func (c *Controller) ToggleExitNode() error {
	var next bool
	err := c.node.Store().UpdateSettings(func(s *store.Settings) {
		s.EnableExitNode = !s.EnableExitNode
		next = s.EnableExitNode
	})
	if err == nil {
		c.node.Server().EnforcePolicy()
		c.appendLog("exit node provider set to %v", next)
		c.notifyTray()
	}
	return err
}

// SetRemoteControl updates the opt-in AllowRemoteControl master switch.
func (c *Controller) SetRemoteControl(enabled bool) error {
	err := c.node.Store().UpdateSettings(func(s *store.Settings) {
		s.AllowRemoteControl = enabled
	})
	if err == nil {
		c.node.Server().EnforcePolicy()
		if enabled {
			c.appendLog("WARNING: opt-in remote control ENABLED (authorized clients/AI may run commands and access files)")
		} else {
			c.appendLog("remote control disabled")
		}
		c.notifyTray()
	}
	return err
}

// SetForceDERP updates the opt-in "no direct UDP / DERP-only" mode and
// reconfigures active Tailcat engines seamlessly.
func (c *Controller) SetForceDERP(ctx context.Context, enabled bool) error {
	defer c.notifyTray()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	if err := c.closeCtx.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	opCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.closeCtx, cancel)
	defer stop()
	c.mu.Lock()
	c.serverStartCancel = cancel
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.serverStartCancel = nil
		c.mu.Unlock()
	}()
	if err := c.node.SetForceDERP(opCtx, enabled); err != nil {
		c.appendLog("force-derp update failed: %v", err)
		return err
	}
	if c.closeCtx.Err() != nil || c.node.Store().Snapshot().Settings.Mode == "client" {
		_ = c.node.StopServer()
	}
	c.appendLog("force-derp (no direct UDP) set to %v", enabled)
	return nil
}

// ToggleForceDERP flips Settings.ForceDERP from the system tray.
func (c *Controller) ToggleForceDERP() error {
	cur := c.node.Store().Snapshot().Settings.ForceDERP
	ctx, cancel := context.WithTimeout(c.closeCtx, 30*time.Second)
	defer cancel()
	return c.SetForceDERP(ctx, !cur)
}

// SetCustomDERP validates, persists, and applies a direct single self-hosted
// DERP node setting (or clears it when addr is empty).
func (c *Controller) SetCustomDERP(ctx context.Context, addr string, stunPort int, insecure bool) error {
	defer c.notifyTray()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	if err := c.closeCtx.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	opCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.closeCtx, cancel)
	defer stop()
	c.mu.Lock()
	c.serverStartCancel = cancel
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.serverStartCancel = nil
		c.mu.Unlock()
	}()
	if err := c.node.SetCustomDERP(opCtx, addr, stunPort, insecure); err != nil {
		c.appendLog("custom DERP update failed: %v", err)
		return err
	}
	if c.closeCtx.Err() != nil || c.node.Store().Snapshot().Settings.Mode == "client" {
		_ = c.node.StopServer()
	}
	if strings.TrimSpace(addr) == "" {
		c.appendLog("custom single DERP cleared (using DERP map)")
	} else {
		c.appendLog("custom single DERP set to %s (stun=%d insecure=%v)", strings.TrimSpace(addr), stunPort, insecure)
	}
	return nil
}

// SetAutostart toggles OS login/boot autostart (minimized to system tray on
// desktop, BootReceiver background service on Android).
func (c *Controller) SetAutostart(enabled bool) error {
	if c.androidMode {
		if err := c.node.Store().UpdateSettings(func(s *store.Settings) {
			s.AutoStartOnBoot = enabled
		}); err != nil {
			c.appendLog("android boot autostart update failed: %v", err)
			return err
		}
		c.appendLog("android boot autostart set to %v", enabled)
		c.notifyTray()
		return nil
	}
	if err := autostart.SetEnabled(enabled, c.customCfgDir); err != nil {
		c.appendLog("autostart update failed: %v", err)
		return err
	}
	c.appendLog("login autostart (system tray) set to %v", enabled)
	c.notifyTray()
	return nil
}

// ToggleAutostart flips the OS login/boot autostart setting.
func (c *Controller) ToggleAutostart() error {
	cur := c.autostartEnabled(c.node.Store().Snapshot())
	return c.SetAutostart(!cur)
}
