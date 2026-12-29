//go:build unix

package control

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// configureProcessTree starts cmd in its own process group and, when cmd's
// context is done, SIGKILLs the entire group (the shell plus any pipeline
// members or background children it spawned) instead of only the direct child.
func configureProcessTree(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		pid := cmd.Process.Pid
		err := syscall.Kill(-pid, syscall.SIGKILL)
		if err == nil {
			return nil
		}
		if errors.Is(err, syscall.ESRCH) {
			// Group already gone; make sure the direct child is dead too.
			if kerr := cmd.Process.Kill(); kerr != nil && !errors.Is(kerr, os.ErrProcessDone) {
				return kerr
			}
			return os.ErrProcessDone
		}
		// Fall back to killing just the direct child (e.g. EPERM on some
		// sandboxed platforms); WaitDelay still bounds pipe draining.
		return cmd.Process.Kill()
	}
}

// openReadNoBlock opens path read-only with O_NONBLOCK so an unannounced FIFO
// swapped in after os.Stat cannot block the handler goroutine indefinitely.
func openReadNoBlock(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
