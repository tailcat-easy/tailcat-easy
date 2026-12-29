package app

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
)

// StartForward starts a client-side local TCP port forward to peerName (either
// a peer service port or an arbitrary IP:port via the peer's Exit Node) and
// optionally saves it for future auto-start.
func (c *Controller) StartForward(peerName, localAddr string, remotePort uint16, remoteTarget string, save, autoStart bool) (*ActiveForward, error) {
	defer c.notifyTray()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	return c.startForwardLocked(peerName, localAddr, remotePort, remoteTarget, save, autoStart)
}

func (c *Controller) startForwardLocked(peerName, localAddr string, remotePort uint16, remoteTarget string, save, autoStart bool) (*ActiveForward, error) {
	if err := c.closeCtx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(localAddr) == "" {
		if remotePort > 0 {
			localAddr = fmt.Sprintf("127.0.0.1:%d", remotePort)
		} else {
			localAddr = "127.0.0.1:0"
		}
	}

	fwdCtx, cancel := context.WithCancel(c.closeCtx)
	var (
		h   *tunnel.ForwardHandle
		err error
	)
	if strings.TrimSpace(remoteTarget) != "" {
		ap, parseErr := netip.ParseAddrPort(strings.TrimSpace(remoteTarget))
		if parseErr != nil {
			cancel()
			return nil, fmt.Errorf("invalid remote target %q (expected IP:port): %w", remoteTarget, parseErr)
		}
		h, err = c.node.ForwardTCPTarget(fwdCtx, peerName, localAddr, ap)
	} else {
		h, err = c.node.ForwardTCP(fwdCtx, peerName, localAddr, remotePort)
	}
	if err != nil {
		cancel()
		return nil, err
	}

	id := fmt.Sprintf("%s|%s|%d|%s", h.PeerName, h.LocalAddr, remotePort, strings.TrimSpace(remoteTarget))
	af := &ActiveForward{
		ID:           id,
		PeerName:     h.PeerName,
		LocalAddr:    h.LocalAddr,
		RemoteDesc:   h.RemoteDesc,
		RemotePort:   remotePort,
		RemoteTarget: strings.TrimSpace(remoteTarget),
		StartedAt:    time.Now().Format("15:04:05"),
		handle:       h,
		cancel:       cancel,
	}

	if save {
		if _, err := c.node.Store().UpsertSavedForward(store.SavedForward{
			PeerName:     h.PeerName,
			LocalAddr:    h.LocalAddr,
			RemotePort:   remotePort,
			RemoteTarget: strings.TrimSpace(remoteTarget),
			AutoStart:    autoStart,
		}); err != nil {
			cancel()
			_ = h.Close()
			return nil, fmt.Errorf("save forward: %w", err)
		}
	}

	c.cancelStartupServer()
	_ = c.node.StopServer()
	c.mu.Lock()
	if prev, ok := c.forwards[id]; ok {
		prev.cancel()
		_ = prev.handle.Close()
	}
	c.forwards[id] = af
	c.mu.Unlock()

	c.appendLog("client forward started: %s -> %s", h.LocalAddr, h.RemoteDesc)

	return af, nil
}

// StopForward stops an active client port forward by ID.
func (c *Controller) StopForward(id string) bool {
	defer c.notifyTray()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	c.mu.Lock()
	af, ok := c.forwards[id]
	if ok {
		delete(c.forwards, id)
	}
	c.mu.Unlock()
	if !ok {
		return false
	}
	af.cancel()
	_ = af.handle.Close()
	c.appendLog("client forward stopped: %s -> %s", af.LocalAddr, af.RemoteDesc)

	return true
}

// StartSOCKS starts (or restarts) the local multi-peer + Exit Node SOCKS5 proxy.
func (c *Controller) StartSOCKS(listenAddr, exitPeer string, remoteDNS bool) (ActiveSOCKS, error) {
	return c.startSOCKS(listenAddr, exitPeer, remoteDNS, false)
}

func (c *Controller) startSOCKS(listenAddr, exitPeer string, remoteDNS, save bool) (ActiveSOCKS, error) {
	defer c.notifyTray()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	return c.startSOCKSLocked(listenAddr, exitPeer, remoteDNS, save)
}

