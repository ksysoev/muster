package claude

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// startedMilli is the startedAt of the working fixture.
const startedMilli = 1797428623562

// newTestRuntime returns a Runtime on fresh directories, with the runner it calls.
func newTestRuntime(t *testing.T) (*Runtime, *MockRunner) {
	t.Helper()

	runner := NewMockRunner(t)
	r := New(runner, t.TempDir(), t.TempDir(), t.TempDir(), workfiles.Skill{File: "/state/implement-1/SKILL.md"})
	r.managedSettings = ""
	r.sessionPoll = time.Millisecond

	// Every look at the clock takes 10 seconds, so that waiting ends without waiting.
	now := time.UnixMilli(startedMilli)
	r.now = func() time.Time {
		defer func() { now = now.Add(10 * time.Second) }()

		return now
	}

	return r, runner
}

// listArgs are the arguments that list the sessions.
var listArgs = []string{"agents", "--json", "--all"}

func writeFile(t *testing.T, data string, elem ...string) {
	t.Helper()

	path := filepath.Join(elem...)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
}

func readFixture(t *testing.T, elem ...string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(append([]string{"testdata"}, elem...)...))
	require.NoError(t, err)

	return string(data)
}

func TestRuntime_JobNotes(t *testing.T) {
	r := New(ExecRunner{}, "/work/repo", "/work/repo/.git", "/home/u/.claude", workfiles.Skill{})

	assert.Equal(t, filepath.FromSlash("/home/u/.claude/jobs/aaaa0007/tmp/implement-issue/7"), r.JobNotes("aaaa0007", 7))
}

func TestConfigDir(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/conf")

	dir, err := ConfigDir()
	require.NoError(t, err)
	assert.Equal(t, "/conf", dir)

	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", "/home/user")

	dir, err = ConfigDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.FromSlash("/home/user/.claude"), dir)
}

func TestRuntime_agents(t *testing.T) {
	runErr := errors.New("boom")

	tests := []struct {
		runErr  error
		wantErr error
		name    string
		out     string
		want    int
	}{
		{name: "no sessions", out: "[]\n"},
		{name: "one session", out: readFixture(t, "agents", "working.json"), want: 1},
		{name: "claude fails", runErr: runErr, wantErr: runErr},
		{name: "empty output", wantErr: ErrAgentList},
		{name: "null", out: "null", wantErr: ErrAgentList},
		{name: "an object", out: `{"error":"x"}`, wantErr: ErrAgentList},
		{name: "cut short", out: `[{"id":`, wantErr: ErrAgentList},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(tt.out)}, tt.runErr)

			agents, err := r.agents(t.Context())

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				require.ErrorIs(t, r.CheckAgents(t.Context()), tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Len(t, agents, tt.want)
		})
	}
}

// startCmd is the start of a worker for issue 7.
func startCmd(rounds *int) core.StartWorker {
	return core.StartWorker{
		Issue: 7, Repo: "o/r", Name: "r-7", Worktree: "issue-7", PermissionMode: "acceptEdits", Rounds: rounds,
	}
}

func TestRuntime_StartWorker_Arguments(t *testing.T) {
	rounds := 3

	tests := []struct {
		rounds *int
		name   string
		prompt string
	}{
		{name: "rounds chosen by the worker", prompt: "https://github.com/o/r/issues/7. Follow "},
		{name: "rounds given", rounds: &rounds, prompt: "https://github.com/o/r/issues/7. Review rounds: 3. Follow "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)

			var args []string

			runner.EXPECT().Run(mock.Anything, r.dir, mock.Anything).RunAndReturn(
				func(_ context.Context, _ string, got ...string) (Output, error) {
					args = got

					return Output{Stdout: []byte("worktree made\nbackgrounded · aaaa0007 · r-7\n")}, nil
				}).Once()

			ref, err := r.StartWorker(t.Context(), startCmd(tt.rounds))

			require.NoError(t, err)
			assert.Equal(t, core.WorkerRef{ID: "aaaa0007"}, ref)

			// The exact list: no --bare, which would ignore the subscription login, and no other flag. The rule lets the
			// worker read the skill, which is outside its worktree, without a permission prompt.
			require.Len(t, args, 11)
			assert.Equal(t, []string{
				"--bg", "--worktree", "issue-7", "--name", "r-7", "--permission-mode", "acceptEdits",
				"--allowedTools=Read(//state/implement-1/**)", "--append-system-prompt",
			}, args[:9])

			note, prompt := args[9], args[10]
			assert.True(t, strings.HasPrefix(note, workfiles.Contract("$CLAUDE_JOB_DIR/tmp/implement-issue/7")+"\n\nClaude Code: "), note)
			assert.True(t, strings.HasPrefix(prompt, "Read the file `/state/implement-1/SKILL.md` and follow it "), prompt)
			assert.Contains(t, prompt, tt.prompt)
		})
	}
}

