//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// configureCloudCommandCancellation starts the command in its own process group so
// cancellation also kills descendants that inherited its output pipes.
func configureCloudCommandCancellation(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
