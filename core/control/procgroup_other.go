//go:build !unix && !windows

package control

import (
	"os"
	"os/exec"
)

// configureProcessTree is a no-op on platforms without process groups; the
// default exec.Cmd cancellation (kill the direct child) plus WaitDelay applies.
func configureProcessTree(cmd *exec.Cmd) {}

func openReadNoBlock(path string) (*os.File, error) {
	return os.Open(path)
}
