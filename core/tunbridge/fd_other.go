//go:build !linux

package tunbridge

import "errors"

// NewFromFD is only supported on Linux and Android platforms where gVisor fdbased rawfile is available.
func NewFromFD(tunFD int, dialer ExitDialer, opts Options) (*Bridge, error) {
	return nil, errors.New("tun fd exit-node bridge is only supported on linux and android")
}
