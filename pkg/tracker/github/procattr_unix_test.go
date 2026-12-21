//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package github

import (
	"context"
	"errors"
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

// When the context of a call ends, gh and what it started must be gone before run returns.
func TestExecRunner_run_KillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	childFile := filepath.Join(dir, "child")
	stub := filepath.Join(dir, "gh")
	body := "#!/bin/sh\nsleep 60 >/dev/null 2>&1 &\necho $! > '" + childFile + "'\nwait\n"
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o700)) //nolint:gosec // G306: the fake gh must be executable

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	go func() {
		require.Eventually(t, func() bool {
			data, err := os.ReadFile(childFile)
			return err == nil && strings.HasSuffix(string(data), "\n")
		}, 20*time.Second, time.Millisecond)
		cancel()
	}()

	_, err := ExecRunner{Path: stub}.run(ctx, "x")

	require.Error(t, err)
	assert.True(t, errors.Is(err, context.Canceled))
	assert.Equal(t, "failed to run gh: context canceled", err.Error())

	data, err := os.ReadFile(childFile)
	require.NoError(t, err)

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	require.NoError(t, err)

	assert.Eventually(t, func() bool { return syscall.Kill(pid, 0) != nil }, 5*time.Second, 5*time.Millisecond)
}
