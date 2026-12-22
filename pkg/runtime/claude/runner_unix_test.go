//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package claude

import (
	"context"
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

// When the context of a call ends, claude is killed alone: what it started, such as its daemon, lives on (#73).
func TestExecRunner_Run_LeavesChildAlive(t *testing.T) {
	dir := t.TempDir()
	childFile := filepath.Join(dir, "child")
	stub := filepath.Join(dir, "claude")
	body := "#!/bin/sh\nsleep 60 >/dev/null 2>&1 &\necho $! > '" + childFile + "'\nwait\n"
	require.NoError(t, os.WriteFile(stub, []byte(body), 0o700)) //nolint:gosec // G306: the fake claude must be executable

	// readChild returns the process id of the child of the stub, or 0 when the stub has not written it yet.
	readChild := func() int {
		data, err := os.ReadFile(childFile)
		if err != nil || !strings.HasSuffix(string(data), "\n") {
			return 0
		}

		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			return 0
		}

		return pid
	}

	t.Cleanup(func() {
		if pid := readChild(); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	go func() {
		defer cancel()

		for ctx.Err() == nil && readChild() == 0 {
			time.Sleep(time.Millisecond)
		}
	}()

	_, err := ExecRunner{Path: stub}.Run(ctx, dir, "x")

	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, "failed to run claude: context canceled", err.Error())

	child := readChild()
	require.Positive(t, child, "the stub did not record its child")

	assert.Never(t, func() bool { return syscall.Kill(child, 0) != nil }, 500*time.Millisecond, 20*time.Millisecond)
}
