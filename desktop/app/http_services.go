package app

import (
	"net/http"

	"github.com/tailcat-easy/tailcat-easy/core/store"
)

func (h *HTTPServer) handleUpsertService(w http.ResponseWriter, r *http.Request) {
	var rule store.ServiceRule
	if err := decodeJSON(r, &rule); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.ctrl.Node().Store().UpsertService(rule); err != nil {
		writeAPIError(w, err)
		return
	}
	h.ctrl.Node().Server().EnforcePolicy()
	h.ctrl.appendLog("service saved: %s (%d/%s -> %s, enabled=%v)", rule.Name, rule.ListenPort, rule.NormalizedProtocol(), rule.Target, rule.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{"state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handleDeleteService(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	remove := h.ctrl.Node().Store().RemoveService
	if proto := r.PathValue("protocol"); proto != "" {
		id += "/" + proto
		remove = h.ctrl.Node().Store().RemoveServiceByKey
	}
	ok, err := remove(id)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "service not found")
		return
	}
	h.ctrl.Node().Server().EnforcePolicy()
	h.ctrl.appendLog("service removed: %s", id)
	writeJSON(w, http.StatusOK, map[string]any{"state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handleStartForward(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PeerName     string `json:"peer_name"`
		LocalAddr    string `json:"local_addr"`
		RemotePort   uint16 `json:"remote_port"`
		RemoteTarget string `json:"remote_target"`
		Save         bool   `json:"save"`
		AutoStart    bool   `json:"auto_start"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	af, err := h.ctrl.StartForward(req.PeerName, req.LocalAddr, req.RemotePort, req.RemoteTarget, req.Save, req.AutoStart)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"forward": af, "state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handleStopForward(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !h.ctrl.StopForward(id) {
		writeErr(w, http.StatusNotFound, "active forward not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handleDeleteSavedForward(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ok, err := h.ctrl.Node().Store().RemoveSavedForward(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "saved forward not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handleStartSOCKS(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ListenAddr string `json:"listen_addr"`
		ExitPeer   string `json:"exit_peer"`
		RemoteDNS  bool   `json:"remote_dns"`
		SaveAsAuto bool   `json:"save_as_auto"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	meta, err := h.ctrl.startSOCKS(req.ListenAddr, req.ExitPeer, req.RemoteDNS, req.SaveAsAuto)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"socks": meta, "state": h.ctrl.SnapshotState()})
}

func (h *HTTPServer) handleStopSOCKS(w http.ResponseWriter, r *http.Request) {
	h.ctrl.StopSOCKS()
	writeJSON(w, http.StatusOK, map[string]any{"state": h.ctrl.SnapshotState()})
}
