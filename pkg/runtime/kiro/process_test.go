package kiro

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestProcesses_kiro(t *testing.T) {
	const (
		dir      = "/work/repo/.git/muster/kiro/issue-7"
		worktree = "/work/repo/.muster/worktrees/issue-7"
	)

	tests := []struct {
		cwd     map[int]string
		name    string
		ps      string
		job     job
		wantPID int
		want    bool
	}{
		{
			name: "the recorded pid", job: job{PID: 41},
			ps:      "  41 /usr/bin/kiro-cli chat --no-interactive Keep your notes in " + dir + "/implement-issue/7\n",
			wantPID: 41, want: true,
		},
		{name: "the recorded pid reused", ps: "41 /usr/bin/vim notes.txt\n", job: job{PID: 41}},
		{
			name: "the recorded pid reused by another kiro-cli", job: job{PID: 41, SessionID: "sess_1"},
			ps: "41 kiro-cli chat --resume-id sess_2\n",
		},
		{
			name: "the job directory in the prompt", job: job{},
			ps:      "52 kiro-cli chat --no-interactive /implement-issue url\\012\\012Keep your notes in " + dir + "/implement-issue/7, written\n",
			wantPID: 52, want: true,
		},
		{
			name: "the job directory on a continued line", job: job{},
			ps:      "52 kiro-cli chat --no-interactive /implement-issue url\n\nKeep your notes in " + dir + "/implement-issue/7,\n9 sh\n",
			wantPID: 52, want: true,
		},
		{name: "another job directory", ps: "52 kiro-cli chat Keep your notes in " + dir + "0/implement-issue/70\n", job: job{}},
		{name: "the job directory without kiro-cli", ps: "53 cat " + dir + "/stream.jsonl\n", job: job{}},
		{name: "the session resumed", ps: "60 kiro-cli chat --resume-id sess_1\n", job: job{SessionID: "sess_1"}, wantPID: 60, want: true},
		{name: "the session resumed with =", ps: "60 kiro-cli chat --resume-id=sess_1 --trust-all-tools\n", job: job{SessionID: "sess_1"}, wantPID: 60, want: true},
		{name: "another session resumed", ps: "60 kiro-cli chat --resume-id sess_10\n", job: job{SessionID: "sess_1"}},
		{name: "nothing", ps: "", job: job{PID: 41, SessionID: "sess_1"}},
		{
			name: "plain --resume in the worktree", ps: "70 kiro-cli chat --resume\n", cwd: map[int]string{70: worktree},
			job: job{SessionID: "sess_1", WorktreePath: worktree}, wantPID: 70, want: true,
		},
		{
			name: "--resume-picker in a directory of the worktree", ps: "70 kiro-cli chat --resume-picker\n",
			cwd: map[int]string{70: worktree + "/pkg"}, job: job{WorktreePath: worktree}, wantPID: 70, want: true,
		},
		{
			name: "kiro-cli in another worktree", ps: "70 kiro-cli chat --resume\n", cwd: map[int]string{70: worktree + "0"},
			job: job{WorktreePath: worktree},
		},
		{
			name: "another program in the worktree", ps: "70 vim notes.txt\n", cwd: map[int]string{70: worktree},
			job: job{WorktreePath: worktree},
		},
		{
			name: "kiro-cli run by sh in the worktree", ps: "70 /bin/sh /usr/local/bin/kiro-cli chat --resume\n",
			cwd: map[int]string{70: worktree}, job: job{WorktreePath: worktree}, wantPID: 70, want: true,
		},
		{
			name: "a file of kiro-cli opened in the worktree", ps: "70 less kiro-cli-notes.txt\n71 vim docs/kiro-cli.md\n",
			cwd: map[int]string{70: worktree, 71: worktree}, job: job{WorktreePath: worktree},
		},
		{
			name: "the working directory unknown", ps: "70 kiro-cli chat --resume\n", job: job{WorktreePath: worktree},
		},
		{
			name: "a job without its worktree path", ps: "70 kiro-cli chat --resume\n", cwd: map[int]string{70: "/"},
			job: job{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ps := parseProcesses(tt.ps)
			for i := range ps.list {
				ps.list[i].cwd = tt.cwd[ps.list[i].pid]
			}

			pid, ok := ps.kiro(dir, tt.job.WorktreePath, &tt.job)

			assert.Equal(t, tt.want, ok)
			assert.Equal(t, tt.wantPID, pid)
		})
	}
}

func TestIsKiro(t *testing.T) {
	tests := []struct {
		command string
		want    bool
	}{
		{command: "kiro-cli chat --resume", want: true},
		{command: "/usr/local/bin/kiro-cli chat", want: true},
		{command: "/bin/sh /tmp/bin/kiro-cli chat", want: true},
		{command: "less kiro-cli.log"},
		{command: "grep kiro-cli notes.md"},
		{command: "zsh -c kiro-cli chat"},
		{command: ""},
	}

	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			assert.Equal(t, tt.want, isKiro(tt.command))
		})
	}
}

