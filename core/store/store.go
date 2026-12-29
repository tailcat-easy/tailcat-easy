// Package store manages persistent local node identity, exposed service rules,
// and the multi-peer paired device registry for Easy Tailcat.
package store

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

const (
	// StateVersion is the schema version persisted in state.json.
	StateVersion = 1

	// DefaultRendezvousURL is the default Magic Wormhole mailbox server.
	DefaultRendezvousURL = "ws://relay.magic-wormhole.io:4000/v1"

	// DefaultDERPMapURL is Tailcat's default public DERP relay map.
	DefaultDERPMapURL = tailcat.DefaultDERPMapURL
)

// ErrAmbiguousService indicates that a selector matches multiple rules.
var ErrAmbiguousService = errors.New("ambiguous service, specify port/protocol (e.g. 8080/tcp)")

// ErrPeerNotFound is returned when a peer cannot be located by name or key.
var ErrPeerNotFound = errors.New("peer not found")

// Identity stores this node's long-lived Tailcat cryptographic keys.
type Identity struct {
	DeviceName   string `json:"device_name"`
	Platform     string `json:"platform"`
	NodePrivate  string `json:"node_private"`
	NodePublic   string `json:"node_public"`
	PresharedKey string `json:"preshared_key"`
	LastAddr     string `json:"last_addr,omitempty"`
}

// Settings holds node-wide defaults and feature switches.
type Settings struct {
	Mode               string `json:"mode,omitempty"`     // "server" or "client" (XOR)
	Language           string `json:"language,omitempty"` // "" (auto), "en", "zh-CN", or "zh-TW"
	RendezvousURL      string `json:"rendezvous_url,omitempty"`
	DERPMapURL         string `json:"derp_map_url,omitempty"`
	CustomDERP         string `json:"custom_derp,omitempty"`           // direct single self-hosted DERP node: "host[:port]" or "https://host[:port]"
	CustomDERPSTUNPort int    `json:"custom_derp_stun_port,omitempty"` // 0 = default 3478, -1 = disable STUN, 1..65535 = custom UDP port
	CustomDERPInsecure bool   `json:"custom_derp_insecure,omitempty"`  // allow self-signed TLS cert (e.g. IP-only self-hosted derper)
	EnableExitNode     bool   `json:"enable_exit_node"`
	AllowRemoteControl bool   `json:"allow_remote_control"` // opt-in: allow explicitly authorized clients/AI to execute commands & access files
	ForceDERP          bool   `json:"force_derp"`           // opt-in: disallow direct UDP, force all traffic over DERP
	RestrictPorts      bool   `json:"restrict_ports"`       // default false: allow paired peers to reach all local ports; true: only listed services
	AutoStartServer    bool   `json:"auto_start_server"`
	AutoStartSOCKS     bool   `json:"auto_start_socks"`
	AutoStartOnBoot    bool   `json:"auto_start_on_boot"`     // Android: launch background service automatically after device boot
	KeepAwake          bool   `json:"keep_awake"`             // Android: hold partial wake/wifi lock to stay reachable while screen is off
	AppPinHash         string `json:"app_pin_hash,omitempty"` // optional salted scrypt hash of numeric UI unlock PIN (never blocks background service)
	SOCKSListenAddr    string `json:"socks_listen_addr,omitempty"`
	DefaultExitPeer    string `json:"default_exit_peer,omitempty"`
	SOCKSRemoteDNS     bool   `json:"socks_remote_dns"`
}

// NormalizeLanguage validates and canonicalizes a UI language code.
// Supported canonical values are "" (auto-detect), "en", "zh-CN", and "zh-TW".
func NormalizeLanguage(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	switch {
	case s == "" || s == "auto":
		return "", true
	case s == "en" || strings.HasPrefix(s, "en-"):
		return "en", true
	case s == "zh-tw" || s == "zh-hk" || s == "zh-mo" || s == "zh-hant" || strings.HasPrefix(s, "zh-hant-"):
		return "zh-TW", true
	case s == "zh-cn" || s == "zh-sg" || s == "zh-hans" || strings.HasPrefix(s, "zh-hans-") || s == "zh":
		return "zh-CN", true
	default:
		return "", false
	}
}

