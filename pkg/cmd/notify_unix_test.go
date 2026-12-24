//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package cmd

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pidIn waits until path holds a process id and returns it.
func pidIn(t *testing.T, path string) int {
	t.Helper()

	var pid int

	require.Eventually(t, func() bool {
		data, err := os.ReadFile(path)
		if err != nil || !strings.HasSuffix(string(data), "\n") {
			return false
		}

		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))

		return err == nil
	}, 20*time.Second, time.Millisecond)

	return pid
}

// Ctrl-C in the terminal goes to muster's process group. The notify command must not be in it, and as nothing else ends
// what it started, a call that runs into its limit is killed with its children.
func TestNotifier_ProcessGroup(t *testing.T) {
	captureLogs(t)

	dir := t.TempDir()
	parent, child := filepath.Join(dir, "parent"), filepath.Join(dir, "child")
	n := startNotifier(t.Context(),
		[]string{script(t, "echo $$ > '"+parent+"'\nsleep 60 &\necho $! > '"+child+"'\nwait")}, 2*time.Second, time.Minute)

	n.notify("x")

	parentPID, childPID := pidIn(t, parent), pidIn(t, child)

	group, err := syscall.Getpgid(parentPID)
	require.NoError(t, err)
	assert.Equal(t, parentPID, group)
	assert.NotEqual(t, syscall.Getpgrp(), group)

	n.close(t.Context())

	assert.Eventually(t, func() bool { return syscall.Kill(childPID, 0) != nil }, 20*time.Second, 5*time.Millisecond)
}
