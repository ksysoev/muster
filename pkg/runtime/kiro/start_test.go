package kiro

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

func TestRuntime_StartWorker(t *testing.T) {
	tests := []struct {
		rounds     *int
		skill      workfiles.Skill
		name       string
		wantFlag   string
		wantPrompt string
		wantURL    string
		trust      []string
	}{
		{
			name: "installed skill", skill: workfiles.Skill{Name: "my-skill"}, rounds: new(2), wantFlag: "--trust-all-tools",
			wantPrompt: "/my-skill https://github.com/o/repo/issues/7 2\n\n",
		},
		{name: "trusts all tools", wantFlag: "--trust-all-tools", wantURL: "https://github.com/o/repo/issues/7. Follow "},
		{
			name: "trusts the tools of the setting", trust: []string{"read", "shell"}, rounds: new(2),
			wantFlag: "--trust-tools=read,shell", wantURL: "https://github.com/o/repo/issues/7. Review rounds: 2. Follow ",
		},
		{
			name: "trusts no tools", trust: []string{}, wantFlag: "--trust-tools=",
			wantURL: "https://github.com/o/repo/issues/7. Follow ",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			tr.r.opts = Options{Skill: tt.skill, TrustTools: tt.trust}

			if tt.wantPrompt == "" {
				tr.r.opts.Skill.File = "/state/implement-1/SKILL.md"
				tt.wantPrompt = "Read the file `/state/implement-1/SKILL.md` and follow it "
			}

			log := filepath.Join(t.TempDir(), "args")
			t.Setenv("FAKE_LOG", log)
			t.Setenv("FAKE_STREAM", fixture(t, "done"))

			cmd := startCmd()
			cmd.Rounds = tt.rounds
			before := time.Now()

			ref, err := tr.r.StartWorker(t.Context(), cmd)

			require.NoError(t, err)
			assert.Equal(t, core.WorkerRef{
				ID: "sess_aaaa0001-0000-4000-8000-000000000001", SessionID: "sess_aaaa0001-0000-4000-8000-000000000001",
			}, ref)

			jobDir := filepath.Join(tr.gitDir, "muster", "kiro", "issue-7")
			j, err := readJob(jobDir)
			require.NoError(t, err)
			killAtEnd(t, j.PID)

			worktree := filepath.Join(tr.dir, ".muster", "worktrees", "issue-7")

			assert.Equal(t, ref.ID, j.SessionID)
			assert.Equal(t, 7, j.Issue)
			assert.Equal(t, "issue-7", j.Worktree)
			assert.Equal(t, worktree, j.WorktreePath)
			assert.Positive(t, j.PID)
			assert.Equal(t, tt.wantFlag, j.TrustFlag, "a resumed run trusts the same tools")
			assert.False(t, j.RequestedAt.Before(before.Add(-time.Second)))
			assert.False(t, j.StartedAt.Before(j.RequestedAt))

			// The worktree is detached at the default branch of origin.
			assert.Equal(t, gitIn(t, tr.dir, "rev-parse", "origin/main"), gitIn(t, worktree, "rev-parse", "HEAD"))
			assert.Empty(t, gitIn(t, worktree, "branch", "--show-current"))

			tr.awaitExit(t)

			args, err := os.ReadFile(log)
			require.NoError(t, err)

			lines := strings.SplitN(string(args), "\n", 8)
			require.Len(t, lines, 8)
			assert.Equal(t, []string{
				worktree, "chat", "--no-interactive", "--agent-engine=v3", "--output-format", "stream-json", tt.wantFlag,
			}, lines[:7])
			assert.True(t, strings.HasPrefix(lines[7], tt.wantPrompt), lines[7])
			assert.Contains(t, lines[7], tt.wantURL)
			assert.Contains(t, lines[7], "\n\n"+workfiles.Contract(filepath.Join(jobDir, "implement-issue", "7"))+"\n\nKiro: ")
			assert.DirExists(t, filepath.Join(jobDir, "implement-issue", "7"))
		})
	}
}

func TestRuntime_StartWorker_ExcludesWorktreesOnce(t *testing.T) {
	tr := newTestRepo(t)
	exclude := filepath.Join(tr.gitDir, "info", "exclude")
	writeFile(t, "# git ls-files --others --exclude-from=.git/info/exclude\n*.tmp", exclude)

	tr.start(t, "done", "0")
	tr.awaitExit(t)

	cmd := startCmd()
	cmd.Issue, cmd.Worktree = 8, "issue-8"

	t.Setenv("FAKE_STREAM", fixture(t, "question"))

	_, err := tr.r.StartWorker(t.Context(), cmd)
	require.NoError(t, err)

	j, err := readJob(tr.r.jobDir("issue-8"))
	require.NoError(t, err)
	killAtEnd(t, j.PID)

	data, err := os.ReadFile(exclude)
	require.NoError(t, err)
	assert.Equal(t, "# git ls-files --others --exclude-from=.git/info/exclude\n*.tmp\n.muster/\n", string(data))
	assert.Empty(t, gitIn(t, tr.dir, "status", "--porcelain"), "the worktrees are not in the checkout's status")
}