// What a worker may read without asking depends on the skill. It is told the contract whatever the skill is.
func TestRuntime_StartWorker_Skill(t *testing.T) {
	tests := []struct {
		name     string
		wantRule string
		prompt   string
		skill    workfiles.Skill
	}{
		{name: "installed", skill: workfiles.Skill{Name: "my-skill"}, prompt: "/my-skill https://github.com/o/r/issues/7"},
		{
			name: "a skill directory", skill: workfiles.Skill{File: "/skills/mine/SKILL.md"}, wantRule: "--allowedTools=Read(//skills/mine/**)",
			prompt: "Read the file `/skills/mine/SKILL.md` and follow it ",
		},
		{
			name: "a prompt file alone", skill: workfiles.Skill{File: "/home/u/implement.md"},
			wantRule: "--allowedTools=Read(//home/u/implement.md)",
			prompt:   "Read the file `/home/u/implement.md` and follow it ",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			r.skill = tt.skill

			var args []string

			runner.EXPECT().Run(mock.Anything, r.dir, mock.Anything).RunAndReturn(
				func(_ context.Context, _ string, got ...string) (Output, error) {
					args = got

					return Output{Stdout: []byte("backgrounded · aaaa0007 · r-7\n")}, nil
				}).Once()

			_, err := r.StartWorker(t.Context(), startCmd(nil))
			require.NoError(t, err)

			want := []string{"--bg", "--worktree", "issue-7", "--name", "r-7", "--permission-mode", "acceptEdits"}
			if tt.wantRule != "" {
				want = append(want, tt.wantRule)
			}

			want = append(want, "--append-system-prompt")

			require.Len(t, args, len(want)+2)
			assert.Equal(t, want, args[:len(want)])
			assert.Contains(t, args[len(want)], workfiles.Contract("$CLAUDE_JOB_DIR/tmp/implement-issue/7"))
			assert.True(t, strings.HasPrefix(args[len(want)+1], tt.prompt), args[len(want)+1])
		})
	}
}

func TestRuntime_StartWorker_WorktreeExists(t *testing.T) {
	r, _ := newTestRuntime(t) // claude is never run
	path := filepath.Join(r.dir, ".claude", "worktrees", "issue-7")
	writeFile(t, "work of an earlier run", path, "file")

	_, err := r.StartWorker(t.Context(), startCmd(nil))

	var exists *core.WorktreeExistsError

	require.ErrorAs(t, err, &exists)
	assert.Equal(t, path, exists.Path)
	assert.FileExists(t, filepath.Join(path, "file"), "the worktree is not touched")
}

