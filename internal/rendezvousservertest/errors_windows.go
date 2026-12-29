package rendezvousservertest

import "syscall"

const (
	reset   = syscall.WSAECONNRESET
	aborted = syscall.WSAECONNABORTED
)
