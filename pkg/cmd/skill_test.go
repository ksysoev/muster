package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
	"github.com/ksysoev/muster/pkg/store"
)

func TestRun_SkillSettings(t *testing.T) {
	for key, value := range map[string]func(*runConfig) (string, bool){
		"implement_skill": func(cfg *runConfig) (string, bool) { return cfg.ImplementSkill, cfg.ImplementSkillSet },
		"triage_skill":    func(cfg *runConfig) (string, bool) { return cfg.TriageSkill, cfg.TriageSkillSet },
	} {
		t.Run(key, func(t *testing.T) { testSkillSetting(t, key, value) })
	}
}

// testSkillSetting checks how the setting key, which chooses a skill, is read. value returns it and whether it was given.
func testSkillSetting(t *testing.T, key string, value func(*runConfig) (string, bool)) {
	t.Helper()

	t.Chdir(t.TempDir())

	dir, err := os.Getwd()
	require.NoError(t, err)

	dir, err = filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	flag := "--" + flagName(key)
	empty := "invalid " + key + ": it is empty, give the name of an installed skill, the path of a file, or built-in for "

	env := func(value string) map[string]string {
		return map[string]string{"MUSTER_" + strings.ToUpper(key): value}
	}

	tests := []struct {
		env     map[string]string
		name    string
		file    string
		want    string
		wantErr string
		args    []string
		unset   bool
	}{
		{name: "unset is the built-in one", unset: true},
		{name: "built-in flag over env and file", file: key + ": x\n", env: env("y"), args: []string{flag, "built-in"}},
		{name: "built-in env over file", file: key + ": x\n", env: env(" built-in ")},
		{name: "built-in in file", file: key + ": built-in\n"},
		{name: "env over built-in in file", file: key + ": built-in\n", env: env("y"), want: "y"},
		{name: "flag over built-in env", env: env("built-in"), args: []string{flag, "z"}, want: "z"},
		{name: "path of one named built-in", args: []string{flag, "./built-in"}, want: filepath.Join(dir, "built-in")},
		{name: "built-in in other letters is a name", args: []string{flag, "Built-In"}, want: "Built-In"},
		{name: "file", file: key + ": from-file\n", want: "from-file"},
		{name: "env over file", file: key + ": from-file\n", env: env(" from-env "), want: "from-env"},
		{name: "flag over env and file", file: key + ": x\n", env: env("y"), args: []string{flag, "z"}, want: "z"},
		{name: "flag over empty env", env: env(""), args: []string{flag + "=z"}, want: "z"},
		{name: "env over file null", file: key + ":\n", env: env("y"), want: "y"},
		{
			name: "relative path", args: []string{flag, "./prompts/implement.md"},
			want: filepath.Join(dir, "prompts", "implement.md"),
		},
		{
			name: "path by its separator", args: []string{flag, "prompts/implement"},
			want: filepath.Join(dir, "prompts", "implement"),
		},
		{name: "path by its extension", env: env("implement.md"), want: filepath.Join(dir, "implement.md")},
		{name: "absolute path", args: []string{flag, "/a/../b/x.md"}, want: "/b/x.md"},
		{name: "empty flag", args: []string{flag + "="}, wantErr: empty},
		{name: "blank flag", args: []string{flag + "= "}, wantErr: empty},
		{name: "empty env", env: env(""), wantErr: empty},
		{name: "empty env over file", file: key + ": x\n", env: env(""), wantErr: empty},
		{name: "empty in file", file: key + ": \"\"\n", wantErr: empty},
		{name: "null in file", file: key + ":\n", wantErr: empty},
		{name: "slash command", args: []string{flag, "/my-skill"}, want: "/my-skill"},
		{
			name: "two words", args: []string{flag, "my skill"},
			wantErr: "invalid " + key + ` "my skill": a skill name has only `,
		},
		{name: "plugin skill", args: []string{flag, "plugin:skill"}, wantErr: "invalid " + key + ` "plugin:skill"`},
		{name: "looks like a flag", args: []string{flag + "=-x"}, wantErr: "invalid " + key + ` "-x"`},
		{name: "parent directory", args: []string{flag, ".."}, wantErr: "invalid " + key + ` ".."`},
		{name: "two lines", env: env("a\nb"), wantErr: "invalid " + key + ` "a\nb"`},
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
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)

			got, set := value(cfg)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, !tt.unset, set)
		})
	}
}

