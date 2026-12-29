//go:build windows

package control

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// createNoWindow (Win32 CREATE_NO_WINDOW) prevents Windows GUI processes
// (-H windowsgui) from briefly flashing a console window when spawning
// powershell.exe or cmd.exe for remote control commands.
const createNoWindow = 0x08000000

// configureProcessTree hides any console window spawned by a Windows GUI host
// and makes cancellation of cmd's context terminate the whole process tree
// (powershell/cmd plus any children it spawned) using "taskkill /T /F",
// falling back to killing only the direct child.
func configureProcessTree(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		pid := cmd.Process.Pid

		taskkill := "taskkill.exe"
		if root := os.Getenv("SystemRoot"); root != "" {
			candidate := filepath.Join(root, "System32", "taskkill.exe")
			if _, err := os.Stat(candidate); err == nil {
				taskkill = candidate
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		tk := exec.CommandContext(ctx, taskkill, "/T", "/F", "/PID", strconv.Itoa(pid))
		tk.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		tkErr := tk.Run()

		// Always also kill the direct child in case taskkill is unavailable
		// or failed; ignore "already finished".
		if err := cmd.Process.Kill(); err != nil {
			if tkErr == nil {
				return nil
			}
			return err
		}
		return nil
	}
}

func openReadNoBlock(path string) (*os.File, error) {
	return os.Open(path)
}
