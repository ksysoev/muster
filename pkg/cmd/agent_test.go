package cmd

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/claude"
)

func TestNewAgent(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())

	tests := []struct {
		name    string
		agent   string
		wantErr string
	}{
		{name: "not recorded", agent: ""},
		{name: "claude", agent: "claude"},
		{name: "kiro", agent: "kiro", wantErr: "agent kiro is not available yet: use claude"},
		{name: "unknown", agent: "codex", wantErr: `invalid agent "codex": must be one of claude, kiro`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent, err := newAgent(tt.agent, t.TempDir(), t.TempDir())

			hints, hintsErr := agentHints(tt.agent)

			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				require.EqualError(t, hintsErr, tt.wantErr)

				return
			}

			require.NoError(t, err)
			require.NoError(t, hintsErr)
			assert.IsType(t, &claude.Runtime{}, agent.runtime)
			assert.Equal(t, claude.Hints{}, agent.hints)
			assert.Equal(t, claude.Hints{}, hints)
			assert.NotEmpty(t, agent.configDir)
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
