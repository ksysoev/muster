package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/runtime/kiro"
)

func TestNewAgent(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/home/u/.claude")

	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	w := &core.Worker{ID: "aaaa0007", Issue: 7, Worktree: "issue-7"}

	tests := []struct {
		wantRuntime workerRuntime
		wantHints   core.Hints
		name        string
		agent       string
		wantErr     string
		wantNotes   string
	}{
		{
			name: "not recorded", agent: "", wantRuntime: &claude.Runtime{}, wantHints: claude.Hints{},
			wantNotes: filepath.FromSlash("/home/u/.claude/jobs/aaaa0007/tmp/implement-issue/7"),
		},
		{
			name: "claude", agent: "claude", wantRuntime: &claude.Runtime{}, wantHints: claude.Hints{},
			wantNotes: filepath.FromSlash("/home/u/.claude/jobs/aaaa0007/tmp/implement-issue/7"),
		},
		{
			name: "kiro", agent: "kiro", wantRuntime: &kiro.Runtime{}, wantHints: kiro.NewHints(dir, gitDir),
			wantNotes: filepath.Join(gitDir, "muster", "kiro", "issue-7", "implement-issue", "7"),
		},
		{name: "unknown", agent: "codex", wantErr: `invalid agent "codex": must be one of claude, kiro`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent, err := newAgent(tt.agent, dir, gitDir, kiro.Options{})

			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.IsType(t, tt.wantRuntime, agent.runtime)
			assert.Equal(t, tt.wantHints, agent.hints)
			assert.Equal(t, tt.wantNotes, agent.jobNotes(w))
		})
	}
}

func TestAgentHints(t *testing.T) {
	originRepo(t, "git@github.com:o/repo.git")

	dir, err := os.Getwd()
	require.NoError(t, err)

	gitDir, err := gitCommonDir(t.Context(), dir)
	require.NoError(t, err)

	tests := []struct {
		want    core.Hints
		name    string
		agent   string
		dir     string
		wantErr string
	}{
		{name: "not recorded", want: claude.Hints{}},
		{name: "claude", agent: "claude", dir: dir, want: claude.Hints{}},
		{name: "kiro", agent: "kiro", dir: dir, want: kiro.NewHints(dir, gitDir)},
		{name: "kiro without a checkout", agent: "kiro", want: kiro.NewHints("", "")},
		{name: "kiro in a checkout that is gone", agent: "kiro", dir: filepath.Join(dir, "gone"), want: kiro.NewHints(filepath.Join(dir, "gone"), "")},
		{name: "unknown", agent: "codex", wantErr: `invalid agent "codex": must be one of claude, kiro`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hints, err := agentHints(t.Context(), tt.agent, tt.dir)

			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, hints)
		})
	}
}

func TestResumedAgent(t *testing.T) {
	tests := []struct {
		name     string
		agent    string
		recorded string
		want     string
		wantErr  string
		wantOut  string
		set      bool
		started  bool
	}{
		{name: "new run, default", agent: "claude", want: "claude"},
		{name: "new run, given", agent: "kiro", set: true, want: "kiro"},
		{name: "old log", agent: "claude", started: true, want: "claude"},
		{name: "old log, claude given", agent: "claude", set: true, started: true, want: "claude"},
		{
			name: "old log, another given", agent: "kiro", set: true, started: true,
			wantErr: "the run was started with agent claude, not kiro: pass --agent claude or leave the agent unset",
		},
		{name: "recorded claude", agent: "claude", recorded: "claude", started: true, want: "claude"},
		{name: "recorded, same given", agent: "kiro", recorded: "kiro", set: true, started: true, want: "kiro"},
		{
			name: "recorded, unset", agent: "claude", recorded: "kiro", started: true, want: "kiro",
			wantOut: "The run goes on with agent kiro, which it was started with.\n",
		},
		{
			name: "recorded, another given", agent: "claude", recorded: "kiro", set: true, started: true,
			wantErr: "the run was started with agent kiro, not claude: pass --agent kiro or leave the agent unset",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			cfg := &runConfig{Agent: tt.agent, AgentSet: tt.set}
			run := &core.Run{Started: tt.started, Config: core.RunConfig{Agent: tt.recorded}}

			got, err := resumedAgent(&out, cfg, run)

			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}

			assert.Equal(t, tt.wantOut, out.String())
		})
	}
}
