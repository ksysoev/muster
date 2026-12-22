//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package kiro

import (
	"os"
	"os/exec"
)

// setProcessGroup does nothing on this platform.
func setProcessGroup(_ *exec.Cmd) {}

// setSession does nothing on this platform.
func setSession(_ *exec.Cmd) {}

// processExists reports whether a process with the id pid exists, as far as this platform tells.
func processExists(pid int) bool {
	if pid <= 0 {
		return false
	}

	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}

	_ = p.Release()

	return true
}

// ownProcess reports whether a process with the id pid exists, as processExists; this platform does not tell whose it
// is.
func ownProcess(pid int) bool {
	return processExists(pid)
}
