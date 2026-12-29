package app

import (
	"slices"
	"strings"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/desktop/autostart"
	"github.com/tailcat-easy/tailcat-easy/desktop/tray"
)

func (c *Controller) autostartSupported() bool {
	if c.androidMode {
		return true
	}
	return autostart.Supported()
}

func (c *Controller) autostartEnabled(snap store.State) bool {
	if c.androidMode {
		return snap.Settings.AutoStartOnBoot
	}
	on, _ := autostart.Enabled()
	return on
}

// TrayState builds a lightweight summary for the Windows system tray menu.
func (c *Controller) TrayState() tray.State {
	srv := c.node.Server().Status()
	snap := c.node.Store().Snapshot()
	autoOn := c.autostartEnabled(snap)

	c.mu.Lock()
	fwdCount := len(c.forwards)
	socksRun := c.socksMeta.Running
	c.mu.Unlock()

	mode := snap.Settings.Mode
	if mode != "client" {
		mode = "server"
	}

	return tray.State{
		Mode:                 mode,
		Language:             snap.Settings.Language,
		ServerRunning:        srv.Running,
		ExitNodeEnabled:      snap.Settings.EnableExitNode,
		RemoteControlEnabled: snap.Settings.AllowRemoteControl,
		ForceDERP:            snap.Settings.ForceDERP,
		AutostartOn:          autoOn,
		ActiveForwards:       fwdCount,
		SOCKSRunning:         socksRun,
		ConnectedPeers:       len(srv.ConnectedPeers),
	}
}

func (c *Controller) notifyTray() {
	c.mu.Lock()
	cb := c.onStateChange
	c.mu.Unlock()
	if cb != nil {
		cb(c.TrayState())
	}
}

// SnapshotState builds the complete StateResponse for the desktop UI.
func (c *Controller) SnapshotState() StateResponse {
	_, _ = c.node.Store().ReloadIfChanged()
	snap := c.node.Store().Snapshot()
	srv := c.node.Server().Status()
	autoOn := c.autostartEnabled(snap)

	c.mu.Lock()
	activeFwds := make([]ActiveForward, 0, len(c.forwards))
	for _, f := range c.forwards {
		activeFwds = append(activeFwds, ActiveForward{
			ID:           f.ID,
			PeerName:     f.PeerName,
			LocalAddr:    f.LocalAddr,
			RemoteDesc:   f.RemoteDesc,
			RemotePort:   f.RemotePort,
			RemoteTarget: f.RemoteTarget,
			StartedAt:    f.StartedAt,
		})
	}
	socks := c.socksMeta
	pairSt := c.pairingState
	pairSt.cancelFunc = nil
	c.mu.Unlock()

	c.logMu.Lock()
	logs := slices.Clone(c.logs)
	c.logMu.Unlock()

	slices.SortFunc(activeFwds, func(a, b ActiveForward) int {
		return strings.Compare(a.LocalAddr, b.LocalAddr)
	})

	peers := snap.Peers
	if peers == nil {
		peers = []*store.Peer{}
	}
	services := snap.Services
	for i := range services {
		services[i].Protocol = services[i].NormalizedProtocol()
	}
	if services == nil {
		services = []store.ServiceRule{}
	}
	savedFwds := snap.SavedForwards
	if savedFwds == nil {
		savedFwds = []store.SavedForward{}
	}

	settings := snap.Settings
	appLockEnabled := settings.AppPinHash != ""
	settings.AppPinHash = ""

	return StateResponse{
		Identity: PublicIdentity{
			DeviceName: snap.Identity.DeviceName,
			Platform:   snap.Identity.Platform,
			NodePublic: snap.Identity.NodePublic,
			LastAddr:   snap.Identity.LastAddr,
		},
		Settings:           settings,
		AppLockEnabled:     appLockEnabled,
		AndroidMode:        c.androidMode,
		ExitVPNPeer:        c.node.ActiveExitTUNPeer(),
		AutostartSupported: c.autostartSupported(),
		AutostartEnabled:   autoOn,
		ConfigPath:         c.node.Store().Path(),
		Server:             srv,
		Peers:              peers,
		Services:           services,
		SavedForwards:      savedFwds,
		ActiveForwards:     activeFwds,
		SOCKS:              socks,
		Pairing:            pairSt,
		Logs:               logs,
	}
}
