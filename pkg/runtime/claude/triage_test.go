package claude

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

func TestAdvisor_Triage(t *testing.T) {
	facts := filepath.Join(t.TempDir(), "triage")
	runner := NewMockRunner(t)

	var args []string

	runner.EXPECT().Run(mock.Anything, "/src/r", mock.Anything).RunAndReturn(func(ctx context.Context, _ string, a ...string) (Output, error) {
		_, limited := ctx.Deadline()
		assert.True(t, limited, "the session has a time limit")
		assert.FileExists(t, filepath.Join(facts, "triage.md"))

		args = a

		return Output{Stdout: []byte(`{"type":"result","subtype":"success","is_error":false,
			"result":"{\"verdicts\":[{\"issue\":7,\"verdict\":\"accept\",\"reason\":\"A bug.\"}]}"}`)}, nil
	}).Once()

	verdicts, err := NewAdvisor(runner, "/src/r", "/s/triage/SKILL.md", facts).
		Triage(t.Context(), core.RunTriage{Repo: "o/r", Tasks: []core.TriageTask{{Issue: 7}}}, &core.TriageFacts{})
	require.NoError(t, err)
	assert.Equal(t, []core.TriageVerdict{{Issue: 7, Decision: core.TriageAccept, Reason: "A bug."}}, verdicts)

	resolved, err := filepath.EvalSymlinks(facts)
	require.NoError(t, err)
	require.Equal(t, "-p", args[0])
	assert.Contains(t, args[1], "`/s/triage/SKILL.md`")
	assert.Equal(t, []string{
		"--output-format", "json", "--no-session-persistence", "--restricted", "--strict-mcp-config", "--permission-mode", "dontAsk",
		"--tools=Read,Grep,Glob", "--disallowedTools=mcp__*", "--add-dir=" + resolved, "--add-dir=/s/triage",
	}, args[2:], "it can only read")
}

func TestAdvisor_Triage_Fails(t *testing.T) {
	exit := &CommandError{Args: []string{"-p"}, ExitCode: 1, Message: "boom"}

	tests := []struct {
		err    error
		wantIs error
		name   string
		out    string
		want   string
	}{
		{name: "the session says so", out: `{"is_error":true,"result":"Usage limit"}`, wantIs: errTriageSession, want: "Usage limit"},
		{
			name: "with an exit status", out: `{"is_error":true,"subtype":"error_max_turns"}`, err: exit,
			wantIs: errTriageSession, want: "error_max_turns",
		},
		{name: "without a reason", out: `{"is_error":true}`, wantIs: errTriageSession, want: "it gave no reason"},
		{name: "no output", err: exit, wantIs: exit, want: "boom"},
		{name: "not installed", err: ErrNotFound, wantIs: ErrNotFound},
		{name: "too slow", err: context.DeadlineExceeded, wantIs: context.DeadlineExceeded},
		{name: "not JSON", out: "hello", want: "unexpected output of claude -p"},
		{name: "no verdicts", out: `{"result":"I cannot."}`, wantIs: workfiles.ErrNoVerdicts},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := NewMockRunner(t)
			runner.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).Return(Output{Stdout: []byte(tt.out)}, tt.err).Once()

			_, err := NewAdvisor(runner, "/src/r", "/s/SKILL.md", filepath.Join(t.TempDir(), "triage")).
				Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})
			require.ErrorContains(t, err, tt.want)

			if tt.wantIs != nil {
				require.ErrorIs(t, err, tt.wantIs)
			}
		})
	}
}

func TestAdvisor_Triage_NoFacts(t *testing.T) {
	_, err := NewAdvisor(NewMockRunner(t), "/src/r", "/s/SKILL.md", "/dev/null/"+strings.Repeat("x", 3)).
		Triage(t.Context(), core.RunTriage{}, &core.TriageFacts{})
	require.Error(t, err, "no session starts without the facts")
}
