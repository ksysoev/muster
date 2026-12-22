package kiro

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExecRunner_Run(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}

	dir := t.TempDir()

	t.Run("output and directory", func(t *testing.T) {
		out, err := ExecRunner{}.Run(t.Context(), dir, "sh", []string{"-c", "pwd -P; echo noise >&2"})

		require.NoError(t, err)
		assert.Equal(t, resolved(t, dir)+"\n", string(out.Stdout))
		assert.Equal(t, "noise\n", string(out.Stderr))
	})

	t.Run("non-zero exit keeps the output", func(t *testing.T) {
		out, err := ExecRunner{}.Run(t.Context(), dir, "sh", []string{"-c", "echo partial; echo ' bad thing ' >&2; exit 3"})

		var cmdErr *CommandError

		require.ErrorAs(t, err, &cmdErr)
		assert.Equal(t, 3, cmdErr.ExitCode)
		assert.Equal(t, "bad thing", cmdErr.Message)
		assert.Equal(t, "partial\n", string(out.Stdout))
	})

	t.Run("kiro-cli not installed", func(t *testing.T) {
		_, err := ExecRunner{Path: "muster-test-no-such-kiro-cli"}.Run(t.Context(), dir, kiroCLI, []string{"whoami"})

		require.ErrorIs(t, err, ErrNotFound)
		assert.ErrorContains(t, err, "https://kiro.dev/docs/cli/")
	})

	t.Run("hangs without a deadline", func(t *testing.T) {
		start := time.Now()

		_, err := ExecRunner{Timeout: 50 * time.Millisecond}.Run(context.Background(), dir, "sh", []string{"-c", "exec sleep 30"})

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Less(t, time.Since(start), 10*time.Second)
	})
}

// A worker runs in a session of its own: the Ctrl-C of muster's terminal, sent to muster's process group, does not
// reach it, and it goes on.
func TestExecRunner_Start(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}

	dir := t.TempDir()
	script := filepath.Join(dir, kiroCLI)
	writeFile(t, "#!/bin/sh\necho \"$MUSTER_TEST_VAR $1\"\necho oops >&2\nexec sleep 30\n", script)
	require.NoError(t, os.Chmod(script, 0o700))

	stdout, err := os.Create(filepath.Join(dir, "out"))
	require.NoError(t, err)

	defer func() { _ = stdout.Close() }()

	stderr, err := os.Create(filepath.Join(dir, "err"))
	require.NoError(t, err)

	defer func() { _ = stderr.Close() }()

	pid, err := ExecRunner{Path: script}.Start(dir, []string{"chat"}, []string{"MUSTER_TEST_VAR=hello"}, stdout, stderr)
	require.NoError(t, err)
	killAtEnd(t, pid)

	require.Eventually(t, func() bool { return readOr(filepath.Join(dir, "err")) == "oops\n" }, 10*time.Second, 10*time.Millisecond)
	assert.Equal(t, "hello chat\n", readOr(filepath.Join(dir, "out")))

	out, err := ExecRunner{}.Run(t.Context(), "", "ps", []string{"-o", "pgid=", "-p", strconv.Itoa(pid)})
	require.NoError(t, err)
	assert.Equal(t, strconv.Itoa(pid), strings.TrimSpace(string(out.Stdout)), "the worker leads a process group of its own")
	assert.True(t, processExists(pid))

	_, err = ExecRunner{Path: "muster-test-no-such-kiro-cli"}.Start(dir, nil, nil, stdout, stderr)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestCommandError_Error(t *testing.T) {
	err := &CommandError{Name: "kiro-cli", Args: []string{"chat", "--no-interactive", "/implement-issue secret"}, ExitCode: 1, Message: "boom"}

	assert.Equal(t, "kiro-cli chat failed (exit 1): boom", err.Error())
	assert.Equal(t, "git failed (exit 2)", (&CommandError{Name: "git", ExitCode: 2}).Error())
}
