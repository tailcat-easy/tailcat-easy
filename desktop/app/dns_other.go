//go:build !linux

package app

// InstallAndroidDefaultResolver is a no-op on non-Linux platforms.
func InstallAndroidDefaultResolver() {}

// InitAndroidDNSFallback is a no-op on non-Linux platforms.
func InitAndroidDNSFallback(force bool) {}

// SetFallbackDNSServers is a no-op on non-Linux platforms.
func SetFallbackDNSServers(raw []string) []string {
	return raw
}
