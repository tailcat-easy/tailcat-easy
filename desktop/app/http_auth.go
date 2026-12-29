package app

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
)

func (h *HTTPServer) tokenMatches(candidate string) bool {
	if candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(h.ctrl.Token())) == 1
}

func (h *HTTPServer) isAuthorized(r *http.Request) bool {
	if h.tokenMatches(r.Header.Get(tokenHeaderName)) {
		return true
	}
	if ck, err := r.Cookie(tokenCookieName); err == nil && h.tokenMatches(ck.Value) {
		return true
	}
	return false
}

func (h *HTTPServer) isAllowedOrigin(origin string) bool {
	if origin == "" || origin == h.baseURL {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" {
		return false
	}
	_, boundPort, err := net.SplitHostPort(h.ln.Addr().String())
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return u.Port() == boundPort && (host == "127.0.0.1" || host == "localhost" || host == "::1")
}

func (h *HTTPServer) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Reject cross-origin browser requests as defense in depth against CSRF.
		if origin := r.Header.Get("Origin"); !h.isAllowedOrigin(origin) {
			h.ctrl.appendLog("rejected cross-origin request: origin=%q host=%q path=%s", origin, r.Host, r.URL.Path)
			writeErr(w, http.StatusForbidden, "cross-origin request rejected")
			return
		}
		if !h.isAuthorized(r) {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

// requireHeaderToken restricts internal native-only endpoints to callers
// authenticating with X-EasyTailcat-Token, rejecting cookie-only browser
// sessions (including locked UI sessions).
func (h *HTTPServer) requireHeaderToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); !h.isAllowedOrigin(origin) {
			h.ctrl.appendLog("rejected cross-origin request: origin=%q host=%q path=%s", origin, r.Host, r.URL.Path)
			writeErr(w, http.StatusForbidden, "cross-origin request rejected")
			return
		}
		if !h.tokenMatches(r.Header.Get(tokenHeaderName)) {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

func (h *HTTPServer) requireUnlocked(next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if h.ctrl.HasAppLock() && !h.isUnlocked(r) {
			writeJSON(w, http.StatusLocked, map[string]any{
				"error":  "app locked",
				"code":   "locked",
				"locked": true,
			})
			return
		}
		next(w, r)
	})
}

func (h *HTTPServer) isUnlocked(r *http.Request) bool {
	if !h.ctrl.HasAppLock() {
		return true
	}
	ck, err := r.Cookie(unlockCookieName)
	if err != nil || ck.Value == "" {
		return false
	}
	cand := []byte(ck.Value)
	h.lockMu.Lock()
	defer h.lockMu.Unlock()
	for tok := range h.unlockSessions {
		if subtle.ConstantTimeCompare(cand, []byte(tok)) == 1 {
			return true
		}
	}
	return false
}

func (h *HTTPServer) issueUnlockSessionLocked() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	if len(h.unlockSessions) >= 16 {
		clear(h.unlockSessions)
	}
	h.unlockSessions[tok] = struct{}{}
	return tok, nil
}

