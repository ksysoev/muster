//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package kiro

import (
	"errors"
	"os/exec"
	"syscall"
)

// setProcessGroup makes cmd run in a process group of its own.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
