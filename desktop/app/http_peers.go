package app

import (
	"context"
	"net/http"
	"time"

	"github.com/tailcat-easy/tailcat-easy/core/node"
)

func (h *HTTPServer) handleUpdatePeerPolicy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req node.PeerPolicyPatch
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	peer, err := h.ctrl.updatePeerPolicy(id, req)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	if req.AllowRemoteControl != nil {
		if *req.AllowRemoteControl {
			h.ctrl.appendLog("WARNING: granted remote control (commands/files) to peer %q", peer.Name)
		} else {
			h.ctrl.appendLog("revoked remote control permission from peer %q", peer.Name)
		}
	}
	h.ctrl.appendLog("updated policy for peer %s", peer.Name)
	writeJSON(w, http.StatusOK, map[string]any{"peer": peer, "state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handleRenamePeer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	peer, err := h.ctrl.renamePeer(id, req.Name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"peer": peer, "state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handlePingPeer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	info, err := h.ctrl.Node().Clients().PingPeer(ctx, id)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	resp := map[string]any{
		"peer_name":  info.PeerName,
		"derp_ms":    info.DERPLatency.Milliseconds(),
		"disco_ms":   info.DiscoRTT.Milliseconds(),
		"direct":     info.Direct,
		"endpoint":   info.Endpoint,
		"relay_code": info.RelayCode,
	}
	if info.DiscoErr != "" {
		resp["disco_err"] = info.DiscoErr
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *HTTPServer) handleRevokePeer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	removed, err := h.ctrl.revokePeer(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	h.ctrl.appendLog("revoked peer %s", removed.Name)
	h.ctrl.notifyTray()
	writeJSON(w, http.StatusOK, map[string]any{"state": h.ctrl.SnapshotState()})
}
