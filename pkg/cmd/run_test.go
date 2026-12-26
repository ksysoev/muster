package cmd

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/tracker/github"
)

// TestMain removes the developer's own MUSTER_* variables so tests start from a clean environment.
func TestMain(m *testing.M) {
	for _, key := range knownKeys {
		_ = os.Unsetenv(envPrefix + "_" + strings.ToUpper(key))
	}

	os.Exit(m.Run())
}

// runCmd executes "muster run" with args and returns its output and error.
func runCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()

	cmd := InitCommand(BuildInfo{Version: "dev", AppName: "app"})

	var out bytes.Buffer

	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"run", "--log-level=error"}, args...))

	err := cmd.Execute()

	return out.String(), err
}

// runConfigCmd is runCmd without the run itself: it ends once "muster run" has loaded and printed its configuration.
func runConfigCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()

	root := InitCommand(BuildInfo{Version: "dev", AppName: "app"})

	run, _, err := root.Find([]string{"run"})
	require.NoError(t, err)

	run.RunE = func(cmd *cobra.Command, args []string) error {
		configPath, err := cmd.Flags().GetString("config")
		require.NoError(t, err)

		cfg, err := loadRunConfig(cmd.Context(), github.New(github.ExecRunner{}), configPath, cmd.Flags(), args)
		if err != nil {
			return err
		}

		printRunConfig(cmd.OutOrStdout(), cfg)

		return nil
	}

	var out bytes.Buffer

	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"run"}, args...))

	err = root.Execute()

	return out.String(), err
}

func writeConfig(t *testing.T, name, data string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))

	return path
}

func TestRun_Defaults(t *testing.T) {
	originRepo(t, "git@github.com:Owner/Repo.git")

	out, err := runConfigCmd(t)

	require.NoError(t, err)
	assert.Contains(t, out, "repo: Owner/Repo\n")
	assert.Contains(t, out, "milestone: (none)\n")
	assert.Contains(t, out, "parallel: 1\n")
	assert.Contains(t, out, "rounds: (chosen by the worker)\n")
	assert.Contains(t, out, "update_every: 10\n")
	assert.Contains(t, out, "idle_exit: 0\n")
	assert.Contains(t, out, "permission_mode: auto\n")
	assert.Contains(t, out, "agent: claude\n")
	assert.Contains(t, out, "no_merge: false\n")
	assert.Contains(t, out, "notify_command: (none)\n")
}

func TestRun_AllFlags(t *testing.T) {
	out, err := runConfigCmd(t, "ksysoev/muster", "--milestone", "v1", "--parallel", "3", "--rounds", "2",
		"--update-every", "15", "--idle-exit", "60", "--permission-mode", "dontAsk", "--no-merge")

	require.NoError(t, err)
	assert.Contains(t, out, "repo: ksysoev/muster\n")
	assert.Contains(t, out, "milestone: v1\n")
	assert.Contains(t, out, "parallel: 3\n")
	assert.Contains(t, out, "rounds: 2\n")
	assert.Contains(t, out, "update_every: 15\n")
	assert.Contains(t, out, "idle_exit: 60\n")
	assert.Contains(t, out, "permission_mode: dontAsk\n")
	assert.Contains(t, out, "no_merge: true\n")
}

