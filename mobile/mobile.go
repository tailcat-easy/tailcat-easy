// Package mobile exposes a gomobile-bind compatible Go API for Easy Tailcat
// so Android (Kotlin/Java via AAR) and iOS (Swift via XCFramework) apps share
// the exact same pairing, multi-peer Tailcat tunnel, and Exit Node core.
//
// All exported signatures strictly use gomobile-supported types (primitives,
// strings, errors, and simple callback interfaces).
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
)

// PairingCallback receives asynchronous notifications while hosting a
// short-code Wormhole pairing session (e.g. displaying "12-483920" in the UI).
type PairingCallback interface {
	OnCode(code string)
}

// Engine wraps core/node.Node with a mobile-friendly lifecycle and JSON API.
type Engine struct {
	node     *node.Node
	lifetime context.Context
	cancel   context.CancelFunc

	mu         sync.Mutex
	closed     bool
	proxyCtx   context.Context
	proxyStop  context.CancelFunc
	forwards   []*tunnel.ForwardHandle
	socksProxy *tunnel.SOCKS5Handle
}

// NewEngine initializes (or opens) the persistent Easy Tailcat store in dataDir.
func NewEngine(dataDir, deviceName, platform string) (*Engine, error) {
	st, err := store.Open(dataDir)
	if err != nil {
		return nil, err
	}
	if deviceName != "" || platform != "" {
		if err := st.SetIdentityMeta(deviceName, platform); err != nil {
			return nil, err
		}
	}
	n := node.New(st, node.Options{})
	life, stop := context.WithCancel(context.Background())
	ctx, cancel := context.WithCancel(life)
	return &Engine{
		node:      n,
		lifetime:  life,
		cancel:    stop,
		proxyCtx:  ctx,
		proxyStop: cancel,
	}, nil
}

func (e *Engine) checkOpen() error {
	e.mu.Lock()
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return context.Canceled
	}
	return e.lifetime.Err()
}

// ConfigureRelays overrides the Wormhole mailbox server URL and/or Tailcat DERP map URL.
func (e *Engine) ConfigureRelays(rendezvousURL, derpMapURL string) error {
	return e.node.Store().UpdateSettings(func(s *store.Settings) {
		if strings.TrimSpace(rendezvousURL) != "" {
			s.RendezvousURL = strings.TrimSpace(rendezvousURL)
		}
		if strings.TrimSpace(derpMapURL) != "" {
			s.DERPMapURL = strings.TrimSpace(derpMapURL)
		}
	})
}

