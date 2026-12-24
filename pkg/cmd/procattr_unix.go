//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// ownProcessGroup makes cmd run in a process group of its own, which signals of the terminal do not reach, and makes
// the end of its context kill the whole group. cmd must have a context.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}

		if err != nil {
			return fmt.Errorf("failed to kill the process group %d: %w", cmd.Process.Pid, err)
		}

		return nil
	}
}