func TestRun_Validation(t *testing.T) {
	tests := []struct {
		wantErr string // empty means valid
		name    string
		args    []string
	}{
		{name: "parallel min", args: []string{"--parallel=1"}},
		{name: "parallel max", args: []string{"--parallel=5"}},
		{name: "parallel below", args: []string{"--parallel=0"}, wantErr: "parallel 0: must be a whole number from 1 to 5"},
		{name: "parallel above", args: []string{"--parallel=6"}, wantErr: "parallel 6: must be a whole number from 1 to 5"},
		{name: "update-every min", args: []string{"--update-every=5"}},
		{name: "update-every max", args: []string{"--update-every=30"}},
		{name: "update-every below", args: []string{"--update-every=4"}, wantErr: "update_every 4: must be a whole number from 5 to 30"},
		{name: "update-every above", args: []string{"--update-every=31"}, wantErr: "update_every 31: must be a whole number from 5 to 30"},
		{name: "idle-exit min", args: []string{"--idle-exit=0"}},
		{name: "idle-exit max", args: []string{"--idle-exit=720"}},
		{name: "idle-exit below", args: []string{"--idle-exit=-1"}, wantErr: "idle_exit -1: must be a whole number from 0 to 720"},
		{name: "idle-exit above", args: []string{"--idle-exit=721"}, wantErr: "idle_exit 721: must be a whole number from 0 to 720"},
		{name: "rounds min", args: []string{"--rounds=1"}},
		{name: "rounds zero", args: []string{"--rounds=0"}, wantErr: "rounds 0: must be a whole number of at least 1"},
		{name: "rounds negative", args: []string{"--rounds=-2"}, wantErr: "rounds -2: must be a whole number of at least 1"},
		{name: "mode auto", args: []string{"--permission-mode=auto"}},
		{name: "mode manual", args: []string{"--permission-mode=manual"}},
		{name: "mode acceptEdits", args: []string{"--permission-mode=acceptEdits"}},
		{name: "mode dontAsk", args: []string{"--permission-mode=dontAsk"}},
		{
			name: "mode bypassPermissions", args: []string{"--permission-mode=bypassPermissions"},
			wantErr: "must be one of auto, manual, acceptEdits, dontAsk",
		},
		{name: "mode plan", args: []string{"--permission-mode=plan"}, wantErr: "must be one of auto, manual, acceptEdits, dontAsk"},
		{name: "mode empty", args: []string{"--permission-mode="}, wantErr: "must be one of auto, manual, acceptEdits, dontAsk"},
		{name: "parallel text", args: []string{"--parallel=abc"}, wantErr: "parallel \"abc\": must be a whole number from 1 to 5"},
		{name: "parallel fraction", args: []string{"--parallel=2.5"}, wantErr: "parallel \"2.5\": must be a whole number from 1 to 5"},
		{name: "update-every text", args: []string{"--update-every=x"}, wantErr: "update_every \"x\": must be a whole number from 5 to 30"},
		{name: "idle-exit text", args: []string{"--idle-exit=x"}, wantErr: "idle_exit \"x\": must be a whole number from 0 to 720"},
		{name: "rounds text", args: []string{"--rounds=x"}, wantErr: "rounds \"x\": must be a whole number of at least 1"},
		{name: "two repos", args: []string{"a/b", "c/d"}, wantErr: "accepts at most 1 arg"},
		{name: "bad repo", args: []string{"nonsense"}, wantErr: "must be owner/repo or a GitHub URL"},
	}

	originRepo(t, "git@github.com:o/r.git")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.wantErr == "" {
				_, err := runConfigCmd(t, tt.args...)
				require.NoError(t, err)

				return
			}

			_, err := runCmd(t, tt.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestParseRepo(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "ksysoev/muster", want: "ksysoev/muster"},
		{in: "https://github.com/ksysoev/muster", want: "ksysoev/muster"},
		{in: "https://github.com/ksysoev/muster/", want: "ksysoev/muster"},
		{in: "https://github.com/ksysoev/muster.git", want: "ksysoev/muster"},
		{in: "http://github.com/ksysoev/muster", want: "ksysoev/muster"},
		{in: "https://github.com/ksysoev/muster/pull/3", want: "ksysoev/muster"},
		{in: "https://example.com/ksysoev/muster", wantErr: true},
		{in: "https://github.com/ksysoev", wantErr: true},
		{in: "ksysoev", wantErr: true},
		{in: "a/b/c", wantErr: true},
		{in: "/b", wantErr: true},
		{in: "a b/c", wantErr: true},
		{in: "../..", wantErr: true},
		{in: "./.", wantErr: true},
		{in: "a/..", wantErr: true},
		{in: "https://github.com/../..", wantErr: true},
		{in: "", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := parseRepo(tt.in)

			if tt.wantErr {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRun_Precedence(t *testing.T) {
	originRepo(t, "git@github.com:o/r.git")

	file := writeConfig(t, "c.yaml", "parallel: 2\nupdate_every: 20\nidle_exit: 30\nnotify_command: notify-send\n")

	// default < file
	out, err := runConfigCmd(t, "--config", file)
	require.NoError(t, err)
	assert.Contains(t, out, "parallel: 2\n")
	assert.Contains(t, out, "update_every: 20\n")
	assert.Contains(t, out, "idle_exit: 30\n")
	assert.Contains(t, out, "notify_command: (set)\n")

	// file < env
	t.Setenv("MUSTER_PARALLEL", "3")
	t.Setenv("MUSTER_UPDATE_EVERY", "25")

	out, err = runConfigCmd(t, "--config", file)
	require.NoError(t, err)
	assert.Contains(t, out, "parallel: 3\n")
	assert.Contains(t, out, "update_every: 25\n")
	assert.Contains(t, out, "idle_exit: 30\n")

	// env < flag
	out, err = runConfigCmd(t, "--config", file, "--parallel", "4")
	require.NoError(t, err)
	assert.Contains(t, out, "parallel: 4\n")
	assert.Contains(t, out, "update_every: 25\n")
}

func TestRun_EnvOnly(t *testing.T) {
	t.Setenv("MUSTER_PERMISSION_MODE", "manual")
	t.Setenv("MUSTER_NO_MERGE", "true")
	t.Setenv("MUSTER_ROUNDS", "3")
	t.Setenv("MUSTER_MILESTONE", "v7")
	t.Setenv("MUSTER_NOTIFY_COMMAND", "say")

	out, err := runConfigCmd(t, "o/r")

	require.NoError(t, err)
	assert.Contains(t, out, "permission_mode: manual\n")
	assert.Contains(t, out, "no_merge: true\n")
	assert.Contains(t, out, "rounds: 3\n")
	assert.Contains(t, out, "milestone: v7\n")
	assert.Contains(t, out, "notify_command: (set)\n")
}

func TestRun_ValidatesEveryLayer(t *testing.T) {
	t.Run("env", func(t *testing.T) {
		t.Setenv("MUSTER_PARALLEL", "9")

		_, err := runCmd(t)
		require.ErrorContains(t, err, "parallel 9: must be a whole number from 1 to 5")
	})

	t.Run("file", func(t *testing.T) {
		_, err := runCmd(t, "--config", writeConfig(t, "c.yaml", "permission_mode: bypassPermissions\n"))
		require.ErrorContains(t, err, "bypassPermissions")
	})

	t.Run("file non-integer", func(t *testing.T) {
		_, err := runCmd(t, "--config", writeConfig(t, "c.yaml", "update_every: 7.5\n"))
		require.ErrorContains(t, err, "update_every")
	})

	t.Run("env bad bool", func(t *testing.T) {
		t.Setenv("MUSTER_NO_MERGE", "maybe")

		_, err := runCmd(t)
		require.ErrorContains(t, err, "no_merge")
	})
}

func TestRun_JSONConfig(t *testing.T) {
	out, err := runConfigCmd(t, "o/r", "--config", writeConfig(t, "c.json", `{"parallel": 5, "no_merge": true, "rounds": 2}`))

	require.NoError(t, err)
	assert.Contains(t, out, "parallel: 5\n")
	assert.Contains(t, out, "no_merge: true\n")
	assert.Contains(t, out, "rounds: 2\n")
}

func TestRun_UnknownConfigKeyWarns(t *testing.T) {
	var logs bytes.Buffer

	prev := slog.Default()

	t.Cleanup(func() { slog.SetDefault(prev) })

	// setup() replaces the default logger, so call the loader directly.
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	cmd := newRunCommand(&cmdFlags{})
	file := writeConfig(t, "c.yaml", "unknown_key: 2\nparallel: 2\n")

	cfg, err := loadRunConfig(t.Context(), nil, file, cmd.Flags(), []string{"o/r"})

	require.NoError(t, err)
	assert.Equal(t, 2, cfg.Parallel)
	assert.Contains(t, logs.String(), "level=WARN")
	assert.Contains(t, logs.String(), "key=unknown_key")
	assert.NotContains(t, logs.String(), "key=parallel")
}

func TestRun_MissingConfigFile(t *testing.T) {
	_, err := runCmd(t, "--config", filepath.Join(t.TempDir(), "missing.yaml"))

	require.Error(t, err)
}

func TestRun_HelpDocumentsOptions(t *testing.T) {
	out, err := runCmd(t, "--help")

	require.NoError(t, err)

	for _, want := range []string{
		"--milestone", "--parallel", "--rounds", "--update-every", "--idle-exit", "--permission-mode", "--agent", "--no-merge", "--yes",
		"(1 to 5) (default 1)", "(5 to 30) (default 10)", "default 0)", `(default "auto")`,
		"default: no milestone filter", "default: off", "default: the worker chooses", "auto, manual, acceptEdits, dontAsk",
		`(claude, kiro); a resumed run keeps the one it was started with (default "claude")`, "MUSTER_AGENT",
		"--kiro-trust-tools", "empty for none (default: all tools)", "kiro-cli chat --resume-id <id>",
		"--implement-skill", "MUSTER_IMPLEMENT_SKILL", "/<name> <issue url> [rounds]", "QUESTION: line",
		"The value built-in is the", "or built-in for the one muster brings (default: built-in)",
		"--triage-skill", "MUSTER_TRIAGE_SKILL", `{"issue": 32, "verdict": "review", "question": "...", "reason": "..."}`,
		"MUSTER_", "notify_command", "Precedence: flag, environment, config file, default",
	} {
		assert.Contains(t, out, want)
	}

	assert.Contains(t, out, "owner/repo")
}

func TestRun_PrecedenceCases(t *testing.T) {
	originRepo(t, "git@github.com:o/r.git")

	file := writeConfig(t, "c.yaml", "parallel: 2\npermission_mode: manual\nno_merge: true\n")

	t.Run("flag over file", func(t *testing.T) {
		out, err := runConfigCmd(t, "--config", file, "--parallel", "4", "--permission-mode", "dontAsk")
		require.NoError(t, err)
		assert.Contains(t, out, "parallel: 4\n")
		assert.Contains(t, out, "permission_mode: dontAsk\n")
	})

	t.Run("string setting env over file", func(t *testing.T) {
		t.Setenv("MUSTER_PERMISSION_MODE", "acceptEdits")

		out, err := runConfigCmd(t, "--config", file)
		require.NoError(t, err)
		assert.Contains(t, out, "permission_mode: acceptEdits\n")
	})

	t.Run("flag equal to default still beats env", func(t *testing.T) {
		t.Setenv("MUSTER_PARALLEL", "3")

		out, err := runConfigCmd(t, "--parallel", "1")
		require.NoError(t, err)
		assert.Contains(t, out, "parallel: 1\n")
	})

	t.Run("no-merge=false beats env and file", func(t *testing.T) {
		t.Setenv("MUSTER_NO_MERGE", "true")

		out, err := runConfigCmd(t, "--config", file, "--no-merge=false")
		require.NoError(t, err)
		assert.Contains(t, out, "no_merge: false\n")
	})

	t.Run("file bool yes is rejected", func(t *testing.T) {
		_, err := runCmd(t, "--config", writeConfig(t, "c.yaml", "no_merge: maybe\n"))
		require.ErrorContains(t, err, "no_merge")
	})
}

func TestRun_Agent(t *testing.T) {
	tests := []struct {
		env     map[string]string
		name    string
		file    string
		wantErr string
		want    string
		args    []string
		wantSet bool
	}{
		{name: "default", want: "claude"},
		{name: "file", file: "agent: kiro\n", want: "kiro", wantSet: true},
		{name: "env over file", file: "agent: kiro\n", env: map[string]string{"MUSTER_AGENT": "claude"}, want: "claude", wantSet: true},
		{name: "flag over env", env: map[string]string{"MUSTER_AGENT": "claude"}, args: []string{"--agent", "kiro"}, want: "kiro", wantSet: true},
		{
			name: "flag equal to default over env and file", file: "agent: kiro\n", env: map[string]string{"MUSTER_AGENT": "kiro"},
			args: []string{"--agent=claude"}, want: "claude", wantSet: true,
		},
		{name: "spaces around it", env: map[string]string{"MUSTER_AGENT": " kiro "}, want: "kiro", wantSet: true},
		{name: "unknown flag value", args: []string{"--agent=codex"}, wantErr: `invalid agent "codex": must be one of claude, kiro`},
		{
			name: "unknown env value", env: map[string]string{"MUSTER_AGENT": "Claude"},
			wantErr: `invalid agent "Claude": must be one of claude, kiro`,
		},
		{name: "unknown file value", file: "agent: gpt\n", wantErr: `invalid agent "gpt": must be one of claude, kiro`},
		{name: "empty flag value", args: []string{"--agent="}, wantErr: `invalid agent "": must be one of claude, kiro`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			file := ""
			if tt.file != "" {
				file = writeConfig(t, "c.yaml", tt.file)
			}

			cmd := newRunCommand(&cmdFlags{})
			require.NoError(t, cmd.Flags().Parse(tt.args))

			cfg, err := loadRunConfig(t.Context(), nil, file, cmd.Flags(), []string{"o/r"})

			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.Agent)
			assert.Equal(t, tt.wantSet, cfg.AgentSet)
			assert.Equal(t, tt.want, cfg.core().Agent)
		})
	}
}

func TestRun_KiroTrustTools(t *testing.T) {
	tests := []struct {
		env  map[string]string
		name string
		file string
		want []string
		args []string
		set  bool
	}{
		{name: "unset trusts all"},
		{name: "flag all trusts all", args: []string{"--kiro-trust-tools", "all"}, set: true},
		{name: "env all trusts all", env: map[string]string{"MUSTER_KIRO_TRUST_TOOLS": " all "}, set: true},
		{name: "file string all trusts all", file: "kiro_trust_tools: all\n", set: true},
		{name: "file list of all trusts all", file: "kiro_trust_tools: [all]\n", set: true},
		{name: "all over a file list", file: "kiro_trust_tools: [read]\n", args: []string{"--kiro-trust-tools=all"}, set: true},
		{name: "all among other tools is a tool", args: []string{"--kiro-trust-tools=all,read"}, want: []string{"all", "read"}},
		{name: "file list with all among others", file: "kiro_trust_tools: [read, all]\n", want: []string{"read", "all"}},
		{name: "all before a comma is a tool", args: []string{"--kiro-trust-tools=all,"}, want: []string{"all"}},
		{name: "all after a comma is a tool", args: []string{"--kiro-trust-tools=,all"}, want: []string{"all"}},
		{name: "env all before a comma is a tool", env: map[string]string{"MUSTER_KIRO_TRUST_TOOLS": "all, "}, want: []string{"all"}},
		{name: "file string all before a comma is a tool", file: "kiro_trust_tools: \"all,\"\n", want: []string{"all"}},
		{name: "file list of all and a blank item is a list", file: "kiro_trust_tools: [all, \"\"]\n", want: []string{"all"}},
		{name: "file list of a blank item and all is a list", file: "kiro_trust_tools: [\" \", all]\n", want: []string{"all"}},
		{name: "file list of all with spaces trusts all", file: "kiro_trust_tools: [\" all \"]\n", set: true},
		{name: "all twice is a list", args: []string{"--kiro-trust-tools=all,all"}, want: []string{"all", "all"}},
		{name: "all in another case is a tool", args: []string{"--kiro-trust-tools=ALL"}, want: []string{"ALL"}},
		{name: "file list", file: "kiro_trust_tools: [read, \" write \"]\n", want: []string{"read", "write"}},
		{name: "file empty list trusts none", file: "kiro_trust_tools: []\n", want: []string{}},
		{name: "file string", file: "kiro_trust_tools: read,shell\n", want: []string{"read", "shell"}},
		{
			name: "env over file", file: "kiro_trust_tools: [read]\n", env: map[string]string{"MUSTER_KIRO_TRUST_TOOLS": " write , ,shell"},
			want: []string{"write", "shell"},
		},
		{name: "empty env trusts none", env: map[string]string{"MUSTER_KIRO_TRUST_TOOLS": ""}, want: []string{}},
		{
			name: "empty env over file trusts none", file: "kiro_trust_tools: [read]\n", env: map[string]string{"MUSTER_KIRO_TRUST_TOOLS": ""},
			want: []string{},
		},
		{
			name: "flag over empty env", env: map[string]string{"MUSTER_KIRO_TRUST_TOOLS": ""}, args: []string{"--kiro-trust-tools=read"},
			want: []string{"read"},
		},
		{name: "file null trusts none", file: "kiro_trust_tools:\n", want: []string{}},
		{name: "file explicit null trusts none", file: "kiro_trust_tools: null\n", want: []string{}},
		{name: "file empty string trusts none", file: "kiro_trust_tools: \"\"\n", want: []string{}},
		{
			name: "env over file null", file: "kiro_trust_tools:\n", env: map[string]string{"MUSTER_KIRO_TRUST_TOOLS": "read"},
			want: []string{"read"},
		},
		{name: "flag over file null", file: "kiro_trust_tools:\n", args: []string{"--kiro-trust-tools=read"}, want: []string{"read"}},
		{
			name: "flag over env", env: map[string]string{"MUSTER_KIRO_TRUST_TOOLS": "write"}, args: []string{"--kiro-trust-tools=read"},
			want: []string{"read"},
		},
		{name: "empty flag trusts none", args: []string{"--kiro-trust-tools="}, want: []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			file := ""
			if tt.file != "" {
				file = writeConfig(t, "c.yaml", tt.file)
			}

			cmd := newRunCommand(&cmdFlags{})
			require.NoError(t, cmd.Flags().Parse(tt.args))

			cfg, err := loadRunConfig(t.Context(), nil, file, cmd.Flags(), []string{"o/r"})

			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.KiroTrustTools)
			assert.Equal(t, tt.want != nil || tt.set, cfg.KiroTrustToolsSet, "set only when given")
		})
	}
}

