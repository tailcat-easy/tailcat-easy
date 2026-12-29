package app

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/store"
	"github.com/tailcat-easy/tailcat-easy/core/tunnel"
)

func (h *HTTPServer) handleGetState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.ctrl.SnapshotState())
}

func (h *HTTPServer) handleSetMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string `json:"mode"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.ctrl.SetMode(req.Mode); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handleServerStart(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	addr, err := h.ctrl.StartServer(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tailcat_addr": addr,
		"state":        h.ctrl.SnapshotState(),
	})
}

func (h *HTTPServer) handleServerStop(w http.ResponseWriter, r *http.Request) {
	if err := h.ctrl.StopServer(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceName         *string `json:"device_name"`
		Language           *string `json:"language"`
		EnableExitNode     *bool   `json:"enable_exit_node"`
		AllowRemoteControl *bool   `json:"allow_remote_control"`
		ForceDERP          *bool   `json:"force_derp"`
		RestrictPorts      *bool   `json:"restrict_ports"`
		AutoStartServer    *bool   `json:"auto_start_server"`
		AutoStartSOCKS     *bool   `json:"auto_start_socks"`
		KeepAwake          *bool   `json:"keep_awake"`
		SOCKSListenAddr    *string `json:"socks_listen_addr"`
		DefaultExitPeer    *string `json:"default_exit_peer"`
		SOCKSRemoteDNS     *bool   `json:"socks_remote_dns"`
		RendezvousURL      *string `json:"rendezvous_url"`
		DERPMapURL         *string `json:"derp_map_url"`
		CustomDERP         *string `json:"custom_derp"`
		CustomDERPSTUNPort *int    `json:"custom_derp_stun_port"`
		CustomDERPInsecure *bool   `json:"custom_derp_insecure"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	var nextLang string
	if req.Language != nil {
		var ok bool
		nextLang, ok = store.NormalizeLanguage(*req.Language)
		if !ok {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("unsupported language %q (expected en, zh-CN, zh-TW, or auto)", *req.Language))
			return
		}
	}

	curSettings := h.ctrl.Node().Store().Snapshot().Settings
	wantCustomDERPUpdate := req.CustomDERP != nil || req.CustomDERPSTUNPort != nil || req.CustomDERPInsecure != nil
	nextCustomDERP := curSettings.CustomDERP
	nextCustomSTUN := curSettings.CustomDERPSTUNPort
	nextCustomInsec := curSettings.CustomDERPInsecure
	if wantCustomDERPUpdate {
		if req.CustomDERP != nil {
			nextCustomDERP = strings.TrimSpace(*req.CustomDERP)
		}
		if req.CustomDERPSTUNPort != nil {
			nextCustomSTUN = *req.CustomDERPSTUNPort
		}
		if req.CustomDERPInsecure != nil {
			nextCustomInsec = *req.CustomDERPInsecure
		}
		if nextCustomDERP != "" {
			if _, err := tunnel.ParseCustomDERP(nextCustomDERP, nextCustomSTUN, nextCustomInsec); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		} else {
			nextCustomSTUN = 0
			nextCustomInsec = false
		}
	}

	if req.SOCKSListenAddr != nil && strings.TrimSpace(*req.SOCKSListenAddr) != "" {
		if err := tunnel.ValidateLoopbackListenAddr(*req.SOCKSListenAddr); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	if req.DeviceName != nil && strings.TrimSpace(*req.DeviceName) != "" {
		if err := h.ctrl.Node().Store().SetIdentityMeta(*req.DeviceName, ""); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	derpMapChanged := false
	err := h.ctrl.Node().Store().UpdateSettings(func(s *store.Settings) {
		if req.Language != nil {
			s.Language = nextLang
		}
		if req.EnableExitNode != nil {
			s.EnableExitNode = *req.EnableExitNode
		}
		if req.AllowRemoteControl != nil {
			s.AllowRemoteControl = *req.AllowRemoteControl
		}
		if req.RestrictPorts != nil {
			s.RestrictPorts = *req.RestrictPorts
		}
		if req.AutoStartServer != nil {
			s.AutoStartServer = *req.AutoStartServer
		}
		if req.AutoStartSOCKS != nil {
			s.AutoStartSOCKS = *req.AutoStartSOCKS
		}
		if req.KeepAwake != nil {
			s.KeepAwake = *req.KeepAwake
		}
		if req.SOCKSListenAddr != nil && strings.TrimSpace(*req.SOCKSListenAddr) != "" {
			s.SOCKSListenAddr = strings.TrimSpace(*req.SOCKSListenAddr)
		}
		if req.DefaultExitPeer != nil {
			s.DefaultExitPeer = strings.TrimSpace(*req.DefaultExitPeer)
		}
		if req.SOCKSRemoteDNS != nil {
			s.SOCKSRemoteDNS = *req.SOCKSRemoteDNS
		}
		if req.RendezvousURL != nil {
			s.RendezvousURL = strings.TrimSpace(*req.RendezvousURL)
		}
		if req.DERPMapURL != nil {
			nextMap := strings.TrimSpace(*req.DERPMapURL)
			if nextMap != s.DERPMapURL {
				derpMapChanged = true
			}
			s.DERPMapURL = nextMap
		}
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if req.AllowRemoteControl != nil {
		if *req.AllowRemoteControl {
			h.ctrl.appendLog("WARNING: opt-in remote control ENABLED (authorized clients/AI may run commands and access files)")
		} else {
			h.ctrl.appendLog("remote control disabled")
		}
	}
	if req.EnableExitNode != nil || req.AllowRemoteControl != nil || req.RestrictPorts != nil {
		h.ctrl.Node().Server().EnforcePolicy()
	}

	if wantCustomDERPUpdate {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := h.ctrl.SetCustomDERP(ctx, nextCustomDERP, nextCustomSTUN, nextCustomInsec); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	} else if derpMapChanged && curSettings.CustomDERP == "" {
		_ = h.ctrl.Node().Store().SetLastAddr("")
		_ = h.ctrl.Node().Clients().Close()
	}

	if req.ForceDERP != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := h.ctrl.SetForceDERP(ctx, *req.ForceDERP); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	h.ctrl.notifyTray()
	writeJSON(w, http.StatusOK, map[string]any{"state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handleSetAutostart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.ctrl.SetAutostart(req.Enabled); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": h.ctrl.SnapshotState()})
}