func TestRuntime_StartWorker_WorktreeExists(t *testing.T) {
	tr := newTestRepo(t)
	path := filepath.Join(tr.dir, ".muster", "worktrees", "issue-7")
	writeFile(t, "mine", path, "work.txt")

	_, err := tr.r.StartWorker(t.Context(), startCmd())

	var exists *core.WorktreeExistsError

	require.ErrorAs(t, err, &exists)
	assert.Equal(t, path, exists.Path)
	assert.FileExists(t, filepath.Join(path, "work.txt"))
	assert.NoDirExists(t, filepath.Join(tr.gitDir, "muster"), "nothing is made")
}

func TestRuntime_StartWorker_JobLeft(t *testing.T) {
	tr := newTestRepo(t)
	writeFile(t, "{}", tr.r.jobDir("issue-7"), jobFile)

	_, err := tr.r.StartWorker(t.Context(), startCmd())

	require.ErrorIs(t, err, ErrJobLeft)
	require.ErrorContains(t, err, "remove "+tr.r.jobDir("issue-7"))

	// Like a worktree that is left, it concerns this issue only and does not end the run.
	var exists *core.WorktreeExistsError

	require.ErrorAs(t, err, &exists)
	assert.Equal(t, tr.r.jobDir("issue-7"), exists.Path)
	require.NotErrorIs(t, err, core.ErrStartUnknown)
	assert.NoDirExists(t, tr.r.worktreePath("issue-7"))
}

func TestRuntime_StartWorker_ExitsWithoutSession(t *testing.T) {
	tr := newTestRepo(t)
	t.Setenv("FAKE_STDERR", "error: something\tbroke")
	t.Setenv("FAKE_EXIT", "1")

	_, err := tr.r.StartWorker(t.Context(), startCmd())

	require.Error(t, err)
	require.NotErrorIs(t, err, core.ErrStartUnknown)
	require.EqualError(t, err, "kiro-cli exited before it started a session: error: something broke")
	assert.NoDirExists(t, tr.r.worktreePath("issue-7"), "the worktree is removed")
	assert.NoDirExists(t, tr.r.jobDir("issue-7"), "the job directory is removed")
	assert.NotContains(t, gitIn(t, tr.dir, "worktree", "list"), "issue-7")
}

// A kiro-cli that cannot run the engine is named as the reason, with what to do, and nothing of the start is left.
func TestRuntime_StartWorker_NoEngine(t *testing.T) {
	tests := []struct {
		want     error
		name     string
		stderr   string
		says     string
		stream   []string
		noEngine bool
	}{
		{
			name: "it does not know the option", noEngine: true, want: ErrNoEngine,
			says: "update Kiro CLI with kiro-cli update (error: unexpected argument '--agent-engine' found)",
		},
		{
			name: "it does not know the engine", want: ErrNoEngine,
			stderr: "error: invalid value 'v3' for '--agent-engine <ENGINE>'\n  [possible values: v1, v2]\n\nFor more information, try '--help'.",
			says:   "(error: invalid value 'v3' for '--agent-engine <ENGINE>')",
		},
		{
			name: "it cannot start the engine", want: ErrEngineFailed,
			stream: []string{`{"type":"runError","data":{"sessionId":null,"stage":"launch","message":"failed to spawn the v3 engine: node"}}`},
			stderr: "error: failed to spawn the v3 engine: node",
			says:   "update or reinstall Kiro CLI (failed to spawn the v3 engine: node)",
		},
		{
			name: "the engine ends at once", want: ErrEngineFailed,
			stream: []string{
				`{"type":"runStarted","data":{"engine":"v3"}}`,
				`{"type":"runError","data":{"sessionId":null,"stage":"init","message":"server shut down unexpectedly"}}`,
			},
			stderr: "Node.js v22.23.4\nerror: ACP initialize failed",
			says:   "update or reinstall Kiro CLI (server shut down unexpectedly)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			t.Setenv("FAKE_STREAM", streamFor(t, tt.stream...))
			t.Setenv("FAKE_STDERR", tt.stderr)
			t.Setenv("FAKE_EXIT", "1")

			if tt.noEngine {
				t.Setenv("FAKE_NO_ENGINE", "1")
			}

			_, err := tr.r.StartWorker(t.Context(), startCmd())

			require.ErrorIs(t, err, tt.want)
			require.ErrorContains(t, err, tt.says)
			require.NotErrorIs(t, err, core.ErrStartUnknown)
			assert.NoDirExists(t, tr.r.worktreePath("issue-7"), "the worktree is removed")
			assert.NoDirExists(t, tr.r.jobDir("issue-7"), "the job directory is removed")
		})
	}
}

