package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tailcat-easy/tailcat-easy/core/store"
)

func TestAPIErrorCodes(t *testing.T) {
	for _, tc := range []struct {
		err         error
		status      int
		code, field string
	}{
		{&store.ValidationError{Field: "port", Message: "bad port"}, 400, "invalid_argument", "port"},
		{fmt.Errorf("lookup: %w", store.ErrPeerNotFound), 404, "peer_not_found", ""},
		{store.ErrAmbiguousService, 409, "ambiguous_service", ""},
		{errors.New("private path"), 500, "internal_server_error", ""},
	} {
		w := httptest.NewRecorder()
		writeAPIError(w, tc.err)
		var body map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != tc.status || body["code"] != tc.code || body["field"] != tc.field || body["error"] == "" || strings.Contains(w.Body.String(), "private path") {
			t.Errorf("%v: %d %v", tc.err, w.Code, body)
		}
	}
}