// With --no-triage a triage skill that is not valid counts as not given, so that a resumed run keeps its own.
func TestRun_InvalidTriageSkillWithoutTriage(t *testing.T) {
	for _, value := range []string{"", "a b"} {
		cmd := newRunCommand(&cmdFlags{})
		require.NoError(t, cmd.Flags().Parse([]string{"--no-triage", "--triage-skill", value}))

		cfg, err := loadRunConfig(t.Context(), nil, "", cmd.Flags(), []string{"o/r"})
		require.NoError(t, err)
		assert.False(t, cfg.TriageSkillSet)
		assert.Empty(t, cfg.TriageSkill)
	}
}

func TestChosenSkill(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	file := filepath.Join(dir, "implement.md")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))

	link := filepath.Join(dir, "link.md")
	require.NoError(t, os.Symlink(file, link))

	secret := filepath.Join(dir, "secret.md")
	require.NoError(t, os.WriteFile(secret, []byte("x"), 0o000))

	noInstall := func() (string, error) { return "", errors.New("the built-in skill is not needed") }

	tests := []struct {
		install func() (string, error)
		name    string
		value   string
		wantErr string
		want    workfiles.Skill
	}{
		{
			name: "built-in", install: func() (string, error) { return "/state/SKILL.md", nil },
			want: workfiles.Skill{File: "/state/SKILL.md"},
		},
		{name: "built-in not written", install: func() (string, error) { return "", errors.New("disk full") }, wantErr: "disk full"},
		{name: "name", value: "my-skill", want: workfiles.Skill{Name: "my-skill"}},
		{name: "file", value: file, want: workfiles.Skill{File: file}},
		{name: "link to a file", value: link, want: workfiles.Skill{File: link}},
		{name: "missing", value: filepath.Join(dir, "gone.md"), wantErr: filepath.Join(dir, "gone.md")},
		{name: "directory", value: dir, wantErr: dir + " is not a regular file"},
		{name: "device", value: os.DevNull, wantErr: os.DevNull + " is not a regular file"},
		{name: "unreadable", value: secret, wantErr: secret},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.value == secret && os.Getuid() == 0 {
				t.Skip("root reads every file")
			}

			install := tt.install
			if install == nil {
				install = noInstall
			}

			got, err := chosenSkill("implement_skill", tt.value, install)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)

				if tt.value != "" {
					require.ErrorContains(t, err, "invalid implement_skill: ")
				}

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestResumeSkills(t *testing.T) {
	tests := []struct {
		name     string
		given    string
		recorded string
		want     string
		wantOut  string
		moved    string
		started  bool
		builtIn  bool // given as built-in
	}{
		{name: "moved, file of the checkout", started: true, moved: "/old", recorded: "/old/p/x.md", want: "/new/p/x.md"},
		{name: "moved, same file given", started: true, moved: "/old", recorded: "/old/x.md", given: "/new/x.md", want: "/new/x.md"},
		{name: "moved, file elsewhere", started: true, moved: "/old", recorded: "/older/x.md", want: "/older/x.md"},
		{name: "moved, name", started: true, moved: "/old", recorded: "a", want: "a"},
		{name: "not moved", started: true, recorded: "/old/x.md", want: "/old/x.md"},
		{name: "new run, unset"},
		{name: "new run, given", given: "a", want: "a"},
		{name: "old log", started: true},
		{name: "resume keeps it", started: true, recorded: "a", want: "a"},
		{name: "resume with the same", started: true, recorded: "a", given: "a", want: "a"},
		{
			name: "resume with another", started: true, recorded: "a", given: "/b.md", want: "/b.md",
			wantOut: "implement_skill changes from a to /b.md.\n",
		},
		{name: "old log with one", started: true, given: "a", want: "a", wantOut: "implement_skill changes from (built-in) to a.\n"},
		{
			name: "resume with built-in", started: true, recorded: "a", builtIn: true,
			wantOut: "implement_skill changes from a to (built-in).\n",
		},
		{
			name: "moved, resume with built-in", started: true, moved: "/old", recorded: "/old/x.md", builtIn: true,
			wantOut: "implement_skill changes from /new/x.md to (built-in).\n",
		},
		{name: "old log with built-in", started: true, builtIn: true},
		{name: "new run, built-in", builtIn: true},
		{name: "old log with an installed skill named built-in", started: true, recorded: "built-in", want: "built-in"},
		{
			name: "control characters are dropped", started: true, recorded: "/a\x1b[31m.md", given: "b", want: "b",
			wantOut: "implement_skill changes from " + cleanText("/a\x1b[31m.md") + " to b.\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := &core.Run{Started: tt.started, Config: core.RunConfig{ImplementSkill: tt.recorded}}
			set := tt.builtIn || tt.given != ""
			cfg := &runConfig{ImplementSkill: tt.given, ImplementSkillSet: set, Checkout: "/new"}

			assert.Equal(t, tt.wantOut, resumeSkills(cfg, run, tt.moved))
			assert.Equal(t, tt.want, cfg.ImplementSkill)
			assert.Empty(t, cfg.TriageSkill)

			run = &core.Run{Started: tt.started, Config: core.RunConfig{TriageSkill: tt.recorded}}
			cfg = &runConfig{TriageSkill: tt.given, TriageSkillSet: set, Checkout: "/new"}

			assert.Equal(t, strings.ReplaceAll(tt.wantOut, "implement_skill", "triage_skill"), resumeSkills(cfg, run, tt.moved))
			assert.Equal(t, tt.want, cfg.TriageSkill)
			assert.Empty(t, cfg.ImplementSkill)
		})
	}
}

