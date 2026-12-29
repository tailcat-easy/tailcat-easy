//go:build !windows

package rendezvousservertest

import "syscall"

const (
	reset   = syscall.ECONNRESET
	aborted = syscall.ECONNABORTED
)
