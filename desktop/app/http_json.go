package app

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/tailcat-easy/tailcat-easy/core/store"
)

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	return json.Unmarshal(body, dst)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	kind := strings.ToLower(strings.ReplaceAll(http.StatusText(code), " ", "_"))
	if code == http.StatusBadRequest {
		kind = "invalid_argument"
	}
	writeJSON(w, code, map[string]string{"error": msg, "code": kind})
}

func writeAPIError(w http.ResponseWriter, err error) {
	var invalid *store.ValidationError
	switch {
	case errors.As(err, &invalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": invalid.Error(), "code": "invalid_argument", "field": invalid.Field})
	case errors.Is(err, store.ErrAmbiguousService):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "ambiguous_service"})
	case errors.Is(err, store.ErrPeerNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error(), "code": "peer_not_found"})
	default:
		writeErr(w, http.StatusInternalServerError, "internal server error")
	}
}
