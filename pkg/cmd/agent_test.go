package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/runtime/kiro"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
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
		wantJobs    string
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
			wantJobs:  kiro.NewHints(dir, gitDir).Jobs(),
		},
		{name: "unknown", agent: "codex", wantErr: `invalid agent "codex": must be one of claude, kiro`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent, err := newAgent(tt.agent, dir, gitDir, workfiles.Skill{}, kiro.Options{})

			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.IsType(t, tt.wantRuntime, agent.runtime)
			assert.Equal(t, tt.wantHints, agent.hints)
			assert.Equal(t, tt.wantNotes, agent.jobNotes(w))
			assert.Equal(t, tt.wantJobs, agent.jobsDir)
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
		{
			name: "kiro in a checkout that is gone", agent: "kiro", dir: filepath.Join(dir, "gone"),
			want: kiro.NewHints(filepath.Join(dir, "gone"), ""),
		},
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

func TestResumedTrust(t *testing.T) {
	list := func(tools ...string) *[]string {
		tools = append([]string{}, tools...)

		return &tools
	}

	tests := []struct {
		recorded *[]string
		name     string
		agent    string
		wantOut  string
		tools    []string
		want     []string
		set      bool
		started  bool
	}{
		{name: "new run, unset", agent: "kiro"},
		{name: "new run, given", agent: "kiro", tools: []string{"fs_read"}, set: true, want: []string{"fs_read"}},
		{name: "new run, none given", agent: "kiro", tools: []string{}, set: true, want: []string{}},
		{
			name: "resume unset keeps the list", agent: "kiro", started: true, recorded: list("fs_read", "fs_write"),
			want: []string{"fs_read", "fs_write"},
		},
		{name: "resume unset keeps none", agent: "kiro", started: true, recorded: list(), want: []string{}},
		{name: "resume unset keeps all of an old log", agent: "kiro", started: true},
		{
			name: "resume with another list", agent: "kiro", started: true, recorded: list("fs_read"), tools: []string{"fs_write"}, set: true,
			want: []string{"fs_write"}, wantOut: "kiro_trust_tools changes from fs_read to fs_write.\n",
		},
		{
			name: "resume with none", agent: "kiro", started: true, recorded: list("fs_read"), tools: []string{}, set: true,
			want: []string{}, wantOut: "kiro_trust_tools changes from fs_read to (none).\n",
		},
		{
			name: "resume of an old log with none", agent: "kiro", started: true, tools: []string{}, set: true,
			want: []string{}, wantOut: "kiro_trust_tools changes from (all) to (none).\n",
		},
		{
			name: "resume of a list with all", agent: "kiro", started: true, recorded: list("fs_read"), set: true,
			wantOut: "kiro_trust_tools changes from fs_read to (all).\n",
		},
		{
			name: "resume of none with all", agent: "kiro", started: true, recorded: list(), set: true,
			wantOut: "kiro_trust_tools changes from (none) to (all).\n",
		},
		{name: "resume of an old log with all says nothing", agent: "kiro", started: true, set: true},
		{
			name: "resume of none with a list", agent: "kiro", started: true, recorded: list(), tools: []string{"fs_read"}, set: true,
			want: []string{"fs_read"}, wantOut: "kiro_trust_tools changes from (none) to fs_read.\n",
		},
		{
			name: "resume with a list in another order", agent: "kiro", started: true, recorded: list("a", "b"),
			tools: []string{"b", "a"}, set: true,
			want: []string{"b", "a"}, wantOut: "kiro_trust_tools changes from a,b to b,a.\n",
		},
		{
			name: "control characters are dropped", agent: "kiro", started: true, recorded: list("fs\x1b[31m_read"), tools: []string{}, set: true,
			want: []string{}, wantOut: "kiro_trust_tools changes from " + cleanText("fs\x1b[31m_read") + " to (none).\n",
		},
		{
			name: "resume with the same list says nothing", agent: "kiro", started: true, recorded: list("fs_read"),
			tools: []string{"fs_read"}, set: true,
			want: []string{"fs_read"},
		},
		{
			name: "resume with the same none says nothing", agent: "kiro", started: true, recorded: list(), tools: []string{},
			set: true, want: []string{},
		},
		{
			name: "claude run replaces and says nothing", agent: "claude", started: true, recorded: list("fs_read"),
			tools: []string{"fs_write"}, set: true,
			want: []string{"fs_write"},
		},
		{name: "claude run keeps the list", agent: "claude", started: true, recorded: list("fs_read"), want: []string{"fs_read"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &runConfig{Agent: tt.agent, KiroTrustTools: tt.tools, KiroTrustToolsSet: tt.set}
			run := &core.Run{Started: tt.started, Config: core.RunConfig{Agent: tt.agent, KiroTrustTools: tt.recorded}}

			got, change := resumedTrust(cfg, run)

			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantOut, change)
		})
	}
}

func TestSkillTrustWarning(t *testing.T) {
	tests := []struct {
		name  string
		agent string
		skill string
		tools []string
		want  bool
	}{
		{name: "an installed skill", agent: agentKiro, skill: "my-skill", tools: []string{}},
		{name: "a skill file", agent: agentKiro, skill: "/src/implement.md", tools: []string{}, want: true},
		{name: "all tools", agent: agentKiro},
		{name: "no tools", agent: agentKiro, tools: []string{}, want: true},
		{name: "no tool that reads", agent: agentKiro, tools: []string{"execute_bash", "fs_write"}, want: true},
		{name: "fs_read", agent: agentKiro, tools: []string{"fs_write", "fs_read"}},
		{name: "a pattern", agent: agentKiro, tools: []string{"fs_*"}},
		{name: "a pattern for other tools", agent: agentKiro, tools: []string{"fs_w*", "@github/*"}, want: true},
		{name: "claude", agent: agentClaude, tools: []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := skillTrustWarning(&runConfig{Agent: tt.agent, KiroTrustTools: tt.tools, ImplementSkill: tt.skill})

			assert.Equal(t, tt.want, strings.HasPrefix(got, "Warning: kiro_trust_tools has no fs_read"), got)
		})
	}
}
