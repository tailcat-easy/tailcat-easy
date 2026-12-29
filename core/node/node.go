// Package node orchestrates Store, Pairing, Tailcat Server, ClientManager, and
// Android/Unix TUN Exit-Node bridging behind one unified Easy Tailcat engine.
package node

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/netip"
	"strings"
	"sync"

	"github.com/tailcat-easy/tailcat-easy/core/control"
	"github.com/tailcat-easy/tailcat-easy/core/pairing"
	"github.com/tailcat-easy/tailcat-easy/core/policy"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunbridge"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/logger"
)

// Options configures a Node coordinator.
type Options struct {
	RendezvousURL string
	DERPMapURL    string
	DERPRegion    *tailcfg.DERPRegion
	DERPRegionID  tailcfg.DERPRegionID
	ForceDERP     bool
	Logf          logger.Logf
}

// PairOptions customizes a Host or Join pairing operation.
type PairOptions struct {
	// Alias optionally overrides the remote device's self-reported DeviceName.
	Alias string
	// GrantExitNode grants the newly paired remote peer permission to use THIS
	// node as an Exit Node (if this node has EnableExitNode enabled).
	GrantExitNode bool
	// GrantExitLAN grants the newly paired remote peer LAN CIDR access when
	// using this node as an Exit Node.
	GrantExitLAN bool
	// GrantRemoteControl grants the newly paired remote peer opt-in permission
	// to run commands and read/write files on THIS node (requires
	// Settings.AllowRemoteControl to also be enabled). Defaults to false.
	GrantRemoteControl bool
	// AllowedPorts, when non-empty, restricts the newly paired peer to only
	// those exposed service ports instead of all exposed services.
	AllowedPorts []uint16
	// AdvertiseServerAddr controls whether this node resolves and shares its
	// own Tailcat server address during pairing (true by default for Host,
	// optional for Join so paired peers can even connect bidirectionally).
	AdvertiseServerAddr bool
	// CodeDigits sets numeric code length for Host (default 6 => "12-483920").
	CodeDigits int
	// OnCode receives the generated short code during Host pairing.
	OnCode func(code string)
	// VerifierOk optionally confirms the SPAKE2 verifier before exchanging keys.
	VerifierOk func(verifier string) bool
}

// PairOutcome describes the completed pairing session and saved Peer record.
type PairOutcome struct {
	Code     string      `json:"code"`
	Verifier string      `json:"verifier"`
	Peer     *store.Peer `json:"peer"`
}

// Node coordinates persistent state, multi-peer pairing, Tailcat server,
// multi-peer client tunnels, and optional TUN exit-node routing.
type Node struct {
	store   *store.Store
	policy  *policy.Engine
	server  *tunnel.Server
	clients *tunnel.ClientManager
	opts    Options
	logf    logger.Logf

	srvOpMu   sync.Mutex // serializes StartServer, StopServer, SetForceDERP, SetCustomDERP, Close
	srvCancMu sync.Mutex
	srvCancel context.CancelFunc
	srvClosed bool

	tunMu      sync.Mutex
	tunClosed  bool
	tunBridge  *tunbridge.Bridge
	tunPeer    string
	tunPeerKey string
}

type peerExitDialer struct {
	clients *tunnel.ClientManager
	peerKey string
}

func (d peerExitDialer) DialTCP(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
	return d.clients.DialTCP(ctx, d.peerKey, ap)
}

func (d peerExitDialer) DialUDP(ctx context.Context, ap netip.AddrPort) (tailcat.ConnPacketConn, error) {
	return d.clients.DialUDP(ctx, d.peerKey, ap)
}

