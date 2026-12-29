package app

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/node"
	"github.com/tailcat-easy/tailcat-easy/core/store"
)

func (h *HTTPServer) handlePairHost(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Alias              string   `json:"alias"`
		AllowExitNode      bool     `json:"allow_exit_node"`
		AllowExitLAN       bool     `json:"allow_exit_lan"`
		AllowRemoteControl bool     `json:"allow_remote_control"`
		AllowedPorts       []uint16 `json:"allowed_ports"`
		TimeoutSec         int      `json:"timeout_sec"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := store.ValidatePorts(req.AllowedPorts); err != nil {
		writeAPIError(w, err)
		return
	}
	timeout := 5 * time.Minute
	if req.TimeoutSec > 0 {
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}
	sess, err := h.ctrl.StartHostPairing(node.PairOptions{
		Alias:               req.Alias,
		GrantExitNode:       req.AllowExitNode,
		GrantExitLAN:        req.AllowExitLAN,
		GrantRemoteControl:  req.AllowRemoteControl,
		AllowedPorts:        req.AllowedPorts,
		AdvertiseServerAddr: true,
	}, timeout)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pairing": sess,
		"state":   h.ctrl.SnapshotState(),
	})
}

func (h *HTTPServer) handlePairCancel(w http.ResponseWriter, r *http.Request) {
	h.ctrl.CancelHostPairing()
	writeJSON(w, http.StatusOK, map[string]any{"state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handlePairJoin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code            string `json:"code"`
		Alias           string `json:"alias"`
		AdvertiseServer bool   `json:"advertise_server"`
		AllowExitNode   bool   `json:"allow_exit_node"`
		AllowExitLAN    bool   `json:"allow_exit_lan"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		writeErr(w, http.StatusBadRequest, "pairing code is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	out, err := h.ctrl.JoinPairing(ctx, req.Code, node.PairOptions{
		Alias:               req.Alias,
		AdvertiseServerAddr: req.AdvertiseServer,
		GrantExitNode:       req.AllowExitNode,
		GrantExitLAN:        req.AllowExitLAN,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"outcome": out,
		"state":   h.ctrl.SnapshotState(),
	})
}