// SavedForward represents a persisted client-side local TCP port forward rule
// that the desktop GUI can restore automatically on launch.
type SavedForward struct {
	ID           string `json:"id"`
	PeerName     string `json:"peer_name"`
	LocalAddr    string `json:"local_addr"`
	RemotePort   uint16 `json:"remote_port,omitempty"`
	RemoteTarget string `json:"remote_target,omitempty"` // optional IP:port via peer's exit node
	AutoStart    bool   `json:"auto_start"`
}

// ServiceRule defines a local or LAN TCP/UDP service exposed over Tailcat.
type ServiceRule struct {
	Name       string `json:"name"`
	ListenPort uint16 `json:"listen_port"`
	Target     string `json:"target"`             // e.g. "127.0.0.1:8022" or "192.168.1.10:5000"
	Protocol   string `json:"protocol,omitempty"` // "tcp", "udp", or "both" (defaults to "tcp")
	Enabled    bool   `json:"enabled"`
}

// NormalizedProtocol returns "tcp", "udp", or "both".
func (r ServiceRule) NormalizedProtocol() string {
	switch strings.ToLower(strings.TrimSpace(r.Protocol)) {
	case "udp":
		return "udp"
	case "both", "tcp+udp", "all":
		return "both"
	default:
		return "tcp"
	}
}

// ServiceHint is a lightweight description of a service advertised by a remote
// peer during pairing.
type ServiceHint struct {
	Name       string `json:"name"`
	ListenPort uint16 `json:"listen_port"`
	Protocol   string `json:"protocol,omitempty"`
}

// PeerPolicy controls what a specific paired remote device may access on this node.
type PeerPolicy struct {
	Enabled            bool     `json:"enabled"`
	AllowInbound       bool     `json:"allow_inbound"`
	AllowAllServices   bool     `json:"allow_all_services"`
	AllowedPorts       []uint16 `json:"allowed_ports,omitempty"`
	AllowExitNode      bool     `json:"allow_exit_node"`
	AllowExitLAN       bool     `json:"allow_exit_lan"`
	AllowRemoteControl bool     `json:"allow_remote_control"` // opt-in: allow this peer (or AI on it) to run commands & read/write files
}

// DefaultPeerPolicy returns a safe-by-default policy for a newly paired peer:
// inbound access to explicitly exposed services is enabled, while exit-node,
// LAN access, and remote control default to off unless explicitly granted.
func DefaultPeerPolicy() PeerPolicy {
	return PeerPolicy{
		Enabled:            true,
		AllowInbound:       true,
		AllowAllServices:   true,
		AllowExitNode:      false,
		AllowExitLAN:       false,
		AllowRemoteControl: false,
	}
}

// Peer represents one paired remote device. A node can pair with arbitrarily
// many peers (both servers it connects to and clients it admits).
type Peer struct {
	Name          string        `json:"name"`
	Platform      string        `json:"platform,omitempty"`
	NodePublicKey string        `json:"node_public_key"`
	TailcatAddr   string        `json:"tailcat_addr,omitempty"`
	Capabilities  []string      `json:"capabilities,omitempty"`
	Services      []ServiceHint `json:"services,omitempty"`
	Policy        PeerPolicy    `json:"policy"`
	PairedAt      time.Time     `json:"paired_at"`
	UpdatedAt     time.Time     `json:"updated_at"`
}

// State is the complete persisted configuration for a tailcat-easy node.
type State struct {
	Version       int            `json:"version"`
	Identity      Identity       `json:"identity"`
	Settings      Settings       `json:"settings"`
	Services      []ServiceRule  `json:"services,omitempty"`
	SavedForwards []SavedForward `json:"saved_forwards,omitempty"`
	Peers         []*Peer        `json:"peers,omitempty"`
}