// New creates a Node coordinator over st.
func New(st *store.Store, opts Options) *Node {
	logf := opts.Logf
	if logf == nil {
		logf = log.Printf
	}
	tunnel.ApplyForceDERP(opts.ForceDERP || st.Snapshot().Settings.ForceDERP)
	pol := policy.NewEngine(st)
	srv := tunnel.NewServer(st, tunnel.ServerOptions{
		Region:     opts.DERPRegion,
		RegionID:   opts.DERPRegionID,
		DERPMapURL: opts.DERPMapURL,
		ForceDERP:  opts.ForceDERP,
		Logf:       logf,
		Policy:     pol,
	})
	cli := tunnel.NewClientManager(st, tunnel.ClientOptions{
		DERPMapURL: opts.DERPMapURL,
		ForceDERP:  opts.ForceDERP,
		Logf:       logf,
	})
	return &Node{
		store:   st,
		policy:  pol,
		server:  srv,
		clients: cli,
		opts:    opts,
		logf:    logf,
	}
}

// Store returns the underlying persistent Store.
func (n *Node) Store() *store.Store { return n.store }

// Policy returns the policy Engine.
func (n *Node) Policy() *policy.Engine { return n.policy }

// Server returns the Tailcat Server wrapper.
func (n *Node) Server() *tunnel.Server { return n.server }

// Clients returns the multi-peer ClientManager.
func (n *Node) Clients() *tunnel.ClientManager { return n.clients }

func (n *Node) beginServerOp(ctx context.Context) (context.Context, func(), error) {
	n.srvCancMu.Lock()
	if n.srvClosed {
		n.srvCancMu.Unlock()
		return nil, nil, context.Canceled
	}
	if err := ctx.Err(); err != nil {
		n.srvCancMu.Unlock()
		return nil, nil, err
	}
	opCtx, opCancel := context.WithCancel(ctx)
	n.srvCancel = opCancel
	n.srvCancMu.Unlock()
	cleanup := func() {
		n.srvCancMu.Lock()
		n.srvCancel = nil
		n.srvCancMu.Unlock()
		opCancel()
	}
	return opCtx, cleanup, nil
}

// StartServer starts the persistent Tailcat server and returns its Tailcat address.
func (n *Node) StartServer(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	n.srvOpMu.Lock()
	defer n.srvOpMu.Unlock()

	opCtx, cleanup, err := n.beginServerOp(ctx)
	if err != nil {
		return "", err
	}
	defer cleanup()

	addr, err := n.server.Start(opCtx)
	if err != nil {
		return "", err
	}
	return string(addr), nil
}

// StopServer stops the Tailcat server if running (and cancels any in-flight StartServer).
func (n *Node) StopServer() error {
	n.srvCancMu.Lock()
	cancel := n.srvCancel
	n.srvCancMu.Unlock()
	if cancel != nil {
		cancel()
	}

	n.srvOpMu.Lock()
	defer n.srvOpMu.Unlock()
	return n.server.Close()
}