func (c *Controller) startSOCKSLocked(listenAddr, exitPeer string, remoteDNS, save bool) (ActiveSOCKS, error) {
	opts := tunnel.SOCKS5Options{ListenAddr: listenAddr, ExitPeer: strings.TrimSpace(exitPeer), RemoteDNS: remoteDNS}
	var persist func(string) error
	if save {
		persist = func(addr string) error {
			return c.node.Store().UpdateSettings(func(s *store.Settings) {
				s.AutoStartSOCKS = true
				s.SOCKSListenAddr = addr
				s.DefaultExitPeer = opts.ExitPeer
				s.SOCKSRemoteDNS = remoteDNS
			})
		}
	}
	h, err := c.node.Clients().ReplaceSOCKS5(c.closeCtx, c.socksHandle, opts, persist)
	if err != nil {
		return ActiveSOCKS{}, err
	}
	c.cancelStartupServer()
	_ = c.node.StopServer()
	c.socksHandle = h
	meta := ActiveSOCKS{Running: true, ListenAddr: h.ListenAddr, ExitPeer: h.ExitPeer, RemoteDNS: remoteDNS}
	c.mu.Lock()
	c.socksMeta = meta
	c.mu.Unlock()
	c.appendLog("SOCKS5 proxy running at socks5h://%s (exit=%q)", h.ListenAddr, h.ExitPeer)
	return meta, nil
}

// StopSOCKS stops the local SOCKS5 proxy if running.
func (c *Controller) StopSOCKS() {
	c.clientMu.Lock()
	c.stopSOCKSLocked()
	c.clientMu.Unlock()
	c.notifyTray()
}

func (c *Controller) stopSOCKSLocked() {
	if c.socksHandle == nil {
		return
	}
	_ = c.socksHandle.Close()
	c.socksHandle = nil
	c.mu.Lock()
	c.socksMeta = ActiveSOCKS{}
	c.mu.Unlock()
	c.appendLog("SOCKS5 proxy stopped")
}

func (c *Controller) updatePeerPolicy(id string, req node.PeerPolicyPatch) (*store.Peer, error) {
	defer c.notifyTray()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	activeTUN := c.node.ActiveExitTUNPeer()
	peer, err := c.node.UpdatePeerPolicy(id, req)
	if err != nil {
		return nil, err
	}
	c.node.Server().EnforcePolicy()
	if !peer.Policy.Enabled && activeTUN == peer.Name {
		if c.tunSrv != nil {
			c.tunSrv.StopActiveTUN()
		} else {
			_ = c.node.StopExitTUN()
		}
	}
	return peer, nil
}

func (c *Controller) renamePeer(id, name string) (*store.Peer, error) {
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	_, _ = c.node.Store().ReloadIfChanged()
	old, err := c.node.Store().FindPeer(id)
	if err != nil {
		return nil, err
	}
	p, err := c.node.RenamePeer(old.NodePublicKey, name)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, f := range c.forwards {
		if f.PeerName == old.Name {
			updated := *f
			updated.PeerName = p.Name
			updated.RemoteDesc = strings.Replace(f.RemoteDesc, old.Name, p.Name, 1)
			c.forwards[key] = &updated
		}
	}
	if c.socksMeta.ExitPeer == old.Name {
		c.socksMeta.ExitPeer = p.Name
	}
	return p, nil
}

func (c *Controller) revokePeer(id string) (*store.Peer, error) {
	defer c.notifyTray()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	activeTUN := c.node.ActiveExitTUNPeer()
	p, err := c.node.RevokePeer(id)
	if err != nil {
		return nil, err
	}
	if activeTUN == p.Name && c.tunSrv != nil {
		c.tunSrv.StopActiveTUN()
	}
	c.mu.Lock()
	var stopped []*ActiveForward
	for key, f := range c.forwards {
		if f.PeerName == p.Name {
			delete(c.forwards, key)
			stopped = append(stopped, f)
		}
	}
	stopSOCKS := c.socksMeta.ExitPeer == p.Name
	c.mu.Unlock()
	for _, f := range stopped {
		f.cancel()
		_ = f.handle.Close()
	}
	if stopSOCKS {
		c.stopSOCKSLocked()
	}
	return p, nil
}
