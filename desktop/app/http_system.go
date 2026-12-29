package app

import (
	"net/http"
	"time"
)

func (h *HTTPServer) handleAndroidDNS(w http.ResponseWriter, r *http.Request) {
	if !h.ctrl.androidMode {
		writeErr(w, http.StatusForbidden, "android mode is not enabled")
		return
	}
	var req struct {
		Servers        []string `json:"servers"`
		NetworkChanged bool     `json:"network_changed"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	updated := SetFallbackDNSServers(req.Servers)
	if req.NetworkChanged {
		h.ctrl.OnNetworkChanged()
	} else if len(updated) > 0 {
		h.ctrl.NotifyNetworkReady()
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": updated})
}

func (h *HTTPServer) handleShowWindow(w http.ResponseWriter, r *http.Request) {
	h.ctrl.mu.Lock()
	cb := h.ctrl.onShowWindow
	h.ctrl.mu.Unlock()
	if cb != nil {
		go cb()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *HTTPServer) handleQuitApp(w http.ResponseWriter, r *http.Request) {
	// Native background service callers authenticate with X-EasyTailcat-Token and
	// must always be able to stop the engine cleanly; browser/UI callers must be
	// unlocked first when App Lock is enabled.
	if !h.tokenMatches(r.Header.Get(tokenHeaderName)) && h.ctrl.HasAppLock() && !h.isUnlocked(r) {
		writeJSON(w, http.StatusLocked, map[string]any{
			"error":  "app locked",
			"code":   "locked",
			"locked": true,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	h.ctrl.mu.Lock()
	cb := h.ctrl.onQuitApp
	h.ctrl.mu.Unlock()
	if cb != nil {
		go func() {
			time.Sleep(100 * time.Millisecond)
			cb()
		}()
	}
}
