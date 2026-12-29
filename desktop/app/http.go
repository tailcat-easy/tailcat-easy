package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
	"github.com/tailcat-easy/tailcat-easy/desktop/icon"
)

//go:embed ui/*
var uiFS embed.FS

const (
	tokenCookieName    = "easy_tailcat_token"
	unlockCookieName   = "easy_tailcat_unlock"
	tokenHeaderName    = "X-EasyTailcat-Token"
	bootstrapNonceTTL  = 5 * time.Minute
	maxBootstrapNonces = 64
	contentSecurityPol = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
)

// HTTPServer serves the embedded Easy Tailcat desktop UI and authenticated API
// over loopback only (127.0.0.1).
type HTTPServer struct {
	ctrl    *Controller
	srv     *http.Server
	ln      net.Listener
	baseURL string

	nonceMu         sync.Mutex
	bootstrapNonces map[string]time.Time

	pinVerifyMu    sync.Mutex
	lockMu         sync.Mutex
	unlockSessions map[string]struct{}
	failedAttempts int
	lockedUntil    time.Time
}

// StartHTTP binds a loopback HTTP listener (listenAddr defaults to "127.0.0.1:0")
// and starts serving the authenticated Easy Tailcat GUI.
func StartHTTP(ctrl *Controller, listenAddr string) (*HTTPServer, error) {
	listenAddr = strings.TrimSpace(listenAddr)
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	if err := tunnel.ValidateLoopbackListenAddr(listenAddr); err != nil {
		return nil, fmt.Errorf("local GUI server %w", err)
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen local GUI server %s: %w", listenAddr, err)
	}
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 && tcpAddr.Port <= 65535 {
		ctrl.Node().Policy().SetBlockedLocalPort(uint16(tcpAddr.Port))
	}

	h := &HTTPServer{
		ctrl:            ctrl,
		ln:              ln,
		baseURL:         "http://" + ln.Addr().String(),
		bootstrapNonces: make(map[string]time.Time),
		unlockSessions:  make(map[string]struct{}),
	}
	mux := http.NewServeMux()
	h.registerRoutes(mux)

	h.srv = &http.Server{
		Handler:           h.securityHeaders(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	if !ctrl.androidMode {
		ctrl.WriteInstanceFile(h.baseURL)
	}

	go func() {
		_ = h.srv.Serve(ln)
	}()

	return h, nil
}

// LockAll revokes all active unlocked UI sessions so subsequent API calls and
// tray actions require unlocking with the App Lock PIN again.
func (h *HTTPServer) LockAll() {
	h.lockMu.Lock()
	clear(h.unlockSessions)
	h.lockMu.Unlock()
}

// HasUnlockedSession reports whether at least one unlocked UI session is active.
func (h *HTTPServer) HasUnlockedSession() bool {
	h.lockMu.Lock()
	defer h.lockMu.Unlock()
	return len(h.unlockSessions) > 0
}

// BaseURL returns the loopback HTTP origin (e.g. "http://127.0.0.1:54321").
func (h *HTTPServer) BaseURL() string {
	return h.baseURL
}

func (h *HTTPServer) mintBootstrapNonce() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	nonce := hex.EncodeToString(raw[:])
	now := time.Now()

	h.nonceMu.Lock()
	defer h.nonceMu.Unlock()
	for k, exp := range h.bootstrapNonces {
		if !now.Before(exp) {
			delete(h.bootstrapNonces, k)
		}
	}
	if len(h.bootstrapNonces) >= maxBootstrapNonces {
		var oldestKey string
		var oldestExp time.Time
		for k, exp := range h.bootstrapNonces {
			if oldestKey == "" || exp.Before(oldestExp) {
				oldestKey = k
				oldestExp = exp
			}
		}
		if oldestKey != "" {
			delete(h.bootstrapNonces, oldestKey)
		}
	}
	h.bootstrapNonces[nonce] = now.Add(bootstrapNonceTTL)
	return nonce, nil
}

func (h *HTTPServer) consumeBootstrapNonce(nonce string) bool {
	if len(nonce) != 64 {
		return false
	}
	now := time.Now()
	h.nonceMu.Lock()
	defer h.nonceMu.Unlock()
	exp, ok := h.bootstrapNonces[nonce]
	if !ok {
		return false
	}
	delete(h.bootstrapNonces, nonce)
	return now.Before(exp)
}

// EntryURL returns a one-time authenticated bootstrap URL that exchanges a
// short-lived single-use nonce for the HttpOnly session cookie and redirects
// to "/", avoiding leaking the long-lived session token into browser history
// or process argument lists.
func (h *HTTPServer) EntryURL() string {
	nonce, err := h.mintBootstrapNonce()
	if err != nil {
		return h.baseURL + "/"
	}
	return h.baseURL + "/?nonce=" + url.QueryEscape(nonce)
}

// Close gracefully shuts down the local HTTP server.
func (h *HTTPServer) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return h.srv.Shutdown(ctx)
}