// Store provides concurrency-safe persistent access to State on disk.
//
// Several processes may share one state.json (desktop GUI, `serve`, one-off
// CLI commands, MCP). Every mutation therefore runs as a locked
// read-modify-write cycle (see mutate): it takes a cross-process lock on
// state.json.lock, re-reads the latest state from disk, applies the change and
// writes it back. This prevents a long-running process from silently undoing
// changes (e.g. `peer revoke`) made by another process.
type Store struct {
	mu       sync.RWMutex
	path     string
	lockPath string
	hash     [sha256.Size]byte // hash of the state.json bytes last loaded or saved
	gen      atomic.Uint64     // bumped whenever in-memory state changes
	state    State
}

// DefaultDir returns the default per-user configuration directory for tailcat-easy.
func DefaultDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("TAILCAT_EASY_DIR")); env != "" {
		return env, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(base, "tailcat-easy"), nil
}

// Open loads (or initializes) state.json inside dir.
// If state.json does not exist yet, a new persistent WireGuard identity and
// pre-shared key are generated and saved immediately with 0600 permissions.
func Open(dir string) (*Store, error) {
	if dir == "" {
		var err error
		dir, err = DefaultDir()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create config dir %s: %w", dir, err)
	}

	s := &Store{
		path:     filepath.Join(dir, "state.json"),
		lockPath: filepath.Join(dir, "state.json.lock"),
	}

	unlock, err := lockFile(s.lockPath)
	if err != nil {
		return nil, fmt.Errorf("lock state file: %w", err)
	}
	defer unlock()

	if _, err := os.Stat(s.path); errors.Is(err, os.ErrNotExist) {
		if err := s.initNewLocked("", ""); err != nil {
			return nil, err
		}
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		return s, nil
	} else if err != nil {
		return nil, fmt.Errorf("stat state file: %w", err)
	}

	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

// Generation returns a counter that increases every time the in-memory state
// changes (local writes or reloads of external changes). Watchers can compare
// generations to cheaply detect policy changes.
func (s *Store) Generation() uint64 {
	return s.gen.Load()
}

// Path returns the full path to state.json.
func (s *Store) Path() string {
	return s.path
}

// ReloadIfChanged re-reads state.json from disk if another process (e.g. a
// separate CLI invocation running `pair` or `peer revoke`) updated it.
// Changes are detected by content hash, so rapid successive writes on
// filesystems with coarse timestamps are never missed.
func (s *Store) ReloadIfChanged() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	unlock, err := lockFile(s.lockPath)
	if err != nil {
		return false, fmt.Errorf("lock state file: %w", err)
	}
	defer unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(data)
	if sum == s.hash {
		return false, nil
	}
	if err := s.applyDataLocked(data); err != nil {
		return false, err
	}
	return true, nil
}

// mutate runs fn as an atomic read-modify-write cycle against state.json:
// it takes the in-process mutex and the cross-process file lock, reloads the
// latest on-disk state (picking up changes from other processes), applies fn
// and persists the result. If fn returns an error nothing is written.
func (s *Store) mutate(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	unlock, err := lockFile(s.lockPath)
	if err != nil {
		return fmt.Errorf("lock state file: %w", err)
	}
	defer unlock()

	data, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		if sha256.Sum256(data) != s.hash {
			if err := s.applyDataLocked(data); err != nil {
				return err
			}
		}
	case errors.Is(err, os.ErrNotExist):
		// File was removed externally; keep in-memory state and recreate it.
	default:
		return fmt.Errorf("read state file: %w", err)
	}

	// Keep the latest disk state intact until the write commits.
	previous := s.state
	s.state = s.cloneLocked()
	if err := fn(); err != nil {
		s.state = previous
		return err
	}
	if err := s.saveLocked(); err != nil {
		s.state = previous
		return err
	}
	return nil
}