func TestPrintRunConfig_Kiro(t *testing.T) {
	tests := []struct {
		name  string
		agent string
		want  string
		tools []string
	}{
		{name: "claude says nothing of it", agent: "claude"},
		{name: "all", agent: "kiro", want: "kiro_trust_tools: (all)\n"},
		{name: "none", agent: "kiro", tools: []string{}, want: "kiro_trust_tools: (none)\n"},
		{name: "a list", agent: "kiro", tools: []string{"read", "shell"}, want: "kiro_trust_tools: read,shell\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			printRunConfig(&out, &runConfig{Repo: "o/r", Agent: tt.agent, KiroTrustTools: tt.tools})

			if tt.want == "" {
				assert.NotContains(t, out.String(), "kiro_trust_tools")

				return
			}

			assert.Contains(t, out.String(), "agent: kiro\n"+tt.want)
		})
	}
}

// An unknown agent fails before anything starts, the checkout and the log included.
func TestRun_UnknownAgentFailsFirst(t *testing.T) {
	_, err := runCmd(t, "o/r", "--agent", "codex")

	require.EqualError(t, err, `invalid agent "codex": must be one of claude, kiro`)
}

func TestRun_EveryKeyHasFlagExceptNotify(t *testing.T) {
	cmd := newRunCommand(&cmdFlags{})

	for _, key := range knownKeys {
		if key == keyNotifyCommand {
			continue
		}

		assert.NotNil(t, cmd.Flags().Lookup(flagName(key)), key)
	}
}

