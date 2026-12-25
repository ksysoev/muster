package kiro

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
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
		{
			name: "the session resumed with =", ps: "60 kiro-cli chat --resume-id=sess_1 --trust-all-tools\n",
			job: job{SessionID: "sess_1"}, wantPID: 60, want: true,
		},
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

func TestArgsUnread(t *testing.T) {
	tests := []struct {
		command string
		goos    string
		want    bool
	}{
		{command: "(sh)", goos: "darwin", want: true},
		{command: "(Some Program)", goos: "darwin", want: true},
		{command: "[sh]", goos: "linux", want: true},
		{command: "(sd-pam)", goos: "linux"},
		{command: "<defunct>", goos: "darwin"},
		{command: "[sh] <defunct>", goos: "linux"},
		{command: "sh", goos: "darwin"},
		{command: "/bin/sh -c (true)", goos: "darwin"},
		{command: "", goos: "linux"},
	}

	for _, tt := range tests {
		t.Run(tt.goos+" "+tt.command, func(t *testing.T) {
			assert.Equal(t, tt.want, argsUnread(tt.command, tt.goos))
		})
	}
}

func TestProcesses_unread(t *testing.T) {
	self := os.Getpid()

	tests := []struct {
		name string
		list []process
		pid  int
		want bool
	}{
		{name: "not read", list: []process{{pid: self, command: "[sh]"}}, pid: self, want: true},
		{name: "read", list: []process{{pid: self, command: "vim notes.txt"}}, pid: self},
		{name: "of another process", list: []process{{pid: self, command: "[sh]"}}, pid: 1 << 30},
		{name: "no pid recorded", list: []process{{pid: self, command: "[sh]"}}},
		{name: "gone meanwhile", list: []process{{pid: 1 << 30, command: "[sh]"}}, pid: 1 << 30},
		{name: "exited, not waited for", list: []process{{pid: self, command: "[sh] <defunct>"}}, pid: self},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, processes{list: tt.list, listed: true}.unread(tt.pid))
		})
	}
}

// A recorded process id may be that of another process long after the start: a worker that ended does not count as
// working because the arguments of the process with its id cannot be read.
func TestRuntime_ObserveWorkers_PIDReusedArgumentsNotRead(t *testing.T) {
	tr := newTestRepo(t)
	tr.askingWorker(t)

	dir := tr.r.jobDir("issue-7")
	j, err := readJob(dir)
	require.NoError(t, err)

	j.PID = tr.runFake(t, tr.dir, "chat")
	require.NoError(t, writeJob(dir, &j))

	tr.r.runner = unreadPS{Runner: tr.r.runner}

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker(questionID, time.Now())})

	require.NoError(t, err)
	require.Len(t, obs, 1)
	assert.Equal(t, core.WorkerBlocked, obs[0].Observed.State)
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

	_, err = tr.r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: time.Now().Add(-time.Minute)})
	require.ErrorIs(t, err, ErrStillWorking)
	assert.NoDirExists(t, filepath.Join(tr.gitDir, "implement-issue", "7"), "nothing is copied")

	err = tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})
	require.ErrorIs(t, err, ErrStillRunning)
	require.ErrorContains(t, err, "(pid "+strconv.Itoa(pid)+")")
	assert.DirExists(t, tr.r.worktreePath("issue-7"))
	assert.DirExists(t, tr.r.jobDir("issue-7"))
}

