package claude

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExecRunner_Run(t *testing.T) {
	dir := t.TempDir()

	t.Run("output and directory", func(t *testing.T) {
		out, err := ExecRunner{Path: "/bin/sh"}.Run(t.Context(), dir, "-c", "pwd -P; echo noise >&2")

		require.NoError(t, err)
		assert.Equal(t, resolvePath(dir)+"\n", string(out.Stdout))
		assert.Equal(t, "noise\n", string(out.Stderr))
	})

	t.Run("non-zero exit keeps the output", func(t *testing.T) {
		out, err := ExecRunner{Path: "/bin/sh"}.Run(t.Context(), dir, "-c", "echo partial; echo ' bad thing ' >&2; exit 3")

		var cmdErr *CommandError

		require.ErrorAs(t, err, &cmdErr)
		assert.Equal(t, 3, cmdErr.ExitCode)
		assert.Equal(t, "bad thing", cmdErr.Message)
		assert.Equal(t, "partial\n", string(out.Stdout))
	})

	t.Run("not installed", func(t *testing.T) {
		_, err := ExecRunner{Path: "muster-test-no-such-claude"}.Run(t.Context(), dir, "agents")

		require.ErrorIs(t, err, ErrNotFound)
		assert.ErrorContains(t, err, "https://")
	})

	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()

		_, err := ExecRunner{Path: "/bin/sh"}.Run(ctx, dir, "-c", "exec sleep 30")

		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("hangs without a deadline", func(t *testing.T) {
		start := time.Now()

		_, err := ExecRunner{Path: "/bin/sh", Timeout: 50 * time.Millisecond}.Run(context.Background(), dir, "-c", "exec sleep 30")

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Less(t, time.Since(start), 10*time.Second)
	})

	t.Run("the caller's deadline is kept", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		out, err := ExecRunner{Path: "/bin/sh", Timeout: 50 * time.Millisecond}.Run(ctx, dir, "-c", "sleep 0.3; echo done")

		require.NoError(t, err)
		assert.Equal(t, "done\n", string(out.Stdout))
	})
}

// Ctrl-C in a terminal goes to muster's process group, which claude must not be part of.
func TestExecRunner_OwnProcessGroup(t *testing.T) {
	const showGroup = "ps -o pgid= -p $$"

	own, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", showGroup).Output()
	if err != nil {
		t.Skip("needs ps")
	}

	out, err := ExecRunner{Path: "/bin/sh"}.Run(t.Context(), "", "-c", showGroup)

	require.NoError(t, err)
	assert.NotEmpty(t, strings.TrimSpace(string(out.Stdout)))
	assert.NotEqual(t, strings.TrimSpace(string(own)), strings.TrimSpace(string(out.Stdout)))
}

// A daemon that claude leaves behind may keep the pipes open; that is neither a hang nor a failure.
func TestExecRunner_PipeKeptOpen(t *testing.T) {
	start := time.Now()

	out, err := ExecRunner{Path: "/bin/sh"}.Run(t.Context(), "", "-c", "sleep 20 & echo started")

	require.NoError(t, err)
	assert.Equal(t, "started\n", string(out.Stdout))
	assert.Less(t, time.Since(start), 15*time.Second)
}

func TestCommandError_Error(t *testing.T) {
	tests := []struct {
		name string
		want string
		args []string
		out  Output
	}{
		{
			name: "never names the prompt", args: []string{"--bg", "--name", "x", "secret prompt"},
			out: Output{Stderr: []byte("nope\n")}, want: "claude failed (exit 1): nope",
		},
		{
			name: "names the subcommand and falls back to stdout", args: []string{"agents", "--json"},
			out: Output{Stdout: []byte("from stdout")}, want: "claude agents failed (exit 1): from stdout",
		},
		{name: "no output", args: []string{"auth", "status"}, want: "claude auth status failed (exit 1)"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.EqualError(t, newCommandError(tt.args, 1, &tt.out), tt.want)
		})
	}
}