func (s *Store) initNewLocked(deviceName, platform string) error {
	if deviceName == "" {
		if envName := strings.TrimSpace(os.Getenv("EASY_TAILCAT_DEVICE_NAME")); envName != "" {
			deviceName = sanitizeName(envName)
		}
	}
	if deviceName == "" {
		host, err := os.Hostname()
		if err != nil || strings.TrimSpace(host) == "" || strings.EqualFold(strings.TrimSpace(host), "localhost") {
			host = "easy-tailcat-node"
		}
		deviceName = sanitizeName(host)
	}
	if platform == "" {
		if envPlat := strings.TrimSpace(os.Getenv("EASY_TAILCAT_PLATFORM")); envPlat != "" {
			platform = envPlat
		} else {
			platform = runtime.GOOS
		}
	}

	priv := key.NewNode()
	privText, err := priv.MarshalText()
	if err != nil {
		return fmt.Errorf("marshal node private key: %w", err)
	}
	pubText, err := priv.Public().MarshalText()
	if err != nil {
		return fmt.Errorf("marshal node public key: %w", err)
	}
	psk := tailcat.NewPresharedKey()
	pskText, err := psk.MarshalText()
	if err != nil {
		return fmt.Errorf("marshal preshared key: %w", err)
	}

	s.state = State{
		Version: StateVersion,
		Identity: Identity{
			DeviceName:   deviceName,
			Platform:     platform,
			NodePrivate:  string(privText),
			NodePublic:   string(pubText),
			PresharedKey: string(pskText),
		},
		Settings: Settings{
			Mode:            "server",
			RendezvousURL:   DefaultRendezvousURL,
			DERPMapURL:      DefaultDERPMapURL,
			AutoStartServer: true,
			SOCKSListenAddr: "127.0.0.1:1080",
			SOCKSRemoteDNS:  true,
		},
	}
	return nil
}

func (s *Store) loadLocked() error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return fmt.Errorf("read state file: %w", err)
	}
	return s.applyDataLocked(data)
}