func TestProcesses_unknownCwd(t *testing.T) {
	self := os.Getpid()

	tests := []struct {
		name    string
		list    []process
		wantPID int
		want    bool
	}{
		{name: "known", list: []process{{pid: self, command: "kiro-cli chat", cwd: "/tmp"}}},
		{name: "not kiro-cli", list: []process{{pid: self, command: "vim"}}},
		{name: "gone", list: []process{{pid: 1 << 30, command: "kiro-cli chat"}}},
		{name: "unknown", list: []process{{pid: self, command: "kiro-cli chat"}}, wantPID: self, want: true},
	}

	if os.Getuid() != 0 {
		// The pid 1 is root's, as another user's process is.
		tests = append(tests, struct {
			name    string
			list    []process
			wantPID int
			want    bool
		}{name: "of another user", list: []process{{pid: 1, command: "kiro-cli chat"}}})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pid, ok := processes{list: tt.list, listed: true}.unknownCwd()

			assert.Equal(t, tt.want, ok)
			assert.Equal(t, tt.wantPID, pid)
		})
	}
}

func TestParseCwds(t *testing.T) {
	tests := []struct {
		want map[int]string
		name string
		out  string
	}{
		{name: "nothing", out: "", want: map[int]string{}},
		{
			name: "two processes", out: "p41\nfcwd\nn/work/repo/.muster/worktrees/issue-7\np52\nfcwd\nn/tmp/a b\n",
			want: map[int]string{41: "/work/repo/.muster/worktrees/issue-7", 52: "/tmp/a b"},
		},
		{name: "a name before any process", out: "n/tmp\np41\n", want: map[int]string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, parseCwds(tt.out))
		})
	}
}

// runFake runs the fake kiro-cli with args in dir until the test ends, and returns its process id.
func (tr *testRepo) runFake(t *testing.T, dir string, args ...string) int {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), tr.fake, args...) //nolint:gosec // G204: the fake kiro-cli of the test
	cmd.Dir = dir

	cmd.Env = append(os.Environ(), "FAKE_SLEEP=30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, cmd.Start())
	killAtEnd(t, cmd.Process.Pid)

	go func() { _ = cmd.Wait() }()

	return cmd.Process.Pid
}

// A worker without its pid in the job is found by its job directory, which the prompt of its kiro-cli names.
func TestRuntime_ObserveWorkers_PIDNotRecorded(t *testing.T) {
	tr := newTestRepo(t)
	dir := tr.r.jobDir("issue-7")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, writeJob(dir, &job{Issue: 7, Worktree: "issue-7", SessionID: "sess_1"}))
	writeFile(t, readOr(fixture(t, "working")), dir, streamFile)
	tr.runFake(t, tr.dir, "chat", "--no-interactive", "Keep your notes in "+filepath.Join(dir, "implement-issue", "7")+".")

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker("sess_1", time.Now())})

	require.NoError(t, err)
	require.Len(t, obs, 1)
	assert.Equal(t, core.WorkerWorking, obs[0].Observed.State)
}

// A session that the user resumed with the attach hint counts as the worker running: it is working, its notes are not
// kept and it is not removed.
func TestRuntime_ResumedSession(t *testing.T) {
	tr := newTestRepo(t)
	tr.r.endWait = 100 * time.Millisecond
	ref := tr.start(t, "done", "0")
	tr.awaitExit(t)
	writeFile(t, "x", tr.r.JobNotes("issue-7", 7), "log.md")

	pid := tr.runFake(t, tr.r.worktreePath("issue-7"), "chat", "--resume-id", ref.ID)

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker(ref.ID, time.Now().Add(-time.Minute))})
	require.NoError(t, err)
	require.Len(t, obs, 1)
	assert.Equal(t, core.WorkerWorking, obs[0].Observed.State, "observed working")

	_, err = tr.r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: ref.ID, RequestedAt: time.Now().Add(-time.Minute)})
	require.ErrorIs(t, err, ErrStillWorking)
	assert.NoDirExists(t, filepath.Join(tr.gitDir, "implement-issue", "7"), "nothing is copied")

	err = tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})
	require.ErrorIs(t, err, ErrStillRunning)
	assert.ErrorContains(t, err, "(pid "+strconv.Itoa(pid)+")")
	assert.DirExists(t, tr.r.worktreePath("issue-7"))
	assert.DirExists(t, tr.r.jobDir("issue-7"))
}

// A session that the user opened in the worktree with plain --resume names neither the session nor the job directory:
// it counts as the worker running by its working directory.
func TestRuntime_ResumedInWorktree(t *testing.T) {
	tr := newTestRepo(t)
	tr.r.endWait = 100 * time.Millisecond
	ref := tr.start(t, "done", "0")
	tr.awaitExit(t)

	pid := tr.runFake(t, tr.r.worktreePath("issue-7"), "chat", "--resume")

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker(ref.ID, time.Now().Add(-time.Minute))})
	require.NoError(t, err)
	require.Len(t, obs, 1)
	assert.Equal(t, core.WorkerWorking, obs[0].Observed.State, "observed working")

	_, err = tr.r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: ref.ID, RequestedAt: time.Now().Add(-time.Minute)})
	require.ErrorIs(t, err, ErrStillWorking)

	err = tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})
	require.ErrorIs(t, err, ErrStillRunning)
	assert.ErrorContains(t, err, "(pid "+strconv.Itoa(pid)+")")
	assert.DirExists(t, tr.r.worktreePath("issue-7"))

	// The worktree is known by the job directory, also when job.json does not name it.
	writeFile(t, "{}", tr.r.jobDir("issue-7"), jobFile)

	err = tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})
	require.ErrorIs(t, err, ErrStillRunning)
	assert.DirExists(t, tr.r.worktreePath("issue-7"))
}
