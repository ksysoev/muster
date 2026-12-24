//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package proc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// setGroup makes cmd run in a process group of its own, and with GroupKilled makes the end of its context kill the
// whole group. cmd must have a context.
func setGroup(cmd *exec.Cmd, g Group) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if g != GroupKilled {
		return
	}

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