type fakeTitleFinder struct {
	err   error
	title string
}

func (f fakeTitleFinder) MilestoneTitleByNumber(context.Context, string, int) (string, error) {
	return f.title, f.err
}

func TestKeepRecordedMilestone(t *testing.T) {
	tests := []struct {
		finder     fakeTitleFinder
		name       string
		warning    string
		cfgNumber  int
		recorded   int
		wantNumber int
	}{
		{name: "agree", finder: fakeTitleFinder{title: "B"}, cfgNumber: 1, recorded: 1, wantNumber: 1},
		{name: "no recorded number", cfgNumber: 2, recorded: 0, wantNumber: 2},
		{name: "title matches nothing", cfgNumber: 0, recorded: 1, wantNumber: 1},
		{name: "recorded milestone deleted", finder: fakeTitleFinder{err: github.ErrMilestoneNotFound}, cfgNumber: 2, recorded: 1, wantNumber: 2},
		{
			name: "another milestone has the title", finder: fakeTitleFinder{title: "B"}, cfgNumber: 2, recorded: 1, wantNumber: 1,
			warning: "Warning: the run follows milestone #1, now titled \"B\". Another milestone, #2, now has the title \"A\" and is not used.\n",
		},
		{name: "lookup fails", finder: fakeTitleFinder{err: errors.New("no network")}, cfgNumber: 2, recorded: 1, wantNumber: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &runConfig{Repo: "o/r", Milestone: "A", MilestoneNumber: tt.cfgNumber}

			var out strings.Builder

			keepRecordedMilestone(t.Context(), &out, tt.finder, cfg, tt.recorded)

			assert.Equal(t, tt.wantNumber, cfg.MilestoneNumber)
			assert.Equal(t, tt.warning, out.String())
		})
	}
}