func TestCheckoutFile(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	checkout := filepath.Join(base, "repo")
	link := filepath.Join(base, "link")

	require.NoError(t, os.MkdirAll(filepath.Join(checkout, "p"), 0o750))
	require.NoError(t, os.Mkdir(filepath.Join(base, "other"), 0o750))
	require.NoError(t, os.Symlink(base, link))

	assert.Empty(t, checkoutFile("", checkout))
	assert.Equal(t, "my-skill", checkoutFile("my-skill", checkout))
	assert.Equal(t, filepath.Join(checkout, "p", "x.md"), checkoutFile(filepath.Join(link, "repo", "p", "x.md"), checkout))
	assert.Equal(t, filepath.Join(link, "other", "x.md"), checkoutFile(filepath.Join(link, "other", "x.md"), checkout), "not of the checkout")
	assert.Equal(t, filepath.Join(link, "gone", "x.md"), checkoutFile(filepath.Join(link, "gone", "x.md"), checkout))
}

// prompt returns the prompt of the worker for issue 7, with all that the agent was started with for claude.
func (w *world) prompt(t *testing.T, agent string) string {
	t.Helper()

	if agent == agentKiro {
		data, err := os.ReadFile(filepath.Join(w.bin, "kiro-prompt-7"))
		require.NoError(t, err)

		return string(data)
	}

	starts := w.starts(t)
	require.NotEmpty(t, starts)

	return starts[0]
}