func TestRuntime_StartWorker_Fallback(t *testing.T) {
	exit1 := func(msg string) error { return &CommandError{Args: []string{"--bg"}, ExitCode: 1, Message: msg} }
	trust := "Workspace not trusted. Run `claude` in /work once and accept the trust prompt, then retry."

	tests := []struct {
		launchErr error
		wantErr   error
		name      string
		list      string // empty when the sessions are not to be listed
		wantText  string
		launch    Output
		row       bool // whether the list has the worker's session
	}{
		{name: "id on stderr", launch: Output{Stderr: []byte("backgrounded · aaaa0001 · r-7")}},
		{name: "no id but a session", launch: Output{Stdout: []byte("ok")}, row: true},
		{name: "failed but a session", launchErr: exit1("timeout"), row: true},
		{name: "no id and no session", launch: Output{Stdout: []byte("ok")}, list: "[]", wantErr: ErrNoSession, wantText: "ok"},
		{name: "failed and no session", launchErr: exit1("disclaimer first"), list: "[]", wantText: "disclaimer first"},
		{name: "failed and no list", launchErr: exit1("broken"), list: "{}", wantErr: core.ErrStartUnknown, wantText: "broken"},
		{name: "no id and no list", launch: Output{Stdout: []byte("ok")}, list: "{}", wantErr: core.ErrStartUnknown, wantText: "ok"},
		{name: "not installed", launchErr: ErrNotFound, wantErr: ErrNotFound},
		{
			name: "not trusted", launch: Output{Stderr: []byte(trust)}, launchErr: exit1(trust),
			wantErr: ErrNotTrusted, wantText: "accept the trust prompt",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			runner.EXPECT().Run(mock.Anything, r.dir, mock.MatchedBy(func(args []string) bool { return args[0] == "--bg" })).
				Return(tt.launch, tt.launchErr).Once()

			list := tt.list
			if tt.row {
				list = `[{"id":"aaaa0001","name":"r-7","kind":"background","cwd":"` +
					filepath.Join(r.dir, ".claude", "worktrees", "issue-7") + `","startedAt":` + strconv.Itoa(startedMilli+900) + `}]`
			}

			if list != "" {
				runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(list)}, nil)
			}

			ref, err := r.StartWorker(t.Context(), startCmd(nil))

			if tt.wantErr == nil && tt.wantText == "" {
				require.NoError(t, err)
				assert.Equal(t, "aaaa0001", ref.ID)

				return
			}

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			}

			require.ErrorContains(t, err, tt.wantText)
		})
	}
}

// findCmd is the search for the worker that startCmd starts.
func findCmd() core.FindWorker {
	return core.FindWorker{Issue: 7, Name: "r-7", Worktree: "issue-7", RequestedAt: time.UnixMilli(startedMilli)}
}

// How long the session is looked for depends on how clear claude's answer was.
func TestRuntime_StartWorker_LooksForSession(t *testing.T) {
	refusal := &CommandError{Args: []string{"--bg"}, ExitCode: 1, Message: "nope"}

	tests := []struct {
		launchErr error
		wantErr   error // nil when the session is found
		name      string
		looks     int  // how often the sessions are listed
		worktree  bool // whether claude made the worktree
		found     bool // whether the last look finds the session
	}{
		{name: "refused", launchErr: refusal, looks: 1, wantErr: refusal},
		{name: "failed after the worktree", launchErr: refusal, worktree: true, looks: 3, wantErr: core.ErrStartUnknown},
		{name: "failed, session late", launchErr: refusal, worktree: true, looks: 2, found: true},
		{name: "timed out", launchErr: context.DeadlineExceeded, looks: 3, wantErr: context.DeadlineExceeded},
		{name: "timed out, session late", launchErr: context.DeadlineExceeded, looks: 3, found: true},
		{name: "no id", looks: 3, wantErr: ErrNoSession},
		{name: "no id after the worktree", worktree: true, looks: 3, wantErr: core.ErrStartUnknown},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			looks := 0

			runner.EXPECT().Run(mock.Anything, r.dir, mock.Anything).
				RunAndReturn(func(_ context.Context, _ string, args ...string) (Output, error) {
					if args[0] == "--bg" {
						if tt.worktree {
							require.NoError(t, os.MkdirAll(r.worktreePath("issue-7"), 0o750))
						}

						return Output{}, tt.launchErr
					}

					looks++

					if tt.found && looks == tt.looks {
						return Output{Stdout: []byte(sessionRow(r.dir))}, nil
					}

					return Output{Stdout: []byte("[]")}, nil
				})

			ref, err := r.StartWorker(t.Context(), startCmd(nil))

			assert.Equal(t, tt.looks, looks)

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Equal(t, tt.worktree, errors.Is(err, core.ErrStartUnknown))

				return
			}

			require.NoError(t, err)
			assert.Equal(t, "aaaa0001", ref.ID)
		})
	}
}

// sessionRow is a session list with the session of findCmd, for the checkout dir.
func sessionRow(dir string) string {
	return `[{"id":"aaaa0001","name":"r-7","kind":"background","cwd":"` + dir + `","startedAt":` + strconv.Itoa(startedMilli) + `}]`
}

