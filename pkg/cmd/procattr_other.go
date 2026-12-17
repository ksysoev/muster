//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package cmd

import "os/exec"

// ownProcessGroup does nothing on this platform, where the end of its context kills cmd alone.
func ownProcessGroup(_ *exec.Cmd) {}
