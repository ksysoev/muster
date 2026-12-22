package proc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeStub writes an executable shell script with the given body to a new temporary directory and returns its path.
func writeStub(t *testing.T, body string) string {
	t.Helper()

	stub := filepath.Join(t.TempDir(), "stub")
	require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\n"+body), 0o700)) //nolint:gosec // G306: the stub must be executable

	return stub
}

// cancelWhenWritten calls cancel once file holds a complete line, or once ctx is done.
func cancelWhenWritten(ctx context.Context, cancel context.CancelFunc, file string) {
	defer cancel()

	for ctx.Err() == nil {
		data, err := os.ReadFile(file)
		if err == nil && len(data) > 0 && data[len(data)-1] == '\n' {
			return
		}

		time.Sleep(time.Millisecond)
	}
}

func TestRun_Success(t *testing.T) {
	dir := t.TempDir()
	stub := writeStub(t, "echo \"out $1\"\necho \"err $2\" >&2\npwd -P > where\n")

	out, f := Run(t.Context(), Command{Path: stub, Args: []string{"a", "b"}, Dir: dir, Group: GroupOwn})

	require.Nil(t, f)
	assert.Equal(t, "out a\n", string(out.Stdout))
	assert.Equal(t, "err b\n", string(out.Stderr))

	// The stub ran in Dir, where it left its file.
	assert.FileExists(t, filepath.Join(dir, "where"))
}

func TestRun_Exited(t *testing.T) {
	stub := writeStub(t, "echo some\necho broken >&2\nexit 3\n")

	for _, g := range []Group{GroupOwn, GroupKilled} {
		out, f := Run(t.Context(), Command{Path: stub, Group: g})

		require.NotNil(t, f)
		assert.True(t, f.Exited)
		assert.Equal(t, 3, f.ExitCode)
		assert.False(t, f.NotFound)
		require.NoError(t, f.CtxErr)

		var exitErr *exec.ExitError

		require.ErrorAs(t, f.Err, &exitErr)
		assert.Equal(t, "some\n", string(out.Stdout))
		assert.Equal(t, "broken\n", string(out.Stderr))
	}
}

func TestRun_NotFound(t *testing.T) {
	out, f := Run(t.Context(), Command{Path: "muster-proc-test-no-such-program", Group: GroupKilled})

	require.NotNil(t, f)
	assert.True(t, f.NotFound)
	require.ErrorIs(t, f.Err, exec.ErrNotFound)
	assert.False(t, f.Exited)
	require.NoError(t, f.CtxErr)
	assert.Empty(t, out.Stdout)
	assert.Empty(t, out.Stderr)
}

// The facts are independent: a missing executable and a done context are both reported.
func TestRun_NotFoundAndContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, f := Run(ctx, Command{Path: "muster-proc-test-no-such-program", Group: GroupOwn})

	require.NotNil(t, f)
	assert.True(t, f.NotFound)
	require.ErrorIs(t, f.CtxErr, context.Canceled)
}

func TestRun_NoGroup(t *testing.T) {
	tests := []struct {
		name  string
		group Group
	}{
		{name: "zero value", group: 0},
		{name: "below the range", group: -1},
		{name: "above the range", group: GroupKilled + 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			stub := writeStub(t, "echo ran > ran\n")

			out, f := Run(t.Context(), Command{Path: stub, Dir: dir, Group: tt.group})

			require.NotNil(t, f)
			assert.Equal(t, Failure{Err: ErrNoGroup}, *f)
			assert.Equal(t, Output{}, out)
			assert.NoFileExists(t, filepath.Join(dir, "ran"))
		})
	}
}

func TestRun_Timeout(t *testing.T) {
	t.Run("applies when the context has no deadline", func(t *testing.T) {
		stub := writeStub(t, "exec sleep 30\n")
		start := time.Now()

		_, f := Run(t.Context(), Command{Path: stub, Timeout: 50 * time.Millisecond, Group: GroupKilled})

		require.NotNil(t, f)
		require.ErrorIs(t, f.CtxErr, context.DeadlineExceeded)
		assert.Less(t, time.Since(start), 20*time.Second)
	})

	t.Run("does not shorten a deadline of the context", func(t *testing.T) {
		stub := writeStub(t, "sleep 0.3\necho done\n")

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		out, f := Run(ctx, Command{Path: stub, Timeout: 10 * time.Millisecond, Group: GroupKilled})

		require.Nil(t, f)
		assert.Equal(t, "done\n", string(out.Stdout))
	})

	t.Run("does not extend a deadline of the context", func(t *testing.T) {
		stub := writeStub(t, "exec sleep 30\n")
		start := time.Now()

		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()

		_, f := Run(ctx, Command{Path: stub, Timeout: time.Minute, Group: GroupKilled})

		require.NotNil(t, f)
		require.ErrorIs(t, f.CtxErr, context.DeadlineExceeded)
		assert.Less(t, time.Since(start), 20*time.Second)
	})

	t.Run("zero adds no limit", func(t *testing.T) {
		stub := writeStub(t, "sleep 0.3\necho done\n")

		out, f := Run(t.Context(), Command{Path: stub, Group: GroupOwn})

		require.Nil(t, f)
		assert.Equal(t, "done\n", string(out.Stdout))
	})
}

// A program that was killed because its context ended both exited and has a context error.
func TestRun_CancelledAndExited(t *testing.T) {
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	stub := writeStub(t, "echo before\necho started > '"+started+"'\nexec sleep 30\n")

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	go cancelWhenWritten(ctx, cancel, started)

	out, f := Run(ctx, Command{Path: stub, Group: GroupOwn})

	require.NotNil(t, f)
	require.ErrorIs(t, f.CtxErr, context.Canceled)
	assert.True(t, f.Exited)
	assert.NotEqual(t, 0, f.ExitCode)
	assert.False(t, f.NotFound)
	assert.Equal(t, "before\n", string(out.Stdout))
}
