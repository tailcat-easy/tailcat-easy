package store

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestUnsupportedVersionPreserved(t *testing.T) {
	for name, version := range map[string]any{
		"missing": nil, "zero": 0, "negative": -1, "future": StateVersion + 1,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(st.Path())
			if err != nil {
				t.Fatal(err)
			}
			var state map[string]any
			if err = json.Unmarshal(data, &state); err != nil {
				t.Fatal(err)
			}
			if version == nil {
				delete(state, "version")
			} else {
				state["version"] = version
			}
			raw, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(st.Path(), raw, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = Open(dir); err == nil {
				t.Fatal("accepted unsupported schema")
			}
			if err = st.UpdateSettings(func(s *Settings) { s.Mode = "client" }); err == nil {
				t.Fatal("stale process updated unsupported schema")
			}
			data, err = os.ReadFile(st.Path())
			if err != nil || !bytes.Equal(data, raw) {
				t.Fatal("changed unsupported state file")
			}
		})
	}
}
