// Package app implements the Easy Tailcat desktop GUI controller, combining
// Server mode, multi-peer Client mode (port forwards & multi-peer SOCKS5/Exit
// Node), Wormhole short-code pairing, login autostart, and a local
// token-authenticated HTTP API for the embedded desktop UI.
package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
	"github.com/tailcat-easy/tailcat-easy/desktop/tray"
)

const maxLogEntries = 120

// LogEntry represents one timestamped operational log line shown in the GUI.
type LogEntry struct {
	Time    string `json:"time"`
	Message string `json:"message"`
}

// ActiveForward describes a currently running local TCP client port forward.
type ActiveForward struct {
	ID           string `json:"id"`
	PeerName     string `json:"peer_name"`
	LocalAddr    string `json:"local_addr"`
	RemoteDesc   string `json:"remote_desc"`
	RemotePort   uint16 `json:"remote_port,omitempty"`
	RemoteTarget string `json:"remote_target,omitempty"`
	StartedAt    string `json:"started_at"`

	handle *tunnel.ForwardHandle
	cancel context.CancelFunc
}

// ActiveSOCKS describes the running local multi-peer / Exit Node SOCKS5 proxy.
type ActiveSOCKS struct {
	Running    bool   `json:"running"`
	ListenAddr string `json:"listen_addr,omitempty"`
	ExitPeer   string `json:"exit_peer,omitempty"`
	RemoteDNS  bool   `json:"remote_dns"`
}

// PairingSession tracks an in-flight or recently completed Wormhole Host pairing.
type PairingSession struct {
	Status             string      `json:"status"` // "idle", "allocating", "waiting", "paired", "error", "canceled"
	Code               string      `json:"code,omitempty"`
	QRSVG              string      `json:"qr_svg,omitempty"`
	Verifier           string      `json:"verifier,omitempty"`
	GrantRemoteControl bool        `json:"grant_remote_control,omitempty"`
	Peer               *store.Peer `json:"peer,omitempty"`
	Error              string      `json:"error,omitempty"`
	UpdatedAt          string      `json:"updated_at,omitempty"`
	cancelFunc         context.CancelFunc
}

// PublicIdentity contains only non-secret identity metadata safe to return to the GUI.
type PublicIdentity struct {
	DeviceName string `json:"device_name"`
	Platform   string `json:"platform"`
	NodePublic string `json:"node_public"`
	LastAddr   string `json:"last_addr,omitempty"`
}

// StateResponse is returned by GET /api/state to hydrate the entire desktop UI.
type StateResponse struct {
	Identity           PublicIdentity       `json:"identity"`
	Settings           store.Settings       `json:"settings"`
	AppLockEnabled     bool                 `json:"app_lock_enabled"`
	AndroidMode        bool                 `json:"android_mode,omitempty"`
	ExitVPNPeer        string               `json:"exit_vpn_peer,omitempty"`
	AutostartSupported bool                 `json:"autostart_supported"`
	AutostartEnabled   bool                 `json:"autostart_enabled"`
	ConfigPath         string               `json:"config_path"`
	Server             tunnel.ServerStatus  `json:"server"`
	Peers              []*store.Peer        `json:"peers"`
	Services           []store.ServiceRule  `json:"services"`
	SavedForwards      []store.SavedForward `json:"saved_forwards"`
	ActiveForwards     []ActiveForward      `json:"active_forwards"`
	SOCKS              ActiveSOCKS          `json:"socks"`
	Pairing            PairingSession       `json:"pairing"`
	Logs               []LogEntry           `json:"logs"`
}

var (
	// ErrAppPINRequired is returned when changing or disabling an existing PIN without providing the current PIN.
	ErrAppPINRequired = errors.New("current PIN is required")
	// ErrAppPINIncorrect is returned when the supplied current PIN does not match.
	ErrAppPINIncorrect = errors.New("incorrect PIN")
)

