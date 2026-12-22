//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package proc

import "os/exec"

// setGroup does nothing on this platform: both groups mean what os/exec does by default.
func setGroup(_ *exec.Cmd, _ Group) {}
