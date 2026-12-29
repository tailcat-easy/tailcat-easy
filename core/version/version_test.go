package version

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersionPrecedence(t *testing.T) {
	biTagged := &debug.BuildInfo{
		Main: debug.Module{Version: "v0.3.0"},
	}
	biVCS := &debug.BuildInfo{
		Main: debug.Module{Version: "(devel)"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "1234567890abcdef0"},
			{Key: "vcs.modified", Value: "true"},
		},
	}
	biCleanVCS := &debug.BuildInfo{
		Main: debug.Module{Version: "(devel)"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "1234567890abcdef0"},
			{Key: "vcs.modified", Value: "false"},
		},
	}

	if got := Resolve("v1.0.0", biTagged); got != "v1.0.0" {
		t.Fatalf("explicit override: got %q, want v1.0.0", got)
	}
	if got := Resolve("dev", biTagged); got != "v0.3.0" {
		t.Fatalf("module version fallback: got %q, want v0.3.0", got)
	}
	if got := Resolve("(devel)", biTagged); got != "v0.3.0" {
		t.Fatalf("devel placeholder fallback: got %q, want v0.3.0", got)
	}
	if got := Resolve("", biVCS); got != "dev-1234567-dirty" {
		t.Fatalf("dirty vcs fallback: got %q, want dev-1234567-dirty", got)
	}
	if got := Resolve("", biCleanVCS); got != "dev-1234567" {
		t.Fatalf("clean vcs fallback: got %q, want dev-1234567", got)
	}
	if got := Resolve("", nil); got != "dev" {
		t.Fatalf("nil build info fallback: got %q, want dev", got)
	}
}

func TestSetAndCurrent(t *testing.T) {
	prev := override
	t.Cleanup(func() {
		mu.Lock()
		override = prev
		mu.Unlock()
	})

	Set("v0.3.0")
	if got := Current(); got != "v0.3.0" {
		t.Fatalf("Current() after Set(v0.3.0) = %q", got)
	}
	// Placeholder Set calls must not clobber a stamped version.
	Set("dev")
	if got := Current(); got != "v0.3.0" {
		t.Fatalf("Current() after Set(dev) = %q, want v0.3.0", got)
	}
}
