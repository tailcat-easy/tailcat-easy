// Package version resolves the running Easy Tailcat build version from
// ldflags overrides or Go module build metadata (debug.ReadBuildInfo).
package version

import (
	"runtime/debug"
	"strings"
	"sync"
)

// Version may be stamped at build time via:
//
//	-ldflags "-X github.com/tailcat-easy/tailcat-easy/core/version.Version=v0.3.0"
var Version = "dev"

var (
	mu       sync.RWMutex
	override string
)

// Set propagates a main-package ldflags version (such as `-X main.version=...`)
// into the shared version resolver used by CLI, GUI, MCP, and pairing clients.
func Set(v string) {
	v = strings.TrimSpace(v)
	if isPlaceholder(v) {
		return
	}
	mu.Lock()
	override = v
	mu.Unlock()
}

// Current returns the resolved version string, preferring an explicit ldflags
// stamp, then Go module version from debug.ReadBuildInfo (e.g. `go install`),
// then VCS revision metadata, and finally "dev".
func Current() string {
	mu.RLock()
	ov := override
	mu.RUnlock()

	if !isPlaceholder(ov) {
		return ov
	}
	if !isPlaceholder(Version) {
		return strings.TrimSpace(Version)
	}
	bi, _ := debug.ReadBuildInfo()
	return Resolve("", bi)
}

// Resolve computes a version string from an explicit override and BuildInfo.
func Resolve(explicit string, bi *debug.BuildInfo) string {
	explicit = strings.TrimSpace(explicit)
	if !isPlaceholder(explicit) {
		return explicit
	}
	if bi != nil {
		mv := strings.TrimSpace(bi.Main.Version)
		if mv != "" && mv != "(devel)" {
			return mv
		}
		var rev string
		var dirty bool
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = strings.TrimSpace(s.Value)
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
		if rev != "" {
			if len(rev) > 7 {
				rev = rev[:7]
			}
			if dirty {
				return "dev-" + rev + "-dirty"
			}
			return "dev-" + rev
		}
	}
	return "dev"
}

func isPlaceholder(v string) bool {
	v = strings.TrimSpace(v)
	return v == "" || v == "dev" || v == "(devel)"
}