func (h *HTTPServer) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", contentSecurityPol)
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (h *HTTPServer) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /", h.handleIndex)
	for _, name := range []string{"style", "dashboard", "controls", "lists", "modals", "settings", "lock", "layout"} {
		asset := name + ".css"
		mux.HandleFunc("GET /"+asset, h.handleStaticAsset("ui/"+asset, "text/css; charset=utf-8"))
	}
	for _, name := range []string{"i18n", "app", "devices", "pairing", "views", "settings", "dialogs"} {
		asset := name + ".js"
		mux.HandleFunc("GET /"+asset, h.handleStaticAsset("ui/"+asset, "application/javascript; charset=utf-8"))
	}
	mux.HandleFunc("GET /favicon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(icon.PNG128())
	})
	mux.HandleFunc("GET /brand-mark.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(icon.MarkPNG())
	})
	mux.HandleFunc("GET /brand-mark-cat.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(icon.MarkCatPNG())
	})
	mux.HandleFunc("GET /brand-mark-portal-back.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(icon.MarkPortalBackPNG())
	})
	mux.HandleFunc("GET /brand-mark-tail.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(icon.MarkTailPNG())
	})
	mux.HandleFunc("GET /brand-mark-portal-front.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(icon.MarkPortalFrontPNG())
	})
	mux.HandleFunc("GET /icon.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		_, _ = w.Write(icon.SVG())
	})
	mux.HandleFunc("GET /api/health", h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("POST /api/auth/entry", h.requireHeaderToken(h.handleAuthEntry))

	// App Lock endpoints (status/unlock/lock require only token auth; changing PIN requires unlocked UI).
	mux.HandleFunc("GET /api/lock/status", h.requireAuth(h.handleLockStatus))
	mux.HandleFunc("POST /api/lock/unlock", h.requireAuth(h.handleLockUnlock))
	mux.HandleFunc("POST /api/lock", h.requireAuth(h.handleLockNow))
	mux.HandleFunc("POST /api/lock/pin", h.requireUnlocked(h.handleSetAppPIN))

	mux.HandleFunc("GET /api/state", h.requireUnlocked(h.handleGetState))
	mux.HandleFunc("POST /api/mode", h.requireUnlocked(h.handleSetMode))
	mux.HandleFunc("POST /api/server/start", h.requireUnlocked(h.handleServerStart))
	mux.HandleFunc("POST /api/server/stop", h.requireUnlocked(h.handleServerStop))
	mux.HandleFunc("POST /api/settings", h.requireUnlocked(h.handleUpdateSettings))
	mux.HandleFunc("POST /api/autostart", h.requireUnlocked(h.handleSetAutostart))

	mux.HandleFunc("POST /api/pair/host", h.requireUnlocked(h.handlePairHost))
	mux.HandleFunc("POST /api/pair/cancel", h.requireUnlocked(h.handlePairCancel))
	mux.HandleFunc("POST /api/pair/join", h.requireUnlocked(h.handlePairJoin))

	mux.HandleFunc("POST /api/services", h.requireUnlocked(h.handleUpsertService))
	mux.HandleFunc("DELETE /api/services/{id}/{protocol}", h.requireUnlocked(h.handleDeleteService))
	mux.HandleFunc("DELETE /api/services/{id}", h.requireUnlocked(h.handleDeleteService))

	mux.HandleFunc("POST /api/peers/{id}/policy", h.requireUnlocked(h.handleUpdatePeerPolicy))
	mux.HandleFunc("POST /api/peers/{id}/rename", h.requireUnlocked(h.handleRenamePeer))
	mux.HandleFunc("POST /api/peers/{id}/ping", h.requireUnlocked(h.handlePingPeer))
	mux.HandleFunc("DELETE /api/peers/{id}", h.requireUnlocked(h.handleRevokePeer))

	mux.HandleFunc("POST /api/forwards", h.requireUnlocked(h.handleStartForward))
	mux.HandleFunc("DELETE /api/forwards/{id}", h.requireUnlocked(h.handleStopForward))
	mux.HandleFunc("DELETE /api/saved-forwards/{id}", h.requireUnlocked(h.handleDeleteSavedForward))

	mux.HandleFunc("POST /api/socks/start", h.requireUnlocked(h.handleStartSOCKS))
	mux.HandleFunc("POST /api/socks/stop", h.requireUnlocked(h.handleStopSOCKS))
	mux.HandleFunc("POST /api/android/dns", h.requireHeaderToken(h.handleAndroidDNS))

	mux.HandleFunc("POST /api/window/show", h.requireHeaderToken(h.handleShowWindow))
	mux.HandleFunc("POST /api/app/quit", h.requireAuth(h.handleQuitApp))
}

func (h *HTTPServer) handleAuthEntry(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"entry_url": h.EntryURL(),
	})
}

func (h *HTTPServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	if qNonce := r.URL.Query().Get("nonce"); qNonce != "" {
		if !h.consumeBootstrapNonce(qNonce) {
			http.Error(w, "Invalid or expired launch link. Please reopen Easy Tailcat.", http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     tokenCookieName,
			Value:    h.ctrl.Token(),
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		})
		// Opening the app via EntryURL always starts locked when a PIN is set.
		// Revoke all server-side unlock sessions when App Lock is enabled so
		// orphaned tokens from closed WebView2 windows cannot stay unlocked.
		if h.ctrl.HasAppLock() {
			h.LockAll()
		} else {
			h.revokeUnlockCookie(r)
		}
		h.clearUnlockCookie(w)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	if r.URL.Query().Get("token") != "" {
		http.Error(w, "Query-string tokens are not accepted. Please reopen Easy Tailcat.", http.StatusForbidden)
		return
	}

	if !h.isAuthorized(r) {
		http.Error(w, "Unauthorized: open Easy Tailcat from the system tray icon.", http.StatusUnauthorized)
		return
	}

	data, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		http.Error(w, "UI asset missing", http.StatusInternalServerError)
		return
	}
	if h.ctrl.HasAppLock() && !h.isUnlocked(r) {
		data = bytes.Replace(data, []byte(`<html lang="zh-Hant">`), []byte(`<html lang="zh-Hant" data-app-locked="true">`), 1)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
}

func (h *HTTPServer) handleStaticAsset(assetPath, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.isAuthorized(r) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		data, err := uiFS.ReadFile(assetPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(data)
	}
}