// applyDataLocked parses and validates raw state.json bytes and, on success,
// replaces the in-memory state and records the content hash.
func (s *Store) applyDataLocked(data []byte) error {
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("parse state file: %w", err)
	}
	if st.Version != StateVersion {
		return fmt.Errorf("unsupported state version %d (current %d)", st.Version, StateVersion)
	}
	if st.Settings.Mode != "server" && st.Settings.Mode != "client" {
		st.Settings.Mode = "server"
	}
	if normLang, ok := NormalizeLanguage(st.Settings.Language); ok {
		st.Settings.Language = normLang
	} else {
		st.Settings.Language = ""
	}
	if st.Settings.RendezvousURL == "" {
		st.Settings.RendezvousURL = DefaultRendezvousURL
	}
	if st.Settings.DERPMapURL == "" {
		st.Settings.DERPMapURL = DefaultDERPMapURL
	}
	if st.Settings.SOCKSListenAddr == "" {
		st.Settings.SOCKSListenAddr = "127.0.0.1:1080"
	}
	if st.Identity.NodePrivate == "" || st.Identity.PresharedKey == "" {
		return errors.New("state file missing node identity keys")
	}
	// Verify stored keys are parseable.
	var priv key.NodePrivate
	if err := priv.UnmarshalText([]byte(st.Identity.NodePrivate)); err != nil {
		return fmt.Errorf("invalid stored node private key: %w", err)
	}
	pubText, err := priv.Public().MarshalText()
	if err != nil {
		return err
	}
	st.Identity.NodePublic = string(pubText)

	var psk tailcat.PresharedKey
	if err := psk.UnmarshalText([]byte(st.Identity.PresharedKey)); err != nil {
		return fmt.Errorf("invalid stored preshared key: %w", err)
	}

	s.hash = sha256.Sum256(data)
	s.state = st
	s.gen.Add(1)
	return nil
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}
	data = append(data, '\n')

	tmpPath := s.path + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("open temp state file: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temp state file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sync temp state file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp state file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace state file: %w", err)
	}
	if dir, err := os.Open(filepath.Dir(s.path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	s.hash = sha256.Sum256(data)
	s.gen.Add(1)
	return nil
}

// Snapshot returns a deep-enough copy of the current State for read-only inspection.
func (s *Store) Snapshot() State {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.cloneLocked()
}

func (s *Store) cloneLocked() State {
	cp := s.state
	cp.Services = slices.Clone(s.state.Services)
	cp.SavedForwards = slices.Clone(s.state.SavedForwards)
	cp.Peers = make([]*Peer, len(s.state.Peers))
	for i, p := range s.state.Peers {
		cp.Peers[i] = clonePeer(p)
	}
	return cp
}

// NodePrivateKey parses and returns this node's persistent WireGuard private key.
func (s *Store) NodePrivateKey() (key.NodePrivate, error) {
	s.mu.RLock()
	raw := s.state.Identity.NodePrivate
	s.mu.RUnlock()

	var priv key.NodePrivate
	if err := priv.UnmarshalText([]byte(raw)); err != nil {
		return key.NodePrivate{}, err
	}
	return priv, nil
}

// NodePublicKey parses and returns this node's persistent WireGuard public key.
func (s *Store) NodePublicKey() (key.NodePublic, error) {
	priv, err := s.NodePrivateKey()
	if err != nil {
		return key.NodePublic{}, err
	}
	return priv.Public(), nil
}

// PresharedKey parses and returns this node's persistent WireGuard pre-shared key.
func (s *Store) PresharedKey() (tailcat.PresharedKey, error) {
	s.mu.RLock()
	raw := s.state.Identity.PresharedKey
	s.mu.RUnlock()

	var psk tailcat.PresharedKey
	if err := psk.UnmarshalText([]byte(raw)); err != nil {
		return tailcat.PresharedKey{}, err
	}
	return psk, nil
}

// SetIdentityMeta updates the local device name and/or platform label.
func (s *Store) SetIdentityMeta(deviceName, platform string) error {
	return s.mutate(func() error {
		if strings.TrimSpace(deviceName) != "" {
			s.state.Identity.DeviceName = sanitizeName(deviceName)
		}
		if strings.TrimSpace(platform) != "" {
			s.state.Identity.Platform = strings.TrimSpace(platform)
		}
		return nil
	})
}

// SetLastAddr records the most recent Tailcat address for this node's server.
func (s *Store) SetLastAddr(addr tailcat.Addr) error {
	return s.mutate(func() error {
		s.state.Identity.LastAddr = string(addr)
		return nil
	})
}

// UpdateSettings applies fn to the node Settings and persists atomically.
func (s *Store) UpdateSettings(fn func(*Settings)) error {
	return s.mutate(func() error {
		fn(&s.state.Settings)
		return nil
	})
}

// SetCustomDERP atomically updates the custom DERP settings and, if any field
// changed relative to the latest persisted state, clears Identity.LastAddr in
// the same transaction so the server does not stay pinned to a previous relay.
// It reports whether the persisted custom DERP configuration changed.
func (s *Store) SetCustomDERP(addr string, stunPort int, insecure bool) (bool, error) {
	changed := false
	err := s.mutate(func() error {
		cur := &s.state.Settings
		if cur.CustomDERP == addr && cur.CustomDERPSTUNPort == stunPort && cur.CustomDERPInsecure == insecure {
			return errNoChange
		}
		changed = true
		cur.CustomDERP = addr
		cur.CustomDERPSTUNPort = stunPort
		cur.CustomDERPInsecure = insecure
		s.state.Identity.LastAddr = ""
		return nil
	})
	if errors.Is(err, errNoChange) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return changed, nil
}

// UpsertService replaces the rule for the same port and protocol.
func (s *Store) UpsertService(rule ServiceRule) error {
	return s.ApplyServerConfig(nil, []ServiceRule{rule})
}

// ApplyServerConfig commits settings and service changes in one transaction.
func (s *Store) ApplyServerConfig(update func(*Settings), rules []ServiceRule) error {
	rules = slices.Clone(rules)
	for i := range rules {
		rule := &rules[i]
		if rule.ListenPort == 0 {
			return &ValidationError{Field: "listen_port", Message: "service listen_port must be > 0"}
		}
		if strings.TrimSpace(rule.Target) == "" {
			return &ValidationError{Field: "target", Message: "service target is required"}
		}
		switch strings.ToLower(strings.TrimSpace(rule.Protocol)) {
		case "", "tcp", "udp", "both", "tcp+udp", "all":
			rule.Protocol = rule.NormalizedProtocol()
		default:
			return &ValidationError{Field: "protocol", Message: fmt.Sprintf("invalid service protocol %q (expected tcp, udp, or both)", rule.Protocol)}
		}
		if strings.TrimSpace(rule.Name) == "" {
			rule.Name = fmt.Sprintf("port-%d", rule.ListenPort)
		}
	}
	return s.mutate(func() error {
		if update != nil {
			update(&s.state.Settings)
		}
		for _, rule := range rules {
			i := slices.IndexFunc(s.state.Services, func(old ServiceRule) bool {
				return old.ListenPort == rule.ListenPort && old.NormalizedProtocol() == rule.Protocol
			})
			if i < 0 {
				s.state.Services = append(s.state.Services, rule)
			} else {
				s.state.Services[i] = rule
			}
		}
		return nil
	})
}

// RemoveService accepts a name, port, or explicit port/protocol selector.
func (s *Store) RemoveService(selector string) (bool, error) {
	return s.removeService(func(svc ServiceRule) bool {
		return strings.EqualFold(svc.Name, selector) || fmt.Sprint(svc.ListenPort) == selector ||
			svc.Key() == selector
	})
}

// Key identifies a rule independently of its display name.
func (r ServiceRule) Key() string { return fmt.Sprintf("%d/%s", r.ListenPort, r.NormalizedProtocol()) }

// RemoveServiceByKey never interprets a key as a display name.
func (s *Store) RemoveServiceByKey(key string) (bool, error) {
	return s.removeService(func(svc ServiceRule) bool { return svc.Key() == key })
}

func (s *Store) removeService(matches func(ServiceRule) bool) (bool, error) {
	err := s.mutate(func() error {
		index := -1
		for i, svc := range s.state.Services {
			if !matches(svc) {
				continue
			}
			if index >= 0 {
				return ErrAmbiguousService
			}
			index = i
		}
		if index < 0 {
			return errNoChange
		}
		s.state.Services = slices.Delete(s.state.Services, index, index+1)
		return nil
	})
	return finishRemove(err)
}

// ListServices returns a copy of all configured service rules.
func (s *Store) ListServices() []ServiceRule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.state.Services)
}