// The workers of both agents follow the skill that the user chose, are told the contract, and are reported with their
// pull request.
func TestRun_ImplementSkill(t *testing.T) {
	const file = "prompts/implement.md"

	tests := []struct {
		name  string
		value string
		want  string
	}{
		{name: "installed", value: "my-skill", want: "/my-skill https://github.com/o/repo/issues/7 2"},
		{name: "installed, named as muster's was", value: "implement-issue", want: "/implement-issue https://github.com/o/repo/issues/7 2"},
		{name: "file", value: "./" + file, want: "Read the file `%REPO%/" + file + "` and follow it "},
	}

	for _, agent := range agentNames {
		for _, tt := range tests {
			t.Run(agent+", "+tt.name, func(t *testing.T) {
				w := newWorld(t)
				home := kiroWorld(t, w)

				repo, err := filepath.EvalSymlinks(w.repo)
				require.NoError(t, err)

				w.write(t, "Do it.", w.repo, filepath.FromSlash(file))
				w.write(t, "status: pr-open https://github.com/o/repo/pull/40 ci=green", w.bin, "result-7")

				if tt.value != "./"+file {
					w.write(t, "x", w.config, "skills", tt.value, "SKILL.md")
					w.write(t, "x", home, ".kiro", "skills", tt.value, "SKILL.md")
				}

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				var out output

				out.when(t, cancel, "#7 → https://github.com/o/repo/pull/40")
				require.NoError(t, w.muster(ctx, &out, "--agent", agent, "--rounds", "2", "--implement-skill", tt.value), out.String())
				require.ErrorIs(t, ctx.Err(), context.Canceled, "the pull request was not reported")

				prompt := w.prompt(t, agent)
				assert.Contains(t, prompt, strings.ReplaceAll(tt.want, "%REPO%", repo))
				assert.Contains(t, prompt, "starting with the line QUESTION:")
				assert.Contains(t, prompt, "status: pr-open <pr-url> ci=<green|red|pending>")

				written, err := filepath.Glob(filepath.Join(w.home, "muster", "skills", "implement-issue-*"))
				require.NoError(t, err)
				assert.Empty(t, written, "the built-in skill is not written")
			})
		}
	}
}

// A skill that is not there is refused before anything starts, whatever the agent.
func TestRun_ImplementSkillRefused(t *testing.T) {
	tests := []struct {
		name  string
		agent string
		value string
		want  []string
	}{
		{
			name: "claude, not installed", agent: agentClaude, value: "my-skill",
			want: []string{"my-skill/SKILL.md in %CONFIG%/skills or ", ".claude/skills"},
		},
		{
			name: "kiro, only in the checkout", agent: agentKiro, value: "local",
			want: []string{"%HOME%/.kiro/skills", "%HOME%/.agents/skills", ".kiro/skills/local/SKILL.md is only in the checkout"},
		},
		{name: "claude, no file", agent: agentClaude, value: "./gone.md", want: []string{"/gone.md"}},
		{name: "kiro, no file", agent: agentKiro, value: "./gone.md", want: []string{"/gone.md"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			home := kiroWorld(t, w)
			w.write(t, "x", w.repo, ".kiro", "skills", "local", "SKILL.md")

			var out output

			err := w.muster(t.Context(), &out, "--agent", tt.agent, "--implement-skill", tt.value)

			require.ErrorContains(t, err, "nothing was started")

			for _, want := range tt.want {
				require.ErrorContains(t, err, strings.NewReplacer("%CONFIG%", w.config, "%HOME%", home).Replace(want))
			}

			assert.Empty(t, w.starts(t))
			assert.NotContains(t, w.kiroCalls(t), "chat")
			assert.Empty(t, w.recordedSkills(t))
		})
	}
}

// recordedSkills returns the implement_skill that each run_started and run_resumed event of the run of o/repo records.
func (w *world) recordedSkills(t *testing.T) []string {
	t.Helper()

	events, err := store.Load(filepath.Join(store.RunDir(w.home, "o/repo", ""), store.LogFile))
	require.NoError(t, err)

	var skills []string

	for _, e := range events {
		if e.Type == core.EventRunStarted || e.Type == core.EventRunResumed {
			var p core.RunStarted

			require.NoError(t, json.Unmarshal(e.Payload, &p))

			skills = append(skills, p.Config.ImplementSkill)
		}
	}

	return skills
}

