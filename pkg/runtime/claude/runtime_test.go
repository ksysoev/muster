package claude

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// startedMilli is the startedAt of the working fixture.
const startedMilli = 1797428623562

// newTestRuntime returns a Runtime on fresh directories, with the runner it calls.
func newTestRuntime(t *testing.T) (*Runtime, *MockRunner) {
	t.Helper()

	runner := NewMockRunner(t)
	r := New(runner, t.TempDir(), t.TempDir())
	r.managedSettings = ""
	r.worktreeWait, r.worktreePoll = 50*time.Millisecond, time.Millisecond
	r.now = func() time.Time { return time.UnixMilli(startedMilli) }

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
	const note = "You are a worker in a muster run. muster watches this session and tells the user when you need them. " +
		"When you need input from the user, don't use the AskUserQuestion tool: write the question as your final message, " +
		"starting with the line QUESTION: (then what you need decided, the options, your recommendation first), " +
		"and end your turn. The answer arrives as a new message; take it as the user's answer and continue. " +
		"Permission prompts are handled by the user as usual. " +
		"Keep your /implement-issue notes (NOTES) in $CLAUDE_JOB_DIR/tmp/implement-issue/7" +
		", written as its absolute path: muster reads brief.md, plan.md, log.md and result.md there."

	rounds := 3

	tests := []struct {
		rounds *int
		name   string
		prompt string
	}{
		{name: "rounds chosen by the worker", prompt: "/implement-issue https://github.com/o/r/issues/7"},
		{name: "rounds given", rounds: &rounds, prompt: "/implement-issue https://github.com/o/r/issues/7 3"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)

			// The exact list: no --bare, which would ignore the subscription login, and no other flag.
			runner.EXPECT().Run(mock.Anything, r.dir, []string{
				"--bg", "--worktree", "issue-7", "--name", "r-7", "--permission-mode", "acceptEdits",
				"--append-system-prompt", note, tt.prompt,
			}).Return(Output{Stdout: []byte("worktree made\nbackgrounded · aaaa0007 · r-7\n")}, nil).Once()

			ref, err := r.StartWorker(t.Context(), startCmd(tt.rounds))

			require.NoError(t, err)
			assert.Equal(t, core.WorkerRef{ID: "aaaa0007"}, ref)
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
				runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(list)}, nil).Once()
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

// A muster that was killed during a start can leave a claude behind that has made the worktree and not the session yet.
func TestRuntime_StartWorker_RecoverWithWorktree(t *testing.T) {
	setup := func(t *testing.T) (*Runtime, *MockRunner, core.StartWorker) {
		t.Helper()

		r, runner := newTestRuntime(t)
		require.NoError(t, os.MkdirAll(r.worktreePath("issue-7"), 0o750))

		cmd := startCmd(nil)
		cmd.Recover, cmd.RequestedAt = true, time.UnixMilli(startedMilli)

		return r, runner, cmd
	}

	t.Run("session shows up late", func(t *testing.T) {
		r, runner, cmd := setup(t)
		row := `[{"id":"aaaa0001","name":"r-7","kind":"background","cwd":"` + r.dir + `","startedAt":` + strconv.Itoa(startedMilli) + `}]`

		runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte("[]")}, nil).Twice()
		runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(row)}, nil).Once()

		r.worktreeWait = time.Minute

		ref, err := r.StartWorker(t.Context(), cmd)

		require.NoError(t, err)
		assert.Equal(t, "aaaa0001", ref.ID)
	})

	t.Run("no session", func(t *testing.T) {
		r, runner, cmd := setup(t)
		runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte("[]")}, nil)

		_, err := r.StartWorker(t.Context(), cmd)

		var exists *core.WorktreeExistsError

		require.ErrorAs(t, err, &exists)
	})

	t.Run("sessions cannot be listed", func(t *testing.T) {
		r, runner, cmd := setup(t)
		runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{}, errors.New("no daemon")).Once()

		_, err := r.StartWorker(t.Context(), cmd)

		require.ErrorIs(t, err, core.ErrStartUnknown)
		assert.ErrorContains(t, err, "no daemon")
	})
}

func TestRuntime_FindWorker(t *testing.T) {
	requested := time.UnixMilli(startedMilli)

	tests := []struct {
		name string
		row  string // a row with %DIR% for the checkout
		want bool
	}{
		{name: "in the worktree", want: true, row: `"name":"r-7","kind":"background","cwd":"%DIR%/.claude/worktrees/issue-7","startedAt":1797428623562`},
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

			cmd := startCmd(nil)
			cmd.RequestedAt = requested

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

		cmd := startCmd(nil)
		cmd.RequestedAt = requested

		ref, ok, err := r.FindWorker(t.Context(), cmd)

		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "b", ref.ID)
	})
}