// Before the notes are kept and the worker is removed, a kiro-cli that resumes the session of the log outside the worktree
// counts whatever is left of the job, and so does one that resumes the session that the job names. One of any other
// session does not.
func TestRuntime_ResumedSession_JobNotNamingIt(t *testing.T) {
	const other = "sess_other"

	setID := func(id string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			t.Helper()

			j, err := readJob(dir)
			require.NoError(t, err)

			j.SessionID = id
			require.NoError(t, writeJob(dir, &j))
			require.NoError(t, os.Truncate(filepath.Join(dir, streamFile), 0))
		}
	}

	noJob := func(t *testing.T, dir string) {
		t.Helper()
		require.NoError(t, os.Remove(filepath.Join(dir, jobFile)))
	}

	noDir := func(t *testing.T, dir string) {
		t.Helper()
		require.NoError(t, os.RemoveAll(dir))
	}

	tests := []struct {
		spoil   func(t *testing.T, dir string)
		name    string
		resumed string
		noNotes bool
		free    bool
	}{
		{name: "no job.json", spoil: noJob, resumed: doneID},
		{name: "no session id", spoil: setID(""), resumed: doneID},
		{name: "another session", spoil: setID(other), resumed: doneID},
		{name: "no job directory", spoil: noDir, resumed: doneID, noNotes: true},
		{name: "the session of the job", spoil: setID(other), resumed: other},
		{name: "a session of neither", spoil: setID(other), resumed: "sess_neither", free: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			tr.r.endWait = 100 * time.Millisecond
			tr.start(t, "done", "0")
			tr.awaitExit(t)

			dir := tr.r.jobDir("issue-7")
			writeFile(t, "x", tr.r.JobNotes("issue-7", 7), "log.md")
			tt.spoil(t, dir)

			pid := tr.runFake(t, tr.dir, "chat", "--resume-id", tt.resumed)
			require.Eventually(t, func() bool {
				_, running := tr.r.processes(t.Context()).kiro(dir, "", &job{SessionID: tt.resumed})

				return running
			}, 5*time.Second, 10*time.Millisecond, "the resumed session is listed")

			kept := filepath.Join(tr.gitDir, "implement-issue", "7")
			remove := core.RemoveWorker{Issue: 7, ID: doneID, Worktree: "issue-7"}

			if !tt.noNotes {
				_, err := tr.r.KeepNotes(t.Context(),
					core.KeepNotes{Issue: 7, ID: doneID, Worktree: "issue-7", RequestedAt: time.Now().Add(-time.Minute)})

				if tt.free {
					require.NoError(t, err)
					assert.FileExists(t, filepath.Join(kept, "log.md"))
				} else {
					require.ErrorIs(t, err, ErrStillWorking)
					assert.NoDirExists(t, kept, "nothing is copied")
				}
			}

			err := tr.r.RemoveWorker(t.Context(), remove)

			if tt.free {
				require.NoError(t, err)
				assert.NoDirExists(t, dir)
				assert.NoDirExists(t, tr.r.worktreePath("issue-7"))

				return
			}

			require.ErrorIs(t, err, ErrStillRunning)
			require.ErrorContains(t, err, "(pid "+strconv.Itoa(pid)+")")
			assert.DirExists(t, tr.r.worktreePath("issue-7"))
			assert.Equal(t, tt.noNotes, workfiles.IsGone(dir), "the job directory is left as it was")
		})
	}
}

// The fake kiro-cli of another run of these tests, which resumes a session with the same id, does not count as one of
// this test: the tests can run in several worktrees at the same time.
func TestRuntime_OtherTestRun(t *testing.T) {
	tr, other := newTestRepo(t), newTestRepo(t)
	ref := tr.start(t, "done", "0")
	tr.awaitExit(t)

	pid := other.runFake(t, other.dir, "chat", "--resume-id", ref.ID)

	require.Eventually(t, func() bool {
		got, running := other.r.processes(t.Context()).kiro(other.r.jobDir("issue-7"), "", &job{SessionID: ref.ID})

		return running && got == pid
	}, 5*time.Second, 10*time.Millisecond, "the other run sees its own kiro-cli")

	_, running, err := tr.r.kiroRunsSure(t.Context(), tr.r.jobDir("issue-7"), ref.ID, &job{SessionID: ref.ID})
	require.NoError(t, err)
	assert.False(t, running)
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

	_, err = tr.r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: time.Now().Add(-time.Minute)})
	require.ErrorIs(t, err, ErrStillWorking)

	err = tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})
	require.ErrorIs(t, err, ErrStillRunning)
	require.ErrorContains(t, err, "(pid "+strconv.Itoa(pid)+")")
	assert.DirExists(t, tr.r.worktreePath("issue-7"))

	// The worktree is known by the job directory, also when job.json does not name it.
	writeFile(t, "{}", tr.r.jobDir("issue-7"), jobFile)

	err = tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})
	require.ErrorIs(t, err, ErrStillRunning)
	assert.DirExists(t, tr.r.worktreePath("issue-7"))
}

