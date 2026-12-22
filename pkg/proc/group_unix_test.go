//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package proc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runWithChild runs a stub that starts a child and waits for it, with the group g, and cancels the context once the
// child runs. It returns the failure of Run and the process id of the child, which it kills when the test ends.
func runWithChild(t *testing.T, g Group) (f *Failure, child int) {
	t.Helper()

	childFile := filepath.Join(t.TempDir(), "child")
	stub := writeStub(t, "sleep 60 >/dev/null 2>&1 &\necho $! > '"+childFile+"'\nwait\n")

	t.Cleanup(func() {
		if pid := readPID(childFile); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	go cancelWhenWritten(ctx, cancel, childFile)

	_, f = Run(ctx, Command{Path: stub, Group: g})

	child = readPID(childFile)
	require.Positive(t, child, "the stub did not record its child")

	return f, child
}

// readPID returns the process id that file holds, or 0 when it holds none.
func readPID(file string) int {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}

	return pid
}

// With GroupKilled the program and what it started must be gone once the context ended.
func TestRun_GroupKilled(t *testing.T) {
	f, child := runWithChild(t, GroupKilled)

	require.NotNil(t, f)
	require.ErrorIs(t, f.CtxErr, context.Canceled)
	assert.True(t, f.Exited)
	assert.Eventually(t, func() bool { return syscall.Kill(child, 0) != nil }, 10*time.Second, 5*time.Millisecond)
}

// With GroupOwn the end of the context kills the program alone: what it started lives on.
func TestRun_GroupOwn(t *testing.T) {
	f, child := runWithChild(t, GroupOwn)

	require.NotNil(t, f)
	require.ErrorIs(t, f.CtxErr, context.Canceled)
	assert.True(t, f.Exited)
	assert.Never(t, func() bool { return syscall.Kill(child, 0) != nil }, 500*time.Millisecond, 20*time.Millisecond)
}

// Ctrl-C in a terminal goes to the process group of the tests, which the program must not be part of.
func TestRun_OwnProcessGroup(t *testing.T) {
	const showGroup = "ps -o pgid= -p $$"

	own, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", showGroup).Output()
	if err != nil {
		t.Skip("needs ps")
	}

	for _, g := range []Group{GroupOwn, GroupKilled} {
		out, f := Run(t.Context(), Command{Path: "/bin/sh", Args: []string{"-c", showGroup}, Group: g})

		require.Nil(t, f)
		assert.NotEmpty(t, strings.TrimSpace(string(out.Stdout)))
		assert.NotEqual(t, strings.TrimSpace(string(own)), strings.TrimSpace(string(out.Stdout)))
	}
}

// A program that exits with status 0 and leaves a child behind that keeps the output open is a success, reported once
// the wait delay is over.
func TestRun_PipeKeptOpen(t *testing.T) {
	childFile := filepath.Join(t.TempDir(), "child")
	stub := writeStub(t, "sleep 30 &\necho $! > '"+childFile+"'\necho started\n")

	t.Cleanup(func() {
		if pid := readPID(childFile); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	start := time.Now()

	out, f := Run(t.Context(), Command{Path: stub, Group: GroupOwn})

	took := time.Since(start)

	require.Nil(t, f)
	assert.Equal(t, "started\n", string(out.Stdout))
	assert.GreaterOrEqual(t, took, waitDelay-time.Second)
	assert.Less(t, took, 20*time.Second)
}