func TestRuntime_StartWorker_NoDefaultBranch(t *testing.T) {
	tr := newTestRepo(t)
	gitIn(t, tr.dir, "remote", "set-head", "origin", "--delete")

	_, err := tr.r.StartWorker(t.Context(), startCmd())

	require.ErrorContains(t, err, "run git remote set-head origin --auto")
	require.NotErrorIs(t, err, core.ErrStartUnknown)
	assert.NoDirExists(t, tr.r.jobDir("issue-7"))
}

// A git worktree add that fails leaves no directory and no worktree behind.
func TestRuntime_StartWorker_WorktreeAddFails(t *testing.T) {
	tr := newTestRepo(t)
	hook := filepath.Join(tr.gitDir, "hooks", "post-checkout")
	writeFile(t, "#!/bin/sh\necho checkout refused >&2\nexit 1\n", hook)
	require.NoError(t, os.Chmod(hook, 0o700))

	_, err := tr.r.StartWorker(t.Context(), startCmd())

	require.ErrorContains(t, err, "failed to make the worktree")
	require.NotErrorIs(t, err, core.ErrStartUnknown)
	assert.NoDirExists(t, tr.r.worktreePath("issue-7"), "the directory is removed")
	assert.NotContains(t, gitIn(t, tr.dir, "worktree", "list", "--porcelain"), "issue-7", "the worktree is pruned")
	assert.NoDirExists(t, tr.r.jobDir("issue-7"))
}

func TestRuntime_StartWorker_NotInstalled(t *testing.T) {
	tr := newTestRepo(t)
	tr.r.runner = tr.runner("muster-test-no-such-kiro-cli")

	_, err := tr.r.StartWorker(t.Context(), startCmd())

	require.ErrorIs(t, err, ErrNotFound)
	assert.NoDirExists(t, tr.r.worktreePath("issue-7"))
	assert.NoDirExists(t, tr.r.jobDir("issue-7"))
}

func TestRuntime_StartWorker_NoSessionInTime(t *testing.T) {
	tr := newTestRepo(t)
	tr.r.startWait = 200 * time.Millisecond

	t.Setenv("FAKE_SLEEP", "30")

	_, err := tr.r.StartWorker(t.Context(), startCmd())

	require.ErrorIs(t, err, core.ErrStartUnknown)

	j, err := readJob(tr.r.jobDir("issue-7"))
	require.NoError(t, err)
	killAtEnd(t, j.PID)
	assert.True(t, processExists(j.PID), "the worker is left running")
	assert.DirExists(t, tr.r.worktreePath("issue-7"))
}

func TestRuntime_StartWorker_Canceled(t *testing.T) {
	tr := newTestRepo(t)
	t.Setenv("FAKE_SLEEP", "30")

	ctx, cancel := context.WithCancel(t.Context())

	go func() {
		for !strings.Contains(readOr(filepath.Join(tr.r.jobDir("issue-7"), jobFile)), `"pid"`) {
			time.Sleep(5 * time.Millisecond)
		}

		cancel()
	}()

	_, err := tr.r.StartWorker(ctx, startCmd())

	require.ErrorIs(t, err, core.ErrStartUnknown)

	j, err := readJob(tr.r.jobDir("issue-7"))
	require.NoError(t, err)
	killAtEnd(t, j.PID)
	assert.True(t, processExists(j.PID), "Ctrl-C of muster leaves the worker running")

	// The session id shows up later: the start that was cut short is found again.
	writeFile(t, `{"type":"sandboxStatus","data":{"sessionId":"sess_late"}}`+"\n", tr.r.jobDir("issue-7"), streamFile)

	ref, ok, err := tr.r.FindWorker(t.Context(), core.FindWorker{Issue: 7, Name: "repo-7", Worktree: "issue-7", RequestedAt: j.RequestedAt})
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, core.WorkerRef{ID: "sess_late", SessionID: "sess_late"}, ref)
}

// What a failed start left is removed also when Ctrl-C is what made it fail.
func TestRuntime_undo_Canceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	tests := []struct {
		undo func(r *Runtime, path, jobDir string) error
		name string
	}{
		{name: "start", undo: func(r *Runtime, path, jobDir string) error { return r.undoStart(ctx, path, jobDir) }},
		{name: "worktree", undo: func(r *Runtime, path, _ string) error { return r.undoWorktree(ctx, path) }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			path := tr.r.worktreePath("issue-7")
			require.NoError(t, tr.r.makeWorktree(t.Context(), path))

			require.NoError(t, tt.undo(tr.r, path, tr.r.jobDir("issue-7")))
			assert.NoDirExists(t, path)

			list, err := tr.r.git(t.Context(), tr.r.dir, "worktree", "list")
			require.NoError(t, err)
			assert.NotContains(t, list, "issue-7")
		})
	}
}