// SetForceDERP persists the opt-in "no direct UDP / DERP-only" setting and
// cleanly reconfigures active Tailcat transport engines (tearing down running
// Tailcat engines before flipping magicsock knobs, then seamlessly restarting
// the Server if it was running).
func (n *Node) SetForceDERP(ctx context.Context, enabled bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	n.srvOpMu.Lock()
	defer n.srvOpMu.Unlock()

	opCtx, cleanup, err := n.beginServerOp(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	if err := n.store.UpdateSettings(func(s *store.Settings) {
		s.ForceDERP = enabled
	}); err != nil {
		return err
	}

	wasRunning := n.server.Status().Running
	if wasRunning {
		_ = n.server.Close()
	}
	_ = n.clients.Close()

	tunnel.ApplyForceDERP(n.opts.ForceDERP || enabled)

	if wasRunning {
		if _, err := n.server.Start(opCtx); err != nil {
			return fmt.Errorf("restart server after toggling force-derp: %w", err)
		}
	}
	return nil
}

// SetCustomDERP validates and persists a direct single self-hosted DERP node
// (or clears it when addr is empty). When changed, it clears Identity.LastAddr
// atomically in the same store transaction so the Server does not stay pinned
// to a previous DERP region and seamlessly restarts the Server if running.
func (n *Node) SetCustomDERP(ctx context.Context, addr string, stunPort int, insecure bool) error {
	addr = strings.TrimSpace(addr)
	if addr != "" {
		if _, err := tunnel.ParseCustomDERP(addr, stunPort, insecure); err != nil {
			return err
		}
	} else {
		stunPort = 0
		insecure = false
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	n.srvOpMu.Lock()
	defer n.srvOpMu.Unlock()

	opCtx, cleanup, err := n.beginServerOp(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	changed, err := n.store.SetCustomDERP(addr, stunPort, insecure)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}

	_ = n.clients.Close()

	if n.server.Status().Running {
		_ = n.server.Close()
		if _, err := n.server.Start(opCtx); err != nil {
			return fmt.Errorf("restart server with updated custom DERP: %w", err)
		}
	}
	return nil
}

// PairHost starts a Wormhole short-code ("12-483920") pairing session as host,
// shares this node's Tailcat server address and public key, receives the remote
// peer's identity, and saves it into the multi-peer allowlist.
func (n *Node) PairHost(ctx context.Context, pOpts PairOptions) (*PairOutcome, error) {
	if err := store.ValidatePorts(pOpts.AllowedPorts); err != nil {
		return nil, err
	}
	localPayload, err := n.buildLocalPayload(ctx, true)
	if err != nil {
		return nil, err
	}

	res, err := pairing.Host(ctx, localPayload, pairing.Options{
		RendezvousURL: n.rendezvousURL(),
		CodeDigits:    pOpts.CodeDigits,
		OnCode:        pOpts.OnCode,
		VerifierOk:    pOpts.VerifierOk,
	})
	if err != nil {
		return nil, err
	}
	return n.savePairingResult(res, pOpts)
}

// PairJoin joins an existing Wormhole short-code ("12-483920") pairing session.
// A client may call PairJoin repeatedly with different hosts to pair with many
// remote devices concurrently (multi-pairing).
func (n *Node) PairJoin(ctx context.Context, code string, pOpts PairOptions) (*PairOutcome, error) {
	if err := store.ValidatePorts(pOpts.AllowedPorts); err != nil {
		return nil, err
	}
	localPayload, err := n.buildLocalPayload(ctx, pOpts.AdvertiseServerAddr)
	if err != nil {
		return nil, err
	}

	res, err := pairing.Join(ctx, code, localPayload, pairing.Options{
		RendezvousURL: n.rendezvousURL(),
		VerifierOk:    pOpts.VerifierOk,
	})
	if err != nil {
		return nil, err
	}
	return n.savePairingResult(res, pOpts)
}

// RenamePeer also updates the display name of a running TUN bridge.
func (n *Node) RenamePeer(id, name string) (*store.Peer, error) {
	_, _ = n.store.ReloadIfChanged()
	old, err := n.store.FindPeer(id)
	if err != nil {
		return nil, err
	}
	p, err := n.store.RenamePeer(old.NodePublicKey, name)
	if err != nil {
		return nil, err
	}
	n.tunMu.Lock()
	if n.tunPeerKey == p.NodePublicKey {
		n.tunPeer = p.Name
	}
	n.tunMu.Unlock()
	return p, nil
}

// RevokePeer removes a paired device from the persistent allowlist, immediately
// disconnects it if connected to this node's server, and closes any cached
// client tunnel or TUN exit bridge to it.
func (n *Node) RevokePeer(nameOrKey string) (*store.Peer, error) {
	removed, err := n.store.RemovePeer(nameOrKey)
	if err != nil {
		return nil, err
	}
	_, _ = n.server.DisconnectPeer(removed.NodePublicKey)
	n.clients.ClosePeer(removed.NodePublicKey)
	n.stopExitTUNForPeer(removed.NodePublicKey)
	return removed, nil
}

// ForwardTCP binds localAddr and forwards TCP connections to remotePort on peerName.
func (n *Node) ForwardTCP(ctx context.Context, peerName, localAddr string, remotePort uint16) (*tunnel.ForwardHandle, error) {
	return n.clients.ForwardTCP(ctx, peerName, localAddr, remotePort)
}

// ForwardTCPTarget binds localAddr and forwards TCP connections through peerName's
// exit node to remoteTarget.
func (n *Node) ForwardTCPTarget(ctx context.Context, peerName, localAddr string, remoteTarget netip.AddrPort) (*tunnel.ForwardHandle, error) {
	return n.clients.ForwardTCPTarget(ctx, peerName, localAddr, remoteTarget)
}

// StartSOCKS5 starts a local multi-peer + exit-node SOCKS5 proxy.
func (n *Node) StartSOCKS5(ctx context.Context, opts tunnel.SOCKS5Options) (*tunnel.SOCKS5Handle, error) {
	return n.clients.StartSOCKS5(ctx, opts)
}

// ControlClient returns a remote device control RPC client for peerName.
func (n *Node) ControlClient(peerName string) (*control.Client, *store.Peer, error) {
	return n.clients.ControlClient(peerName)
}

// StartExitTUN bridges an open L3 TUN file descriptor (e.g. Android VpnService
// TUN fd) into peerName's Tailcat exit node so all device TCP/UDP/DNS traffic
// routes through that paired peer.
func (n *Node) StartExitTUN(peerName string, tunFD int, mtu uint32) error {
	n.tunMu.Lock()
	defer n.tunMu.Unlock()
	if n.tunClosed {
		return context.Canceled
	}
	_, peer, err := n.clients.ClientForPeer(peerName)
	if err != nil {
		return err
	}
	if n.tunBridge != nil {
		_ = n.tunBridge.Close()
		n.tunBridge = nil
		n.tunPeer = ""
		n.tunPeerKey = ""
	}

	br, err := tunbridge.NewFromFD(tunFD, peerExitDialer{
		clients: n.clients,
		peerKey: peer.NodePublicKey,
	}, tunbridge.Options{
		MTU:  mtu,
		Logf: n.logf,
	})
	if err != nil {
		return err
	}
	n.tunBridge = br
	n.tunPeer = peer.Name
	n.tunPeerKey = peer.NodePublicKey
	return nil
}

// StopExitTUN tears down the active TUN exit-node bridge if running.
func (n *Node) StopExitTUN() error {
	n.tunMu.Lock()
	br := n.tunBridge
	n.tunBridge = nil
	n.tunPeer = ""
	n.tunPeerKey = ""
	n.tunMu.Unlock()
	if br == nil {
		return nil
	}
	return br.Close()
}

func (n *Node) stopExitTUNForPeer(peerKey string) {
	n.tunMu.Lock()
	var br *tunbridge.Bridge
	if n.tunPeerKey == peerKey && n.tunBridge != nil {
		br = n.tunBridge
		n.tunBridge = nil
		n.tunPeer = ""
		n.tunPeerKey = ""
	}
	n.tunMu.Unlock()
	if br != nil {
		_ = br.Close()
	}
}

// ActiveExitTUNPeer returns the name of the peer currently serving the TUN
// exit-node bridge, or empty string if inactive.
func (n *Node) ActiveExitTUNPeer() string {
	n.tunMu.Lock()
	defer n.tunMu.Unlock()
	return n.tunPeer
}

// Close shuts down the server, all client tunnels, and any active TUN bridge.
func (n *Node) Close() error {
	n.tunMu.Lock()
	n.tunClosed = true
	br := n.tunBridge
	n.tunBridge = nil
	n.tunPeer = ""
	n.tunPeerKey = ""
	n.tunMu.Unlock()
	if br != nil {
		_ = br.Close()
	}

	n.srvCancMu.Lock()
	n.srvClosed = true
	cancel := n.srvCancel
	n.srvCancMu.Unlock()
	if cancel != nil {
		cancel()
	}

	n.srvOpMu.Lock()
	srvErr := n.server.Close()
	cliErr := n.clients.Close()
	n.srvOpMu.Unlock()
	if srvErr != nil {
		return srvErr
	}
	return cliErr
}

func (n *Node) rendezvousURL() string {
	if n.opts.RendezvousURL != "" {
		return n.opts.RendezvousURL
	}
	return n.store.Snapshot().Settings.RendezvousURL
}

func (n *Node) buildLocalPayload(ctx context.Context, includeServerAddr bool) (pairing.Payload, error) {
	snap := n.store.Snapshot()
	caps := []string{"port_forward"}
	if !snap.Settings.RestrictPorts {
		caps = append(caps, "all_ports")
	}
	if snap.Settings.EnableExitNode {
		caps = append(caps, "exit_node")
	}
	if snap.Settings.AllowRemoteControl {
		caps = append(caps, "remote_control")
	}

	var tcAddr string
	if includeServerAddr {
		if live := n.server.Addr(); live != "" {
			tcAddr = string(live)
		} else {
			addr, err := tunnel.EnsurePersistentAddr(ctx, n.store, tunnel.ServerOptions{
				Region:     n.opts.DERPRegion,
				RegionID:   n.opts.DERPRegionID,
				DERPMapURL: n.opts.DERPMapURL,
				Logf:       n.logf,
			})
			if err != nil {
				return pairing.Payload{}, fmt.Errorf("prepare server address for pairing: %w", err)
			}
			tcAddr = string(addr)
		}
	}

	return pairing.Payload{
		ProtocolVersion: pairing.ProtocolVersion,
		DeviceName:      snap.Identity.DeviceName,
		Platform:        snap.Identity.Platform,
		NodePublicKey:   snap.Identity.NodePublic,
		TailcatAddr:     tcAddr,
		Capabilities:    caps,
		Services:        n.store.ServiceHints(),
	}, nil
}

func (n *Node) savePairingResult(res *pairing.Result, pOpts PairOptions) (*PairOutcome, error) {
	pol := store.DefaultPeerPolicy()
	pol.AllowExitNode = pOpts.GrantExitNode
	pol.AllowExitLAN = pOpts.GrantExitLAN
	pol.AllowRemoteControl = pOpts.GrantRemoteControl
	if len(pOpts.AllowedPorts) > 0 {
		pol.AllowAllServices = false
		pol.AllowedPorts = pOpts.AllowedPorts
	}

	name := res.RemotePeer.DeviceName
	if pOpts.Alias != "" {
		name = pOpts.Alias
	}

	peer, err := n.store.UpsertPeer(store.Peer{
		Name:          name,
		Platform:      res.RemotePeer.Platform,
		NodePublicKey: res.RemotePeer.NodePublicKey,
		TailcatAddr:   res.RemotePeer.TailcatAddr,
		Capabilities:  res.RemotePeer.Capabilities,
		Services:      res.RemotePeer.Services,
		Policy:        pol,
	})
	if err != nil {
		return nil, fmt.Errorf("save paired peer: %w", err)
	}

	// If this peer was re-paired with explicit exit-node, remote-control, or port flags, apply them.
	if pOpts.GrantExitNode || pOpts.GrantExitLAN || pOpts.GrantRemoteControl || len(pOpts.AllowedPorts) > 0 {
		peer, err = n.store.UpdatePeerPolicy(peer.NodePublicKey, func(pp *store.PeerPolicy) {
			if pOpts.GrantExitNode {
				pp.AllowExitNode = true
			}
			if pOpts.GrantExitLAN {
				pp.AllowExitLAN = true
			}
			if pOpts.GrantRemoteControl {
				pp.AllowRemoteControl = true
			}
			if len(pOpts.AllowedPorts) > 0 {
				pp.AllowAllServices = false
				pp.AllowedPorts = pOpts.AllowedPorts
			}
		})
		if err != nil {
			return nil, fmt.Errorf("update re-paired peer policy: %w", err)
		}
		if len(pOpts.AllowedPorts) > 0 {
			n.server.EnforcePolicy()
		}
	}

	return &PairOutcome{
		Code:     res.Code,
		Verifier: res.Verifier,
		Peer:     peer,
	}, nil
}
