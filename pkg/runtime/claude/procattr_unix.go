//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package claude

import (
	"os/exec"
	"syscall"
)

// setProcessGroup makes cmd run in a process group of its own.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