// noPS is a Runner whose ps fails the first fails times it is run, as when it runs into its timeout, and that counts
// how often ps was run. A negative fails makes it fail every time.
type noPS struct {
	Runner
	calls *atomic.Int32
	fails int32
}

func (n noPS) Run(ctx context.Context, dir, name string, args []string) (Output, error) {
	if name != "ps" {
		return n.Runner.Run(ctx, dir, name, args)
	}

	if call := n.calls.Add(1); n.fails < 0 || call <= n.fails {
		return Output{}, errors.New("ps: timed out")
	}

	return n.Runner.Run(ctx, dir, name, args)
}

// withoutPS makes ps fail for the runtime of tr the first fails times, every time when fails is negative, and returns
// the count of the runs of ps.
func (tr *testRepo) withoutPS(fails int32) *atomic.Int32 {
	calls := new(atomic.Int32)
	tr.r.runner = noPS{Runner: tr.r.runner, calls: calls, fails: fails}

	return calls
}

// unreadPS is a Runner whose ps cannot read the arguments of any process, as those of one that is in an exec.
type unreadPS struct {
	Runner
}

func (u unreadPS) Run(ctx context.Context, dir, name string, args []string) (Output, error) {
	out, err := u.Runner.Run(ctx, dir, name, args)
	if err != nil || name != "ps" {
		return out, err
	}

	var list strings.Builder

	for _, proc := range parseProcesses(string(out.Stdout)).list {
		list.WriteString(strconv.Itoa(proc.pid) + " [sh]\n")
	}

	out.Stdout = []byte(list.String())

	return out, nil
}

// When ps cannot list the processes, nothing says whether a kiro-cli runs for a worker whose job has no recorded
// process id, or no job.json: the worker is not removed, whatever its job says.
func TestRuntime_RemoveWorker_ProcessesNotListed(t *testing.T) {
	tests := []struct {
		job  func(t *testing.T, dir string)
		name string
	}{
		{name: "pid recorded", job: func(*testing.T, string) {}},
		{
			name: "pid not recorded",
			job: func(t *testing.T, dir string) {
				t.Helper()

				j, err := readJob(dir)
				require.NoError(t, err)

				j.PID = 0
				require.NoError(t, writeJob(dir, &j))
			},
		},
		{
			name: "no job.json",
			job: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(dir, jobFile)))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			ref := tr.start(t, "done", "0")
			tr.awaitExit(t)
			tt.job(t, tr.r.jobDir("issue-7"))
			tr.withoutPS(-1)

			err := tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})

			require.ErrorIs(t, err, errNotListed)
			require.ErrorContains(t, err, "nothing is removed")
			require.ErrorContains(t, err, tr.r.worktreePath("issue-7"))
			assert.DirExists(t, tr.r.worktreePath("issue-7"))
			assert.DirExists(t, tr.r.jobDir("issue-7"))
		})
	}
}

// The worker is removed once the processes are listed again.
func TestRuntime_RemoveWorker_ProcessesListedAgain(t *testing.T) {
	tr := newTestRepo(t)
	ref := tr.start(t, "done", "0")
	tr.awaitExit(t)
	tr.withoutPS(1)

	cmd := core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"}

	require.ErrorIs(t, tr.r.RemoveWorker(t.Context(), cmd), errNotListed)
	require.NoError(t, tr.r.RemoveWorker(t.Context(), cmd))
	assert.NoDirExists(t, tr.r.worktreePath("issue-7"))
	assert.NoDirExists(t, tr.r.jobDir("issue-7"))
}