// Controller owns the Easy Tailcat runtime for the desktop/Android GUI process.
type Controller struct {
	node          *node.Node
	configDir     string
	customCfgDir  string // non-empty only when user explicitly passed --config-dir
	androidMode   bool
	token         string
	tunSrv        *tunControlServer
	onStateChange func(tray.State)
	onShowWindow  func()
	onQuitApp     func()

	closeCtx    context.Context
	closeCancel context.CancelFunc
	netReadyCh  chan struct{}

	mu                sync.Mutex
	forwards          map[string]*ActiveForward
	socksHandle       *tunnel.SOCKS5Handle
	clientMu          sync.Mutex // Serializes server/client lifecycle operations, always acquired before mu.
	socksMeta         ActiveSOCKS
	pairingState      PairingSession
	pairingGen        uint64
	startupSrvCancel  context.CancelFunc
	startupSrvGen     uint64
	serverStartCancel context.CancelFunc
	netReconnectTimer *time.Timer
	instancePath      string

	logMu sync.Mutex
	logs  []LogEntry
}

// Options configures the desktop/Android GUI Controller.
type Options struct {
	ConfigDir      string
	RendezvousURL  string
	DERPMapURL     string
	TunControlSock string
	AndroidMode    bool
	OnStateChange  func(tray.State)
	OnShowWindow   func()
	OnQuitApp      func()
}

// NewController initializes the persistent Store and Easy Tailcat Node.
func NewController(opts Options) (*Controller, error) {
	InitAndroidDNSFallback(opts.AndroidMode)

	resolvedDir := strings.TrimSpace(opts.ConfigDir)
	if resolvedDir == "" {
		var err error
		resolvedDir, err = store.DefaultDir()
		if err != nil {
			return nil, err
		}
	}

	st, err := store.Open(resolvedDir)
	if err != nil {
		return nil, err
	}

	tokBytes := make([]byte, 32)
	if _, err := rand.Read(tokBytes); err != nil {
		return nil, fmt.Errorf("generate session token: %w", err)
	}

	closeCtx, closeCancel := context.WithCancel(context.Background())

	c := &Controller{
		configDir:     resolvedDir,
		customCfgDir:  strings.TrimSpace(opts.ConfigDir),
		androidMode:   opts.AndroidMode || os.Getenv("EASY_TAILCAT_ANDROID") == "1",
		token:         hex.EncodeToString(tokBytes),
		onStateChange: opts.OnStateChange,
		onShowWindow:  opts.OnShowWindow,
		onQuitApp:     opts.OnQuitApp,
		closeCtx:      closeCtx,
		closeCancel:   closeCancel,
		netReadyCh:    make(chan struct{}, 1),
		forwards:      make(map[string]*ActiveForward),
		pairingState:  PairingSession{Status: "idle"},
		instancePath:  filepath.Join(resolvedDir, "gui-instance.json"),
	}

	n := node.New(st, node.Options{
		RendezvousURL: opts.RendezvousURL,
		DERPMapURL:    opts.DERPMapURL,
		Logf:          c.appendLog,
	})
	c.node = n
	if strings.TrimSpace(opts.TunControlSock) != "" {
		ts, err := startTunControlServer(c, opts.TunControlSock)
		if err != nil {
			closeCancel()
			_ = n.Close()
			return nil, err
		}
		c.tunSrv = ts
	}
	c.appendLog("Easy Tailcat engine initialized (%s)", st.Path())
	return c, nil
}

// SetCallbacks updates UI/tray callbacks after the tray/window managers are created.
func (c *Controller) SetCallbacks(onStateChange func(tray.State), onShowWindow func(), onQuitApp func()) {
	c.mu.Lock()
	c.onStateChange = onStateChange
	c.onShowWindow = onShowWindow
	c.onQuitApp = onQuitApp
	c.mu.Unlock()
}

// Node returns the underlying Easy Tailcat Node (primarily for tests).
func (c *Controller) Node() *node.Node {
	return c.node
}

// Token returns the ephemeral per-launch HTTP API authentication token.
func (c *Controller) Token() string {
	return c.token
}

// Close cancels pending startup and drains client operations before shutting down.
func (c *Controller) Close() error {
	c.closeCancel()
	c.cancelStartupServer()
	c.cancelServerStart()
	c.CancelHostPairing()
	c.clientMu.Lock()
	defer c.clientMu.Unlock()
	if c.tunSrv != nil {
		_ = c.tunSrv.Close()
	}
	c.stopClientsLocked()
	c.removeOwnedInstanceFile()
	return c.node.Close()
}

func (c *Controller) appendLog(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	entry := LogEntry{
		Time:    time.Now().Format("15:04:05"),
		Message: msg,
	}
	c.logMu.Lock()
	c.logs = append(c.logs, entry)
	if len(c.logs) > maxLogEntries {
		c.logs = c.logs[len(c.logs)-maxLogEntries:]
	}
	c.logMu.Unlock()
}