func (f SavedForward) defaultID() string {
	if f.RemoteTarget != "" {
		return fmt.Sprintf("%s|%s|%s", f.PeerName, f.LocalAddr, f.RemoteTarget)
	}
	return fmt.Sprintf("%s|%s|%d", f.PeerName, f.LocalAddr, f.RemotePort)
}

// UpsertSavedForward adds or updates a saved client-side port forward rule.
func (s *Store) UpsertSavedForward(fwd SavedForward) (SavedForward, error) {
	if strings.TrimSpace(fwd.PeerName) == "" {
		return SavedForward{}, errors.New("forward peer_name is required")
	}
	if strings.TrimSpace(fwd.LocalAddr) == "" {
		return SavedForward{}, errors.New("forward local_addr is required")
	}
	if fwd.RemotePort == 0 && strings.TrimSpace(fwd.RemoteTarget) == "" {
		return SavedForward{}, errors.New("forward requires remote_port or remote_target")
	}
	if strings.TrimSpace(fwd.ID) == "" {
		fwd.ID = fwd.defaultID()
	}

	err := s.mutate(func() error {
		for i := range s.state.SavedForwards {
			if s.state.SavedForwards[i].ID == fwd.ID {
				s.state.SavedForwards[i] = fwd
				return nil
			}
		}
		s.state.SavedForwards = append(s.state.SavedForwards, fwd)
		return nil
	})
	return fwd, err
}

// RemoveSavedForward deletes a saved client-side forward rule by ID.
func (s *Store) RemoveSavedForward(id string) (bool, error) {
	err := s.mutate(func() error {
		for i, f := range s.state.SavedForwards {
			if f.ID == id {
				s.state.SavedForwards = append(s.state.SavedForwards[:i], s.state.SavedForwards[i+1:]...)
				return nil
			}
		}
		return errNoChange
	})
	return finishRemove(err)
}