// readOr returns the content of the file at path, or "" when it cannot be read.
func readOr(path string) string {
	data, _ := os.ReadFile(path)

	return string(data)
}

// A kiro-cli that has just started may be in an exec, when ps cannot read its arguments: it still counts as running, and
// its worktree and job directory are not removed.
func TestRuntime_StartWorker_ArgumentsNotRead(t *testing.T) {
	tr := newTestRepo(t)
	tr.r.startWait = 200 * time.Millisecond
	tr.r.runner = unreadPS{Runner: tr.r.runner}

	t.Setenv("FAKE_SLEEP", "30")

	_, err := tr.r.StartWorker(t.Context(), startCmd())

	j, jobErr := readJob(tr.r.jobDir("issue-7"))
	require.NoError(t, jobErr, "the job directory is left")
	killAtEnd(t, j.PID)

	require.ErrorIs(t, err, core.ErrStartUnknown)
	assert.True(t, processExists(j.PID), "the worker is left running")
	assert.DirExists(t, tr.r.worktreePath("issue-7"))
}

func TestRuntime_FindWorker(t *testing.T) {
	requested := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	stream := `{"type":"runStarted","data":{}}` + "\n" + `{"type":"sandboxStatus","data":{"sessionId":"sess_1"}}` + "\n"

	tests := []struct {
		job     *job
		name    string
		stream  string
		wantID  string
		wantOK  bool
		running bool
	}{
		{name: "no job"},
		{name: "session in the job", job: &job{RequestedAt: requested, SessionID: "sess_1", PID: 1 << 30}, wantOK: true, wantID: "sess_1"},
		{name: "session in the stream", job: &job{RequestedAt: requested, PID: 1 << 30}, stream: stream, wantOK: true, wantID: "sess_1"},
		{name: "an earlier worker's", job: &job{RequestedAt: requested.Add(-time.Hour), SessionID: "sess_0"}},
		{name: "exited without a session", job: &job{RequestedAt: requested, PID: 1 << 30}, stream: `{"type":"runStarted","data":{}}` + "\n"},
		{name: "never started, given up", job: &job{RequestedAt: requested}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			tr.r.startWait = 50 * time.Millisecond

			if tt.job != nil {
				require.NoError(t, os.MkdirAll(tr.r.jobDir("issue-7"), 0o750))
				require.NoError(t, writeJob(tr.r.jobDir("issue-7"), tt.job))
			}

			if tt.stream != "" {
				writeFile(t, tt.stream, tr.r.jobDir("issue-7"), streamFile)
			}

			ref, ok, err := tr.r.FindWorker(t.Context(), core.FindWorker{Issue: 7, Name: "repo-7", Worktree: "issue-7", RequestedAt: requested})

			require.NoError(t, err)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantID, ref.ID)

			if tt.wantOK {
				j, err := readJob(tr.r.jobDir("issue-7"))
				require.NoError(t, err)
				assert.Equal(t, tt.wantID, j.SessionID, "the session id is recorded")
			}
		})
	}
}

// A process that got the id of a kiro-cli that is gone is not taken for it: the worker is not found, without a wait.
func TestRuntime_FindWorker_PIDReused(t *testing.T) {
	tr := newTestRepo(t)
	requested := time.Now()
	dir := tr.r.jobDir("issue-7")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, writeJob(dir, &job{RequestedAt: requested, Worktree: "issue-7", Issue: 7, PID: os.Getpid()}))
	writeFile(t, `{"type":"runStarted","data":{}}`+"\n", dir, streamFile)

	_, ok, err := tr.r.FindWorker(t.Context(), core.FindWorker{Issue: 7, Worktree: "issue-7", RequestedAt: requested})

	require.NoError(t, err)
	assert.False(t, ok)
}

func TestRuntime_FindWorker_RunsWithoutSession(t *testing.T) {
	tr := newTestRepo(t)
	tr.r.startWait = 200 * time.Millisecond

	t.Setenv("FAKE_SLEEP", "30")

	_, err := tr.r.StartWorker(t.Context(), startCmd())
	require.ErrorIs(t, err, core.ErrStartUnknown)

	j, err := readJob(tr.r.jobDir("issue-7"))
	require.NoError(t, err)
	killAtEnd(t, j.PID)

	_, ok, err := tr.r.FindWorker(t.Context(), core.FindWorker{Issue: 7, Worktree: "issue-7", RequestedAt: j.RequestedAt})

	require.ErrorContains(t, err, "runs without a session id")
	assert.False(t, ok)
}
