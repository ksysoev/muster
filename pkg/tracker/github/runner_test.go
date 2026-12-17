package github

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