// ListSavedForwards returns a copy of all saved client-side forward rules.
func (s *Store) ListSavedForwards() []SavedForward {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.state.SavedForwards)
}

// ServiceHints returns hints for all enabled services, suitable for sharing
// with a peer during pairing.
func (s *Store) ServiceHints() []ServiceHint {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var hints []ServiceHint
	for _, svc := range s.state.Services {
		if !svc.Enabled {
			continue
		}
		hints = append(hints, ServiceHint{
			Name:       svc.Name,
			ListenPort: svc.ListenPort,
			Protocol:   svc.NormalizedProtocol(),
		})
	}
	return hints
}

// UpsertPeer inserts a newly paired peer or refreshes an existing peer matching
// the same NodePublicKey. Multiple distinct peers are stored side by side so a
// client can pair with many servers and a server can admit many clients.
// If another peer already uses the requested Name, a numeric suffix (-2, -3...)
// is automatically appended to keep names unique.
func (s *Store) UpsertPeer(incoming Peer) (*Peer, error) {
	pubStr := strings.TrimSpace(incoming.NodePublicKey)
	if pubStr == "" {
		return nil, errors.New("peer node_public_key is required")
	}
	var parsed key.NodePublic
	if err := parsed.UnmarshalText([]byte(pubStr)); err != nil {
		return nil, fmt.Errorf("invalid peer node_public_key: %w", err)
	}
	canonPubBytes, err := parsed.MarshalText()
	if err != nil {
		return nil, err
	}
	canonPub := string(canonPubBytes)
	now := time.Now().UTC()

	var out *Peer
	err = s.mutate(func() error {
		for _, existing := range s.state.Peers {
			if existing.NodePublicKey == canonPub {
				if incoming.TailcatAddr != "" {
					existing.TailcatAddr = incoming.TailcatAddr
				}
				if incoming.Platform != "" {
					existing.Platform = incoming.Platform
				}
				if len(incoming.Capabilities) > 0 {
					existing.Capabilities = slices.Clone(incoming.Capabilities)
				}
				if len(incoming.Services) > 0 {
					existing.Services = slices.Clone(incoming.Services)
				}
				// Preserve existing policy on re-pair unless caller explicitly passed overrides via UpdatePeerPolicy.
				existing.UpdatedAt = now
				out = clonePeer(existing)
				return nil
			}
		}

		desiredName := sanitizeName(incoming.Name)
		if desiredName == "" {
			desiredName = "peer"
		}
		uniqueName := s.allocateUniquePeerNameLocked(desiredName)

		p := &Peer{
			Name:          uniqueName,
			Platform:      incoming.Platform,
			NodePublicKey: canonPub,
			TailcatAddr:   incoming.TailcatAddr,
			Capabilities:  slices.Clone(incoming.Capabilities),
			Services:      slices.Clone(incoming.Services),
			Policy:        incoming.Policy,
			PairedAt:      now,
			UpdatedAt:     now,
		}
		s.state.Peers = append(s.state.Peers, p)
		out = clonePeer(p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// FindPeer looks up a peer by friendly name (case-insensitive) or exact NodePublicKey.
func (s *Store) FindPeer(nameOrKey string) (*Peer, error) {
	query := strings.TrimSpace(nameOrKey)
	if query == "" {
		return nil, ErrPeerNotFound
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.state.Peers {
		if strings.EqualFold(p.Name, query) || p.NodePublicKey == query {
			return clonePeer(p), nil
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrPeerNotFound, query)
}

// FindPeerByKey looks up a peer by parsed key.NodePublic.
func (s *Store) FindPeerByKey(k key.NodePublic) (*Peer, bool) {
	b, err := k.MarshalText()
	if err != nil {
		return nil, false
	}
	target := string(b)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.state.Peers {
		if p.NodePublicKey == target {
			return clonePeer(p), true
		}
	}
	return nil, false
}

// ListPeers returns copies of all paired peers.
func (s *Store) ListPeers() []*Peer {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Peer, len(s.state.Peers))
	for i, p := range s.state.Peers {
		out[i] = clonePeer(p)
	}
	return out
}

// RenamePeer changes the friendly alias of a paired peer while keeping names unique.
func (s *Store) RenamePeer(nameOrKey, newName string) (*Peer, error) {
	clean := sanitizeName(newName)
	if clean == "" {
		return nil, errors.New("new peer name cannot be empty")
	}

	var out *Peer
	err := s.mutate(func() error {
		var target *Peer
		for _, p := range s.state.Peers {
			if strings.EqualFold(p.Name, nameOrKey) || p.NodePublicKey == nameOrKey {
				target = p
				break
			}
		}
		if target == nil {
			return fmt.Errorf("%w: %s", ErrPeerNotFound, nameOrKey)
		}
		for _, p := range s.state.Peers {
			if p != target && strings.EqualFold(p.Name, clean) {
				return fmt.Errorf("peer name %q already exists", clean)
			}
		}
		for i := range s.state.SavedForwards {
			f := &s.state.SavedForwards[i]
			if strings.EqualFold(f.PeerName, target.Name) {
				generated := f.ID == f.defaultID()
				f.PeerName = clean
				if generated {
					f.ID = f.defaultID()
				}
			}
		}
		if strings.EqualFold(s.state.Settings.DefaultExitPeer, target.Name) {
			s.state.Settings.DefaultExitPeer = clean
		}
		target.Name = clean
		target.UpdatedAt = time.Now().UTC()
		out = clonePeer(target)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdatePeerPolicy modifies the access policy of an existing peer and saves it.
func (s *Store) UpdatePeerPolicy(nameOrKey string, fn func(*PeerPolicy)) (*Peer, error) {
	var out *Peer
	err := s.mutate(func() error {
		for _, p := range s.state.Peers {
			if strings.EqualFold(p.Name, nameOrKey) || p.NodePublicKey == nameOrKey {
				fn(&p.Policy)
				p.UpdatedAt = time.Now().UTC()
				out = clonePeer(p)
				return nil
			}
		}
		return fmt.Errorf("%w: %s", ErrPeerNotFound, nameOrKey)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RemovePeer deletes a paired peer from the registry and returns the removed peer.
func (s *Store) RemovePeer(nameOrKey string) (*Peer, error) {
	var removed *Peer
	err := s.mutate(func() error {
		for i, p := range s.state.Peers {
			if strings.EqualFold(p.Name, nameOrKey) || p.NodePublicKey == nameOrKey {
				matches := func(ref string) bool { return strings.EqualFold(ref, p.Name) || ref == p.NodePublicKey }
				s.state.SavedForwards = slices.DeleteFunc(s.state.SavedForwards, func(f SavedForward) bool { return matches(f.PeerName) })
				if matches(s.state.Settings.DefaultExitPeer) {
					s.state.Settings.DefaultExitPeer = ""
					s.state.Settings.AutoStartSOCKS = false
				}
				removed = clonePeer(p)
				s.state.Peers = append(s.state.Peers[:i], s.state.Peers[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("%w: %s", ErrPeerNotFound, nameOrKey)
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// errNoChange is returned by a mutate callback to abort without writing.
var errNoChange = errors.New("store: no change")

// finishRemove maps a mutate result for "remove if present" operations to
// (removed, err).
func finishRemove(err error) (bool, error) {
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, errNoChange):
		return false, nil
	default:
		return false, err
	}
}

func (s *Store) allocateUniquePeerNameLocked(base string) string {
	exists := func(candidate string) bool {
		for _, p := range s.state.Peers {
			if strings.EqualFold(p.Name, candidate) {
				return true
			}
		}
		return false
	}
	if !exists(base) {
		return base
	}
	for n := 2; ; n++ {
		cand := fmt.Sprintf("%s-%d", base, n)
		if !exists(cand) {
			return cand
		}
	}
}

func clonePeer(p *Peer) *Peer {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Capabilities = slices.Clone(p.Capabilities)
	cp.Services = slices.Clone(p.Services)
	cp.Policy.AllowedPorts = slices.Clone(p.Policy.AllowedPorts)
	return &cp
}

func sanitizeName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-_.")
	if len(out) > 48 {
		out = out[:48]
	}
	return out
}
