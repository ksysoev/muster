//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package claude

import "os/exec"

// setProcessGroup does nothing on this platform.
func setProcessGroup(_ *exec.Cmd) {}