func (h *HTTPServer) setUnlockCookie(w http.ResponseWriter, tok string) {
	http.SetCookie(w, &http.Cookie{
		Name:     unlockCookieName,
		Value:    tok,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func (h *HTTPServer) clearUnlockCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     unlockCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func (h *HTTPServer) revokeUnlockCookie(r *http.Request) {
	ck, err := r.Cookie(unlockCookieName)
	if err != nil || ck.Value == "" {
		return
	}
	h.lockMu.Lock()
	delete(h.unlockSessions, ck.Value)
	h.lockMu.Unlock()
}

func (h *HTTPServer) lockRetryAfterLocked(now time.Time) int {
	if now.Before(h.lockedUntil) {
		return int(math.Ceil(h.lockedUntil.Sub(now).Seconds()))
	}
	return 0
}

func (h *HTTPServer) handleLockStatus(w http.ResponseWriter, r *http.Request) {
	enabled, lang, devName := h.ctrl.LockMeta()
	locked := enabled && !h.isUnlocked(r)
	h.lockMu.Lock()
	retryAfter := h.lockRetryAfterLocked(time.Now())
	h.lockMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":         enabled,
		"locked":          locked,
		"language":        lang,
		"device_name":     devName,
		"retry_after_sec": retryAfter,
	})
}

func (h *HTTPServer) handleLockUnlock(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PIN string `json:"pin"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !h.ctrl.HasAppLock() {
		writeJSON(w, http.StatusOK, map[string]any{
			"unlocked": true,
			"state":    h.ctrl.SnapshotState(),
		})
		return
	}

	h.pinVerifyMu.Lock()
	defer h.pinVerifyMu.Unlock()

	now := time.Now()
	h.lockMu.Lock()
	if retry := h.lockRetryAfterLocked(now); retry > 0 {
		h.lockMu.Unlock()
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":           "too many attempts",
			"code":            "rate_limited",
			"retry_after_sec": retry,
		})
		return
	}
	h.lockMu.Unlock()

	if !h.ctrl.VerifyAppPIN(req.PIN) {
		retry := h.recordPINFailure()
		status := http.StatusUnauthorized
		code := "wrong_pin"
		if retry > 0 {
			status = http.StatusTooManyRequests
			code = "rate_limited"
		}
		writeJSON(w, status, map[string]any{
			"error":           "incorrect passcode",
			"code":            code,
			"retry_after_sec": retry,
		})
		return
	}

	h.lockMu.Lock()
	h.failedAttempts = 0
	h.lockedUntil = time.Time{}
	tok, err := h.issueUnlockSessionLocked()
	h.lockMu.Unlock()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.setUnlockCookie(w, tok)
	writeJSON(w, http.StatusOK, map[string]any{
		"unlocked": true,
		"state":    h.ctrl.SnapshotState(),
	})
}

func (h *HTTPServer) recordPINFailure() int {
	h.lockMu.Lock()
	defer h.lockMu.Unlock()
	h.failedAttempts++
	var retry int
	switch {
	case h.failedAttempts >= 9:
		h.lockedUntil = time.Now().Add(60 * time.Second)
		retry = 60
	case h.failedAttempts >= 7:
		h.lockedUntil = time.Now().Add(30 * time.Second)
		retry = 30
	case h.failedAttempts >= 5:
		h.lockedUntil = time.Now().Add(15 * time.Second)
		retry = 15
	}
	return retry
}

func (h *HTTPServer) handleLockNow(w http.ResponseWriter, r *http.Request) {
	h.LockAll()
	h.clearUnlockCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{
		"locked": h.ctrl.HasAppLock(),
	})
}

func (h *HTTPServer) handleSetAppPIN(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPIN string `json:"current_pin"`
		NewPIN     string `json:"new_pin"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	h.pinVerifyMu.Lock()
	defer h.pinVerifyMu.Unlock()

	if h.ctrl.HasAppLock() {
		h.lockMu.Lock()
		retry := h.lockRetryAfterLocked(time.Now())
		h.lockMu.Unlock()
		if retry > 0 {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"error":           "too many attempts",
				"code":            "rate_limited",
				"retry_after_sec": retry,
			})
			return
		}
	}

	if err := h.ctrl.SetAppPIN(req.CurrentPIN, req.NewPIN); err != nil {
		switch {
		case errors.Is(err, ErrAppPINRequired):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "code": "current_pin_required"})
		case errors.Is(err, ErrAppPINIncorrect):
			retry := h.recordPINFailure()
			status := http.StatusUnauthorized
			code := "wrong_pin"
			if retry > 0 {
				status = http.StatusTooManyRequests
				code = "rate_limited"
			}
			writeJSON(w, status, map[string]any{
				"error":           err.Error(),
				"code":            code,
				"retry_after_sec": retry,
			})
		case errors.Is(err, store.ErrInvalidAppPIN):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "code": "invalid_pin"})
		default:
			writeErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}

	h.lockMu.Lock()
	h.failedAttempts = 0
	h.lockedUntil = time.Time{}
	clear(h.unlockSessions)
	var tok string
	var tokErr error
	if req.NewPIN != "" {
		tok, tokErr = h.issueUnlockSessionLocked()
	}
	h.lockMu.Unlock()

	if tokErr != nil {
		writeErr(w, http.StatusInternalServerError, tokErr.Error())
		return
	}
	if req.NewPIN != "" {
		h.setUnlockCookie(w, tok)
	} else {
		h.clearUnlockCookie(w)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"app_lock_enabled": req.NewPIN != "",
		"state":            h.ctrl.SnapshotState(),
	})
}
