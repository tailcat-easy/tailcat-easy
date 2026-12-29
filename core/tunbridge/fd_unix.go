//go:build linux

package tunbridge

import (
	"fmt"

	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
)

// NewFromFD attaches a gVisor netstack directly to an open L3 TUN file
// descriptor (for example from Android's VpnService.Builder.establish().detachFd())
// and forwards all TCP/UDP traffic through dialer.
//
// The caller retains ownership of tunFD and must keep it open until Close returns.
func NewFromFD(tunFD int, dialer ExitDialer, opts Options) (*Bridge, error) {
	if tunFD < 0 {
		return nil, fmt.Errorf("invalid tun fd: %d", tunFD)
	}
	if opts.MTU == 0 {
		opts.MTU = DefaultMTU
	}
	linkEP, err := fdbased.New(&fdbased.Options{
		FDs:            []int{tunFD},
		MTU:            opts.MTU,
		EthernetHeader: false,
	})
	if err != nil {
		return nil, fmt.Errorf("open fdbased tun endpoint: %w", err)
	}
	return NewFromEndpoint(linkEP, dialer, opts)
}
