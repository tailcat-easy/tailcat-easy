//go:build linux

package app

import (
	"context"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	defaultPublicDNSServers = []string{"1.1.1.1:53", "8.8.8.8:53", "9.9.9.9:53"}
	fallbackDNSMu           sync.RWMutex
	fallbackDNSServers      = append([]string(nil), defaultPublicDNSServers...)
	dnsInitOnce             sync.Once
)

func init() {
	// Install the pure-Go fallback resolver strictly before any goroutines start
	// when running on Android (where /etc/resolv.conf does not exist) so
	// net.DefaultResolver is never mutated concurrently.
	if runtime.GOOS == "android" || os.Getenv("EASY_TAILCAT_ANDROID") == "1" {
		InstallAndroidDefaultResolver()
		return
	}
	if fi, err := os.Stat("/etc/resolv.conf"); err != nil || fi.Size() == 0 {
		InstallAndroidDefaultResolver()
	}
}

// InstallAndroidDefaultResolver replaces net.DefaultResolver with a pure-Go
// resolver backed by fallbackDNSServers. Must be called during process startup
// before background networking goroutines are launched.
func InstallAndroidDefaultResolver() {
	if env := strings.TrimSpace(os.Getenv("EASY_TAILCAT_DNS")); env != "" {
		SetFallbackDNSServers(strings.Split(env, ","))
	}
	dnsInitOnce.Do(func() {
		dialer := &net.Dialer{Timeout: 4 * time.Second}
		net.DefaultResolver = &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				fallbackDNSMu.RLock()
				servers := append([]string(nil), fallbackDNSServers...)
				fallbackDNSMu.RUnlock()

				var lastErr error
				for _, srv := range servers {
					c, err := dialer.DialContext(ctx, network, srv)
					if err == nil {
						return c, nil
					}
					lastErr = err
				}
				return nil, lastErr
			},
		}
	})
}

// InitAndroidDNSFallback seeds the thread-safe fallback DNS server list from
// EASY_TAILCAT_DNS (used by Controller initialization without mutating
// net.DefaultResolver after goroutines may already be active).
func InitAndroidDNSFallback(force bool) {
	if !force && os.Getenv("EASY_TAILCAT_ANDROID") != "1" {
		if fi, err := os.Stat("/etc/resolv.conf"); err == nil && fi.Size() > 0 {
			return
		}
	}
	if env := strings.TrimSpace(os.Getenv("EASY_TAILCAT_DNS")); env != "" {
		SetFallbackDNSServers(strings.Split(env, ","))
	}
}

// SetFallbackDNSServers replaces the active DNS resolver list (used by Android
// when Wi-Fi / cellular link properties change).
func SetFallbackDNSServers(raw []string) []string {
	var cleaned []string
	seen := make(map[string]struct{})
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if host, portStr, err := net.SplitHostPort(s); err == nil {
			ip := net.ParseIP(host)
			port, portErr := strconv.Atoi(portStr)
			if ip == nil || portErr != nil || port < 1 || port > 65535 {
				continue
			}
			s = net.JoinHostPort(ip.String(), strconv.Itoa(port))
		} else if ip := net.ParseIP(s); ip != nil {
			s = net.JoinHostPort(ip.String(), "53")
		} else {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		cleaned = append(cleaned, s)
	}
	// Always keep public fallbacks at the end in case Android link DNS is unreachable.
	for _, fb := range defaultPublicDNSServers {
		if _, dup := seen[fb]; !dup {
			cleaned = append(cleaned, fb)
		}
	}
	fallbackDNSMu.Lock()
	fallbackDNSServers = cleaned
	fallbackDNSMu.Unlock()
	return cleaned
}
