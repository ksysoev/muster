package github

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestExecRunner_Run(t *testing.T) {
	tests := []struct {
		wantErr  error
		name     string
		path     string
		want     string
		wantMsg  string
		args     []string
		wantCode int
	}{
		{name: "output", path: "/bin/sh", args: []string{"-c", "echo out; echo noise >&2"}, want: "out\n"},
		{
			name: "non-zero exit", path: "/bin/sh", args: []string{"-c", "echo partial; echo '  bad thing ' >&2; exit 3"},
			wantCode: 3, wantMsg: "gh failed (exit 3): bad thing",
		},
		{name: "not installed", path: "muster-test-no-such-gh", args: []string{"api", "user"}, wantErr: ErrGHNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := ExecRunner{Path: tt.path}.Run(context.Background(), tt.args...)

			switch {
			case tt.wantErr != nil:
				require.ErrorIs(t, err, tt.wantErr)
				assert.Contains(t, err.Error(), "https://cli.github.com")
			case tt.wantCode != 0:
				var cmdErr *CommandError

				require.ErrorAs(t, err, &cmdErr)
				assert.Equal(t, tt.wantCode, cmdErr.ExitCode)
				assert.Equal(t, "bad thing", cmdErr.Stderr)
				assert.Equal(t, tt.args, cmdErr.Args)
				assert.EqualError(t, err, tt.wantMsg)
			default:
				require.NoError(t, err)
				assert.Equal(t, tt.want, string(out))
			}
		})
	}
}

func TestExecRunner_Canceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := ExecRunner{Path: "/bin/sh"}.Run(ctx, "-c", "exit 0")

	require.ErrorIs(t, err, context.Canceled)
}

// Ctrl-C in a terminal goes to muster's process group, which gh must not be part of.
func TestExecRunner_OwnProcessGroup(t *testing.T) {
	const showGroup = "ps -o pgid= -p $$"

	own, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", showGroup).Output()
	if err != nil {
		t.Skip("needs ps")
	}

	out, err := ExecRunner{Path: "/bin/sh"}.Run(t.Context(), "-c", showGroup)

	require.NoError(t, err)
	assert.NotEmpty(t, strings.TrimSpace(string(out)))
	assert.NotEqual(t, strings.TrimSpace(string(own)), strings.TrimSpace(string(out)))
}

// A program that gh leaves behind may keep the pipes open; that is neither a hang nor a failure.
func TestExecRunner_PipeKeptOpen(t *testing.T) {
	start := time.Now()

	out, err := ExecRunner{Path: "/bin/sh"}.Run(t.Context(), "-c", "sleep 20 & echo started")

	require.NoError(t, err)
	assert.Equal(t, "started\n", string(out))
	assert.Less(t, time.Since(start), 15*time.Second)
}

// fakeGH writes a gh that fails with stderr, and answers "gh api rate_limit" with limits, or fails like the call when
// limits is empty. Every call is written to the file it returns.
func fakeGH(t *testing.T, stderr, limits string) (path, calls string) {
	t.Helper()

	dir := t.TempDir()
	path, calls = filepath.Join(dir, "gh"), filepath.Join(dir, "calls")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "stderr"), []byte(stderr), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "limits"), []byte(limits), 0o600))

	script := `#!/bin/sh
dir=$(dirname "$0")
echo "$*" >> "$dir/calls"
if [ "$1 $2" = "api rate_limit" ] && [ -s "$dir/limits" ]; then
	cat "$dir/limits"
	exit 0
fi
cat "$dir/stderr" >&2
exit 1
`
	require.NoError(t, os.WriteFile(path, []byte(script), 0o700)) //nolint:gosec // G306: the fake gh must be executable

	return path, calls
}