// instanceRecord is stored with 0600 permissions so a second launch can focus
// the already-running tray instance cleanly.
type instanceRecord struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	PID   int    `json:"pid"`
}

// InstanceLock holds the process-lifetime OS lock preventing duplicate GUI
// instances for the same config directory.
type InstanceLock struct {
	once    sync.Once
	release func()
}

// Release unlocks the single-instance lock file.
func (l *InstanceLock) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.release != nil {
			l.release()
		}
	})
}

// AcquireOrFocusInstance acquires a per-configDir OS lock for this GUI process.
// If another instance already holds the lock (or is actively serving
// gui-instance.json), it focuses that instance (unless minimized is true) and
// returns (nil, true, nil) so the caller should exit instead of launching a
// duplicate process.
func AcquireOrFocusInstance(configDir string, minimized bool) (*InstanceLock, bool, error) {
	return acquireOrFocusInstance(configDir, minimized, 1500*time.Millisecond)
}

func acquireOrFocusInstance(configDir string, minimized bool, wait time.Duration) (*InstanceLock, bool, error) {
	resolvedDir := strings.TrimSpace(configDir)
	if resolvedDir == "" {
		var err error
		resolvedDir, err = store.DefaultDir()
		if err != nil {
			return nil, false, err
		}
	}
	if err := os.MkdirAll(resolvedDir, 0o700); err != nil {
		return nil, false, err
	}

	release, acquired, err := tryLockInstanceFile(filepath.Join(resolvedDir, "gui-instance.lock"))
	if err != nil {
		if TryFocusExistingInstance(resolvedDir, minimized) {
			return nil, true, nil
		}
		return nil, false, err
	}
	if !acquired {
		deadline := time.Now().Add(wait)
		for {
			if TryFocusExistingInstance(resolvedDir, minimized) {
				return nil, true, nil
			}
			if !time.Now().Before(deadline) {
				return nil, true, nil
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if TryFocusExistingInstance(resolvedDir, minimized) {
		release()
		return nil, true, nil
	}
	return &InstanceLock{release: release}, false, nil
}

// WriteInstanceFile atomically saves this running GUI's loopback control URL and token.
func (c *Controller) WriteInstanceFile(baseURL string) {
	if c.androidMode {
		return
	}
	b, err := json.Marshal(instanceRecord{
		URL:   baseURL,
		Token: c.token,
		PID:   os.Getpid(),
	})
	if err != nil {
		return
	}
	tmpPath := fmt.Sprintf("%s.%d.tmp", c.instancePath, os.Getpid())
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, c.instancePath); err != nil {
		_ = os.Remove(tmpPath)
	}
}

func (c *Controller) removeOwnedInstanceFile() {
	if c.androidMode {
		return
	}
	b, err := os.ReadFile(c.instancePath)
	if err != nil {
		return
	}
	var rec instanceRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return
	}
	if rec.Token == c.token && rec.PID == os.Getpid() {
		_ = os.Remove(c.instancePath)
	}
}

func parseLoopbackInstanceURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	if err := tunnel.ValidateLoopbackListenAddr(u.Host); err != nil {
		return "", false
	}
	return "http://" + u.Host, true
}

// TryFocusExistingInstance checks whether an Easy Tailcat GUI process for
// configDir is already running; if so, it asks that process to show/focus its
// window (unless minimized is true) and returns true.
func TryFocusExistingInstance(configDir string, minimized bool) bool {
	if strings.TrimSpace(configDir) == "" {
		var err error
		configDir, err = store.DefaultDir()
		if err != nil {
			return false
		}
	}
	b, err := os.ReadFile(filepath.Join(configDir, "gui-instance.json"))
	if err != nil {
		return false
	}
	var rec instanceRecord
	if err := json.Unmarshal(b, &rec); err != nil || rec.URL == "" || rec.Token == "" {
		return false
	}
	baseURL, ok := parseLoopbackInstanceURL(rec.URL)
	if !ok {
		return false
	}

	endpoint := baseURL + "/api/window/show"
	if minimized {
		endpoint = baseURL + "/api/health"
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return false
	}
	if minimized {
		req.Method = http.MethodGet
	}
	req.Header.Set("X-EasyTailcat-Token", rec.Token)

	client := &http.Client{
		Timeout: 600 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