// The claude of a killed muster may still be starting the session, but not for longer than a launch may take.
func TestRuntime_FindWorker_Waits(t *testing.T) {
	t.Run("session shows up late", func(t *testing.T) {
		r, runner := newTestRuntime(t)
		runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte("[]")}, nil).Twice()
		runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(sessionRow(r.dir))}, nil).Once()

		ref, ok, err := r.FindWorker(t.Context(), findCmd())

		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "aaaa0001", ref.ID)
	})

	t.Run("an old crash costs one look", func(t *testing.T) {
		r, runner := newTestRuntime(t)
		runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte("[]")}, nil).Once()

		cmd := findCmd()
		cmd.RequestedAt = cmd.RequestedAt.Add(-startTimeout)

		_, ok, err := r.FindWorker(t.Context(), cmd)

		require.NoError(t, err)
		assert.False(t, ok)
	})

	t.Run("a time in the future does not prolong it", func(t *testing.T) {
		r, runner := newTestRuntime(t)
		runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte("[]")}, nil).Times(12)

		cmd := findCmd()
		cmd.RequestedAt = cmd.RequestedAt.Add(24 * time.Hour)

		_, ok, err := r.FindWorker(t.Context(), cmd)

		require.NoError(t, err)
		assert.False(t, ok)
	})

	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		r, runner := newTestRuntime(t)
		r.sessionPoll = time.Minute
		runner.EXPECT().Run(mock.Anything, r.dir, listArgs).
			RunAndReturn(func(context.Context, string, ...string) (Output, error) {
				cancel()

				return Output{Stdout: []byte("[]")}, nil
			}).Once()

		_, _, err := r.FindWorker(ctx, findCmd())

		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestRuntime_FindWorker(t *testing.T) {
	tests := []struct {
		name string
		row  string // a row with %DIR% for the checkout
		want bool
	}{
		{
			name: "in the worktree", want: true,
			row: `"name":"r-7","kind":"background","cwd":"%DIR%/.claude/worktrees/issue-7","startedAt":1797428623562`,
		},
		{name: "stopped, listed in the checkout", want: true, row: `"name":"r-7","kind":"background","cwd":"%DIR%","startedAt":1797428623562`},
		{name: "within the slack", want: true, row: `"name":"r-7","kind":"background","cwd":"%DIR%","startedAt":1797428622562`},
		{name: "older", row: `"name":"r-7","kind":"background","cwd":"%DIR%","startedAt":1797428622561`},
		{name: "other name", row: `"name":"r-8","kind":"background","cwd":"%DIR%","startedAt":1797428623562`},
		{name: "other checkout", row: `"name":"r-7","kind":"background","cwd":"/elsewhere","startedAt":1797428623562`},
		{name: "interactive", row: `"name":"r-7","kind":"interactive","cwd":"%DIR%","startedAt":1797428623562`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)

			// The checkout is given through a symlink, while claude reports real paths.
			link := filepath.Join(t.TempDir(), "link")
			require.NoError(t, os.Symlink(r.dir, link))

			row := `{"id":"aaaa0001","sessionId":"full",` + replaceDir(tt.row, resolvePath(r.dir)) + `}`
			r.dir = link

			runner.EXPECT().Run(mock.Anything, link, listArgs).Return(Output{Stdout: []byte("[" + row + "]")}, nil)

			cmd := findCmd()

			ref, ok, err := r.FindWorker(t.Context(), cmd)

			require.NoError(t, err)
			assert.Equal(t, tt.want, ok)

			if tt.want {
				assert.Equal(t, core.WorkerRef{ID: "aaaa0001", SessionID: "full"}, ref)
			}
		})
	}

	t.Run("newest wins", func(t *testing.T) {
		r, runner := newTestRuntime(t)
		row := func(id, at string) string {
			return `{"id":"` + id + `","name":"r-7","kind":"background","cwd":"` + r.dir + `","startedAt":` + at + `}`
		}

		runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(
			"[" + row("a", "1797428623563") + "," + row("b", "1797428623565") + "," + row("c", "1797428623564") + "]")}, nil)

		cmd := findCmd()

		ref, ok, err := r.FindWorker(t.Context(), cmd)

		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "b", ref.ID)
	})
}