func TestRuntime_RemoveWorker_ProcessesNotListed_Canceled(t *testing.T) {
	tr := newTestRepo(t)
	ref := tr.start(t, "done", "0")
	tr.awaitExit(t)
	tr.withoutPS(-1)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := tr.r.RemoveWorker(ctx, core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})

	// The error of a git command that was canceled would wrap more: the removal stopped at the look at the processes.
	assert.Equal(t, context.Canceled, err)
	assert.DirExists(t, tr.r.worktreePath("issue-7"))
	assert.DirExists(t, tr.r.jobDir("issue-7"))
}

// While ps cannot list the processes, a kiro-cli may still write the notes: they are not kept, also when the job has no
// recorded process id.
func TestRuntime_KeepNotes_ProcessesNotListed(t *testing.T) {
	keep := func(ref core.WorkerRef) core.KeepNotes {
		return core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: time.Now().Add(-time.Minute)}
	}

	finished := func(t *testing.T, pid bool) (*testRepo, core.WorkerRef) {
		t.Helper()

		tr := newTestRepo(t)
		ref := tr.start(t, "done", "0")
		tr.awaitExit(t)
		writeFile(t, "x", tr.r.JobNotes("issue-7", 7), "log.md")

		if !pid {
			j, err := readJob(tr.r.jobDir("issue-7"))
			require.NoError(t, err)

			j.PID = 0
			require.NoError(t, writeJob(tr.r.jobDir("issue-7"), &j))
		}

		return tr, ref
	}

	for _, pid := range []bool{true, false} {
		t.Run(fmt.Sprintf("never listed, pid recorded %t", pid), func(t *testing.T) {
			tr, ref := finished(t, pid)
			tr.r.endWait = 100 * time.Millisecond
			calls := tr.withoutPS(-1)

			_, err := tr.r.KeepNotes(t.Context(), keep(ref))

			require.ErrorIs(t, err, ErrStillWorking)
			require.ErrorIs(t, err, errNotListed)
			require.ErrorContains(t, err, tr.r.jobDir("issue-7"), "the error names the worker")
			assert.Greater(t, calls.Load(), int32(1), "it looks again while it waits")
			assert.NoDirExists(t, filepath.Join(tr.gitDir, "implement-issue", "7"), "nothing is copied")
		})
	}

	t.Run("listed after a while", func(t *testing.T) {
		tr, ref := finished(t, false)
		calls := tr.withoutPS(2)

		got, err := tr.r.KeepNotes(t.Context(), keep(ref))

		require.NoError(t, err)
		assert.Equal(t, core.NotesCopied, got.Outcome)
		assert.Equal(t, int32(3), calls.Load())
		assert.FileExists(t, filepath.Join(tr.gitDir, "implement-issue", "7", "log.md"))
	})

	t.Run("canceled", func(t *testing.T) {
		tr, ref := finished(t, true)
		tr.withoutPS(-1)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := tr.r.KeepNotes(ctx, keep(ref))

		require.ErrorIs(t, err, context.Canceled)
		assert.NoDirExists(t, filepath.Join(tr.gitDir, "implement-issue", "7"), "nothing is copied")
	})
}

// lonePS is a Runner whose ps lists one kiro-cli, the process pid, and whose lsof gives no working directory.
type lonePS struct {
	Runner
	pid int
}

func (l lonePS) Run(ctx context.Context, dir, name string, args []string) (Output, error) {
	switch name {
	case "ps":
		return Output{Stdout: []byte(strconv.Itoa(l.pid) + " " + kiroCLI + " chat --resume\n")}, nil
	case "lsof":
		return Output{}, errors.New("lsof: timed out")
	default:
		return l.Runner.Run(ctx, dir, name, args)
	}
}