// ConfigureCustomDERP sets (or clears when addr is empty) a direct single
// self-hosted DERP node ("host[:port]" or "ip[:port]") without requiring an
// external derpmap.json. stunPort: 0 = default 3478, -1 = disable STUN.
func (e *Engine) ConfigureCustomDERP(addr string, stunPort int, insecure bool) error {
	if err := e.checkOpen(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(e.lifetime, 30*time.Second)
	defer cancel()
	return e.node.SetCustomDERP(ctx, addr, stunPort, insecure)
}

// SetExitNodeEnabled toggles whether this device offers Exit Node routing
// (TCP + UDP) to authorized paired peers. On Android, acting as an Exit Node
// provider requires only a Foreground Service and does NOT occupy VpnService.
func (e *Engine) SetExitNodeEnabled(enabled bool) error {
	if err := e.node.Store().UpdateSettings(func(s *store.Settings) {
		s.EnableExitNode = enabled
	}); err != nil {
		return err
	}
	if !enabled {
		e.node.Server().EnforcePolicy()
	}
	return nil
}

// SetForceDERP toggles the opt-in "no direct UDP / DERP-only" mode for both
// Server and Client connections. When enabled, direct P2P UDP hole-punching
// is completely disabled and 100% of WireGuard traffic flows through DERP.
func (e *Engine) SetForceDERP(enabled bool) error {
	if err := e.checkOpen(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(e.lifetime, 30*time.Second)
	defer cancel()
	return e.node.SetForceDERP(ctx, enabled)
}

// ForceDERP reports whether DERP-only mode (no direct UDP) is enabled.
func (e *Engine) ForceDERP() bool {
	return e.node.Store().Snapshot().Settings.ForceDERP
}

// SetRestrictPorts controls whether this server limits paired peers to only
// explicitly listed services (true) or exposes all local ports by default (false).
func (e *Engine) SetRestrictPorts(restrict bool) error {
	if err := e.node.Store().UpdateSettings(func(s *store.Settings) {
		s.RestrictPorts = restrict
	}); err != nil {
		return err
	}
	if restrict {
		e.node.Server().EnforcePolicy()
	}
	return nil
}

// RestrictPorts reports whether the server restricts access to listed services only.
func (e *Engine) RestrictPorts() bool {
	return e.node.Store().Snapshot().Settings.RestrictPorts
}

// SetRemoteControlEnabled toggles the opt-in remote device control master switch
// (command execution and filesystem access by authorized clients/AI). Defaults to false.
func (e *Engine) SetRemoteControlEnabled(enabled bool) error {
	if err := e.node.Store().UpdateSettings(func(s *store.Settings) {
		s.AllowRemoteControl = enabled
	}); err != nil {
		return err
	}
	if !enabled {
		e.node.Server().EnforcePolicy()
	}
	return nil
}

// RemoteControlEnabled reports whether opt-in remote device control is enabled.
func (e *Engine) RemoteControlEnabled() bool {
	return e.node.Store().Snapshot().Settings.AllowRemoteControl
}

// SetPeerRemoteControl grants or revokes opt-in remote control permission for
// one specific paired peer.
func (e *Engine) SetPeerRemoteControl(nameOrKey string, allowed bool) error {
	_, err := e.node.UpdatePeerPolicy(nameOrKey, node.PeerPolicyPatch{AllowRemoteControl: &allowed})
	return err
}

// SetLanguage updates the persisted UI language ("", "en", "zh-CN", or "zh-TW").
func (e *Engine) SetLanguage(lang string) error {
	norm, ok := store.NormalizeLanguage(lang)
	if !ok {
		return fmt.Errorf("unsupported language %q (expected en, zh-CN, zh-TW, or auto)", lang)
	}
	return e.node.Store().UpdateSettings(func(s *store.Settings) {
		s.Language = norm
	})
}

// Language returns the persisted UI language code ("" means auto-detect).
func (e *Engine) Language() string {
	return e.node.Store().Snapshot().Settings.Language
}

// StartServer starts the persistent Tailcat server and returns its tc... address.
func (e *Engine) StartServer() (string, error) {
	if err := e.checkOpen(); err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(e.lifetime, 30*time.Second)
	defer cancel()
	return e.node.StartServer(ctx)
}

// StopServer shuts down the Tailcat server listener.
func (e *Engine) StopServer() error {
	return e.node.StopServer()
}

// StatusJSON returns the current server, identity, and active TUN exit-node status as JSON.
func (e *Engine) StatusJSON() (string, error) {
	st := e.node.Server().Status()
	payload := struct {
		tunnel.ServerStatus
		ActiveExitVPNPeer string `json:"active_exit_vpn_peer,omitempty"`
		PairedPeerCount   int    `json:"paired_peer_count"`
	}{
		ServerStatus:      st,
		ActiveExitVPNPeer: e.node.ActiveExitTUNPeer(),
		PairedPeerCount:   len(e.node.Store().ListPeers()),
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// StartPairing hosts a one-time short-code ("12-483920") Wormhole pairing
// session. cb.OnCode is called once the code is allocated. Returns the paired
// PeerOutcome encoded as JSON.
func (e *Engine) StartPairing(timeoutSec int, allowExitNode, allowExitLAN bool, cb PairingCallback) (string, error) {
	if err := e.lifetime.Err(); err != nil {
		return "", err
	}

	if timeoutSec <= 0 {
		timeoutSec = 300
	}
	ctx, cancel := context.WithTimeout(e.lifetime, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	var onCode func(string)
	if cb != nil {
		onCode = cb.OnCode
	}
	out, err := e.node.PairHost(ctx, node.PairOptions{
		GrantExitNode:       allowExitNode,
		GrantExitLAN:        allowExitLAN,
		AdvertiseServerAddr: true,
		OnCode:              onCode,
	})
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// JoinPairing joins a short-code ("12-483920") pairing session hosted by
// another device. May be called repeatedly with different hosts for multi-pairing.
// Returns the paired PeerOutcome encoded as JSON.
func (e *Engine) JoinPairing(code string, timeoutSec int, alias string, advertiseServer bool) (string, error) {
	if err := e.lifetime.Err(); err != nil {
		return "", err
	}

	if timeoutSec <= 0 {
		timeoutSec = 300
	}
	ctx, cancel := context.WithTimeout(e.lifetime, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	out, err := e.node.PairJoin(ctx, code, node.PairOptions{
		Alias:               alias,
		AdvertiseServerAddr: advertiseServer,
	})
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ListPeersJSON returns all paired devices as a JSON array.
func (e *Engine) ListPeersJSON() (string, error) {
	b, err := json.Marshal(e.node.Store().ListPeers())
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// UpdatePeerPolicy updates access permissions for a specific paired peer.
// allowedPortsCSV is an optional comma-separated list of ports (e.g. "8022,5900")
// used when allowAllServices is false.
func (e *Engine) UpdatePeerPolicy(nameOrKey string, enabled, allowExitNode, allowExitLAN, allowAllServices bool, allowedPortsCSV string) error {
	ports, err := store.ParsePortsCSV(allowedPortsCSV)
	if err != nil {
		return err
	}
	_, err = e.node.UpdatePeerPolicy(nameOrKey, node.PeerPolicyPatch{
		Enabled: &enabled, AllowExitNode: &allowExitNode, AllowExitLAN: &allowExitLAN,
		AllowAllServices: &allowAllServices, AllowedPorts: &ports,
	})
	return err
}

// RevokePeer removes a paired peer and immediately drops any active connection.
func (e *Engine) RevokePeer(nameOrKey string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, err := e.node.RevokePeer(nameOrKey)
	if err != nil {
		return err
	}
	kept := e.forwards[:0]
	for _, h := range e.forwards {
		if h.PeerName == p.Name {
			_ = h.Close()
		} else {
			kept = append(kept, h)
		}
	}
	clear(e.forwards[len(kept):])
	e.forwards = kept
	if e.socksProxy != nil && e.socksProxy.ExitPeer == p.Name {
		_ = e.socksProxy.Close()
		e.socksProxy = nil
	}
	return nil
}

// UpsertService adds or updates an exposed local or LAN service rule.
func (e *Engine) UpsertService(name string, listenPort int, target, protocol string, enabled bool) error {
	if listenPort <= 0 || listenPort > 65535 {
		return fmt.Errorf("invalid listen port: %d", listenPort)
	}
	if err := e.node.Store().UpsertService(store.ServiceRule{
		Name:       name,
		ListenPort: uint16(listenPort),
		Target:     target,
		Protocol:   protocol,
		Enabled:    enabled,
	}); err != nil {
		return err
	}
	e.node.Server().EnforcePolicy()
	return nil
}

// RemoveService removes an exposed service rule by name or port string.
func (e *Engine) RemoveService(nameOrPort string) (bool, error) {
	removed, err := e.node.Store().RemoveService(nameOrPort)
	if err != nil {
		return false, err
	}
	if removed {
		e.node.Server().EnforcePolicy()
	}
	return removed, nil
}

// ListServicesJSON returns all configured service rules as a JSON array.
func (e *Engine) ListServicesJSON() (string, error) {
	b, err := json.Marshal(e.node.Store().ListServices())
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// StartForward binds a local TCP port (e.g. "127.0.0.1:8022") and forwards it
// to remotePort on the named paired peer. Returns the bound local address.
func (e *Engine) StartForward(peerName, localAddr string, remotePort int) (string, error) {
	if remotePort <= 0 || remotePort > 65535 {
		return "", fmt.Errorf("invalid remote port: %d", remotePort)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return "", context.Canceled
	}
	ctx := e.proxyCtx

	h, err := e.node.ForwardTCP(ctx, peerName, localAddr, uint16(remotePort))
	if err != nil {
		return "", err
	}
	e.forwards = append(e.forwards, h)
	return h.LocalAddr, nil
}

// StartSOCKS5 starts a local multi-peer + exit-node SOCKS5 proxy and returns
// the bound listen address (e.g. "127.0.0.1:1080").
func (e *Engine) StartSOCKS5(listenAddr, exitPeer string, remoteDNS bool) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return "", context.Canceled
	}
	h, err := e.node.Clients().ReplaceSOCKS5(e.proxyCtx, e.socksProxy, tunnel.SOCKS5Options{
		ListenAddr: listenAddr, ExitPeer: exitPeer, RemoteDNS: remoteDNS,
	}, nil)
	if err != nil {
		return "", err
	}
	e.socksProxy = h
	return h.ListenAddr, nil
}

// StopClientProxies closes all local forwarders and the local SOCKS5 proxy.
func (e *Engine) StopClientProxies() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.stopProxiesLocked()
	e.proxyCtx, e.proxyStop = context.WithCancel(e.lifetime)
}

func (e *Engine) stopProxiesLocked() {
	for _, f := range e.forwards {
		_ = f.Close()
	}
	e.forwards = nil
	if e.socksProxy != nil {
		_ = e.socksProxy.Close()
		e.socksProxy = nil
	}
	e.proxyStop()
}

// StartExitVPN attaches an Android VpnService TUN file descriptor (detached
// from ParcelFileDescriptor) to route whole-device TCP/UDP/DNS traffic through
// peerName's Tailcat exit node. Callers on Android MUST exclude this app's
// package via VpnService.Builder.addDisallowedApplication(packageName).
func (e *Engine) StartExitVPN(peerName string, tunFD int, mtu int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return context.Canceled
	}

	if mtu < 0 || uint64(mtu) > math.MaxUint32 {
		return errors.New("mtu out of range")
	}
	return e.node.StartExitTUN(peerName, tunFD, uint32(mtu))
}

// StopExitVPN stops the active TUN exit-node bridge.
func (e *Engine) StopExitVPN() error {
	return e.node.StopExitTUN()
}

// ActiveExitVPNPeer returns the peer currently serving whole-device Exit VPN,
// or an empty string if inactive.
func (e *Engine) ActiveExitVPNPeer() string {
	return e.node.ActiveExitTUNPeer()
}

// Close tears down all listeners, proxies, TUN bridges, and Tailcat connections.
func (e *Engine) Close() error {
	e.cancel()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	e.stopProxiesLocked()
	return e.node.Close()
}
