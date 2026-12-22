//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package kiro

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// setProcessGroup makes cmd run in a process group of its own, and makes the end of its context kill the whole group.
// cmd must have a context.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}

		return err
	}
}

// setSession makes cmd run in a session of its own, without a controlling terminal, so that the signals of muster's
// terminal never reach it.
func setSession(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// processExists reports whether a process with the id pid exists, also one of another user.
func processExists(pid int) bool {
	if pid <= 0 {
		return false
	}

	err := syscall.Kill(pid, 0)

	return err == nil || errors.Is(err, syscall.EPERM)
}

// ownProcess reports whether a process with the id pid exists and muster may signal it: one of another user is not.
func ownProcess(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}