// zombie starts a process of the user, kills it and does not wait for it until the test ends: it still exists, and
// its working directory cannot be read, from /proc either. It returns its process id.
func zombie(t *testing.T) int {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "sleep", "30")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Wait() })
	require.NoError(t, cmd.Process.Kill())

	pid := cmd.Process.Pid

	require.Eventually(t, func() bool { return procCwd(pid) == "" }, 5*time.Second, 10*time.Millisecond)
	require.True(t, ownProcess(pid), "the process still exists")

	return pid
}

// A kiro-cli of the user whose working directory cannot be read may run in the worker's worktree: the notes are not
// kept and the worker is not removed.
func TestRuntime_UnknownWorkingDirectory(t *testing.T) {
	tr := newTestRepo(t)
	tr.r.endWait = 100 * time.Millisecond
	ref := tr.start(t, "done", "0")
	tr.awaitExit(t)
	writeFile(t, "x", tr.r.JobNotes("issue-7", 7), "log.md")

	tr.r.runner = lonePS{Runner: tr.r.runner, pid: zombie(t)}

	_, err := tr.r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: time.Now().Add(-time.Minute)})
	require.ErrorIs(t, err, ErrStillWorking)
	require.ErrorIs(t, err, errNotListed)
	require.ErrorContains(t, err, "is not known")
	assert.NoDirExists(t, filepath.Join(tr.gitDir, "implement-issue", "7"), "nothing is copied")

	err = tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})
	require.ErrorIs(t, err, errNotListed)
	assert.DirExists(t, tr.r.worktreePath("issue-7"))
	assert.DirExists(t, tr.r.jobDir("issue-7"))
}

// When the job directory is gone but the worktree is left, as when the job directory was deleted by hand, the
// processes are looked at as for a job that is found: a kiro-cli in the worktree, or a look that cannot tell, stops the
// removal, and nothing is removed.
func TestRuntime_RemoveWorker_NoJobDirectory(t *testing.T) {
	tests := []struct {
		setup    func(t *testing.T, tr *testRepo, worktree string)
		want     error
		name     string
		wantText string
	}{
		{name: "no kiro-cli in the worktree", setup: func(*testing.T, *testRepo, string) {}},
		{
			name: "kiro-cli in the worktree",
			setup: func(t *testing.T, tr *testRepo, worktree string) {
				t.Helper()
				tr.runFake(t, worktree, "chat", "--resume")
			},
			want: ErrStillRunning,
		},
		{
			name: "processes not listed",
			setup: func(_ *testing.T, tr *testRepo, _ string) {
				tr.withoutPS(-1)
			},
			want:     errNotListed,
			wantText: "nothing is removed",
		},
		{
			name: "working directory not known",
			setup: func(t *testing.T, tr *testRepo, _ string) {
				t.Helper()
				tr.r.runner = lonePS{Runner: tr.r.runner, pid: zombie(t)}
			},
			want:     errNotListed,
			wantText: "is not known",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			ref := tr.start(t, "done", "0")
			tr.awaitExit(t)

			worktree := tr.r.worktreePath("issue-7")
			gitIn(t, worktree, "switch", "-q", "-c", "feat/7")
			require.NoError(t, os.RemoveAll(tr.r.jobDir("issue-7")))
			tt.setup(t, tr, worktree)

			err := tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})

			if tt.want == nil {
				require.NoError(t, err)
				assert.NoDirExists(t, worktree)
				assert.Empty(t, gitIn(t, tr.dir, "branch", "--list", "feat/7"), "the branch is deleted")

				return
			}

			require.ErrorIs(t, err, tt.want)
			require.ErrorContains(t, err, tt.wantText)
			require.ErrorContains(t, err, worktree)
			assert.DirExists(t, worktree, "nothing is removed")
			assert.NotEmpty(t, gitIn(t, tr.dir, "branch", "--list", "feat/7"), "the branch is kept")
		})
	}
}