func TestExecRunner_RateLimited(t *testing.T) {
	const limits = `{"resources":{"core":{"limit":5000,"remaining":10,"reset":1700000000},` +
		`"graphql":{"limit":5000,"remaining":0,"reset":1800000000},"search":{"limit":30,"remaining":0,"reset":1790000000}}}`

	tests := []struct {
		wantReset time.Time
		name      string
		stderr    string
		limits    string
		wantCalls int
		limited   bool
	}{
		{
			name: "rate limited, reset known", stderr: "GraphQL: API rate limit exceeded for user ID 1.", limits: limits,
			limited: true, wantReset: time.Unix(1800000000, 0), wantCalls: 2,
		},
		{
			name: "rate limit already exceeded", stderr: "GraphQL: API rate limit already exceeded for user ID 1.", limits: limits,
			limited: true, wantReset: time.Unix(1800000000, 0), wantCalls: 2,
		},
		{
			name: "secondary rate limit", stderr: "HTTP 403: You have exceeded a secondary rate limit.", limits: limits,
			limited: true, wantReset: time.Unix(1800000000, 0), wantCalls: 2,
		},
		{
			name: "too many requests", stderr: "HTTP 429: rate limit hit (https://api.github.com/graphql)", limits: limits,
			limited: true, wantReset: time.Unix(1800000000, 0), wantCalls: 2,
		},
		{
			name: "nothing used up", stderr: "API rate limit exceeded", limits: `{"resources":{"core":{"remaining":3,"reset":1800000000}}}`,
			limited: true, wantCalls: 2,
		},
		{
			name: "only other limits used up", stderr: "API rate limit exceeded",
			limits:  `{"resources":{"core":{"remaining":3,"reset":1800000000},"search":{"remaining":0,"reset":1900000000}}}`,
			limited: true, wantCalls: 2,
		},
		{
			name: "a later reset of another limit", stderr: "API rate limit exceeded",
			limits:  `{"resources":{"core":{"remaining":0,"reset":1800000000},"code_search":{"remaining":0,"reset":1900000000}}}`,
			limited: true, wantReset: time.Unix(1800000000, 0), wantCalls: 2,
		},
		{name: "reset not readable", stderr: "API rate limit exceeded", limits: "not json", limited: true, wantCalls: 2},
		// The lookup fails as the call did, and is not looked at again.
		{name: "lookup rate limited too", stderr: "API rate limit exceeded", limited: true, wantCalls: 2},
		{name: "another failure", stderr: "HTTP 404: Not Found", limits: limits, wantCalls: 1},
		{name: "forbidden without a rate limit", stderr: "HTTP 403: Resource not accessible", limits: limits, wantCalls: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, calls := fakeGH(t, tt.stderr, tt.limits)

			out, err := ExecRunner{Path: path}.Run(t.Context(), "api", "graphql", "-f", "query=x")

			assert.Nil(t, out)

			var cmdErr *CommandError

			require.ErrorAs(t, err, &cmdErr, "the command's error is kept")
			assert.Equal(t, tt.stderr, cmdErr.Stderr)

			var limited *core.RateLimitError

			assert.Equal(t, tt.limited, errors.As(err, &limited))

			if tt.limited {
				assert.True(t, tt.wantReset.Equal(limited.Reset), "reset %v, want %v", limited.Reset, tt.wantReset)
			}

			raw, err := os.ReadFile(calls)
			require.NoError(t, err)
			assert.Len(t, strings.Split(strings.TrimSpace(string(raw)), "\n"), tt.wantCalls)
		})
	}
}

func TestCommandError_Error(t *testing.T) {
	tests := []struct {
		name string
		want string
		err  CommandError
	}{
		{
			name: "names the command up to the first flag",
			err:  CommandError{Args: []string{"api", "graphql", "-f", "query=..."}, ExitCode: 1, Stderr: "gh: Bad credentials"},
			want: "gh api graphql failed (exit 1): gh: Bad credentials",
		},
		{name: "no stderr", err: CommandError{Args: []string{"api", "user"}, ExitCode: 4}, want: "gh api user failed (exit 4)"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.err.Error())
		})
	}
}

func TestWithCallTimeout(t *testing.T) {
	t.Run("no deadline gets callTimeout", func(t *testing.T) {
		ctx, cancel := withCallTimeout(context.Background())
		defer cancel()

		d, ok := ctx.Deadline()
		require.True(t, ok)
		assert.WithinDuration(t, time.Now().Add(callTimeout), d, 5*time.Second)
	})

	t.Run("longer caller deadline is kept", func(t *testing.T) {
		parent, cancelParent := context.WithTimeout(context.Background(), 3*callTimeout)
		defer cancelParent()

		want, _ := parent.Deadline()

		ctx, cancel := withCallTimeout(parent)
		defer cancel()

		got, ok := ctx.Deadline()
		require.True(t, ok)
		assert.True(t, got.Equal(want))
	})

	t.Run("shorter caller deadline is kept", func(t *testing.T) {
		parent, cancelParent := context.WithTimeout(context.Background(), time.Second)
		defer cancelParent()

		want, _ := parent.Deadline()

		ctx, cancel := withCallTimeout(parent)
		defer cancel()

		got, _ := ctx.Deadline()
		assert.True(t, got.Equal(want))
	})
}