// A run records its skill. A resume that gives none keeps it, also from another directory, and one that gives another
// uses that for the next workers and says so, once the checks have passed. Issue 7 is started by the first run, which
// Ctrl-C ends, and issue 8 by the resumed one.
func TestRun_ImplementSkillOnResume(t *testing.T) {
	tests := []struct {
		name       string
		start      string
		resume     string
		wantErr    string
		want       string // the skill of the resumed run, with %REPO% for the checkout
		wantChange string
		wantPrompt string
	}{
		{name: "built-in is kept", want: "", wantPrompt: "Read the file `"},
		{name: "a name is kept", start: "one", want: "one", wantPrompt: " /one https://github.com/o/repo/issues/8\n"},
		{name: "a file is kept", start: "./x.md", want: "%REPO%/x.md", wantPrompt: "/x.md` and follow it "},
		{name: "the same says nothing", start: "one", resume: "one", want: "one", wantPrompt: " /one "},
		{
			name: "another replaces it", start: "one", resume: "two", want: "two", wantPrompt: " /two ",
			wantChange: "implement_skill changes from one to two.\n",
		},
		{
			name: "one replaces the built-in", resume: "two", want: "two", wantPrompt: " /two ",
			wantChange: "implement_skill changes from (built-in) to two.\n",
		},
		{
			name: "built-in replaces a name", start: "one", resume: "built-in", wantPrompt: "/muster/skills/implement-issue-",
			wantChange: "implement_skill changes from one to (built-in).\n",
		},
		{name: "built-in for built-in says nothing", resume: "built-in", wantPrompt: "/muster/skills/implement-issue-"},
		{name: "one that is not there changes nothing", start: "one", resume: "three", wantErr: "skill not found for Claude Code"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.write(t, "x", w.config, "skills", "one", "SKILL.md")
			w.write(t, "x", w.config, "skills", "two", "SKILL.md")
			w.write(t, "x", w.config, "skills", "built-in", "SKILL.md") // never used
			w.write(t, "x", w.repo, "x.md")

			repo, err := filepath.EvalSymlinks(w.repo)
			require.NoError(t, err)

			flag := func(value string) []string {
				if value == "" {
					return nil
				}

				return []string{"--implement-skill", value}
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var first output

			first.when(t, cancel, "#7 started: ")
			require.NoError(t, w.muster(ctx, &first, flag(tt.start)...))
			require.Len(t, w.starts(t), 1)

			w.write(t, "status: failed no network", w.bin, "result-7")
			w.write(t, "status: failed no network", w.bin, "result-8")

			sub := filepath.Join(w.repo, "sub")
			require.NoError(t, os.Mkdir(sub, 0o750))
			t.Chdir(sub)

			var second output

			err = w.muster(t.Context(), &second, flag(tt.resume)...)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.NotContains(t, second.String(), "implement_skill changes")
				assert.Equal(t, []string{tt.start}, w.recordedSkills(t))
				assert.Len(t, w.starts(t), 1)

				return
			}

			require.NoError(t, err)

			want := strings.ReplaceAll(tt.want, "%REPO%", repo)
			assert.Contains(t, second.messages(), "\nimplement_skill: "+skillText(want)+"\n")

			if tt.wantChange == "" {
				assert.NotContains(t, second.messages(), "implement_skill changes")
			} else {
				assert.Contains(t, second.messages(), "\n"+tt.wantChange+"Resuming the run started at ")
			}

			recorded := w.recordedSkills(t)
			require.Len(t, recorded, 2)
			assert.Equal(t, want, recorded[1])

			starts := w.starts(t)
			require.Len(t, starts, 2)
			assert.Contains(t, starts[1], tt.wantPrompt)

			status, err := statusCmd(t)
			require.NoError(t, err)
			assert.Contains(t, status, "\nimplement_skill: "+skillText(want)+"\n")

			var third output

			require.NoError(t, w.muster(t.Context(), &third))
			assert.Contains(t, third.messages(), "\nimplement_skill: "+skillText(want)+"\n", "a later resume keeps it")
			assert.NotContains(t, third.messages(), "implement_skill changes")
		})
	}
}
