package kiro

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// fakeKiroScript is a kiro-cli that answers like the real one, as the environment of the test says. whoami is logged in
// unless FAKE_LOGGED_OUT is set. chat writes its arguments and directory to $FAKE_LOG, FAKE_STDERR to standard error
// and the file FAKE_STREAM to standard output, then FAKE_RESULT to the result of issue FAKE_ISSUE in the notes of its
// job directory, sleeps for FAKE_SLEEP seconds and exits with FAKE_EXIT. chat <option> --help only exits. With
// FAKE_NO_ENGINE set, chat does not know --agent-engine and says so as 3.10.2 does for an option it does not know.
const fakeKiroScript = `#!/bin/sh
case "$1" in
--version) echo "kiro-cli 3.10.2" ;;
whoami)
  if [ -n "$FAKE_LOGGED_OUT" ]; then echo "Not logged in" >&2; exit 1; fi
  printf 'Logged in with Builder ID\nEmail: user@example.com\n' ;;
chat)
  if [ -n "$FAKE_NO_ENGINE" ]; then
    for arg in "$@"; do
      case "$arg" in --agent-engine=*)
        printf "error: unexpected argument '--agent-engine' found\n\nUsage: kiro-cli chat [OPTIONS] [INPUT]\n\n" >&2
        echo "For more information, try '--help'." >&2
        exit 2 ;;
      esac
    done
  fi
  if [ "$3" = "--help" ]; then exit 0; fi
  if [ -n "$FAKE_LOG" ]; then pwd -P > "$FAKE_LOG"; printf '%s\n' "$@" >> "$FAKE_LOG"; fi
  if [ -n "$FAKE_STDERR" ]; then printf '%s\n' "$FAKE_STDERR" >&2; fi
  if [ -n "$FAKE_STREAM" ]; then cat "$FAKE_STREAM"; fi
  if [ -n "$FAKE_RESULT" ]; then printf '%s\n' "$FAKE_RESULT" > "$MUSTER_JOB_DIR/implement-issue/$FAKE_ISSUE/result.md"; fi
  sleep "${FAKE_SLEEP:-0}"
  exit "${FAKE_EXIT:-0}" ;;
*) echo "unexpected $*" >&2; exit 9 ;;
esac
`

// fakeEnv are the variables of the fake kiro-cli, cleared for every test.
var fakeEnv = []string{
	"FAKE_LOGGED_OUT", "FAKE_NO_ENGINE", "FAKE_LOG", "FAKE_STDERR", "FAKE_STREAM", "FAKE_RESULT", "FAKE_ISSUE", "FAKE_SLEEP", "FAKE_EXIT",
}

// testRepo is a checkout with a bare origin whose default branch is main, and a runtime for it with a fake kiro-cli.
type testRepo struct {
	r      *Runtime
	dir    string
	gitDir string
	origin string
	fake   string
}

// newTestRepo makes a checkout of a new repository with one commit, pushed to a bare origin, and a runtime for it
// that runs the fake kiro-cli and polls quickly.
func newTestRepo(t *testing.T) *testRepo {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}

	for _, name := range fakeEnv {
		t.Setenv(name, "")
	}

	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	base := resolved(t, t.TempDir())
	tr := &testRepo{
		dir: filepath.Join(base, "repo"), origin: filepath.Join(base, "origin.git"), fake: filepath.Join(base, "bin", kiroCLI),
	}
	tr.gitDir = filepath.Join(tr.dir, ".git")

	gitIn(t, base, "init", "-q", "--bare", "-b", "main", tr.origin)
	gitIn(t, base, "init", "-q", "-b", "main", tr.dir)
	writeFile(t, "hello\n", tr.dir, "README.md")
	gitIn(t, tr.dir, "add", "README.md")
	gitIn(t, tr.dir, "commit", "-q", "-m", "first")
	gitIn(t, tr.dir, "remote", "add", "origin", tr.origin)
	gitIn(t, tr.dir, "push", "-q", "origin", "main")
	gitIn(t, tr.dir, "remote", "set-head", "origin", "main")

	writeFile(t, fakeKiroScript, tr.fake)
	require.NoError(t, os.Chmod(tr.fake, 0o700))

	tr.r = New(tr.runner(tr.fake), tr.dir, tr.gitDir, Options{})
	tr.r.poll, tr.r.startWait, tr.r.endWait = 10*time.Millisecond, 5*time.Second, 5*time.Second

	return tr
}

// ownPS is a Runner whose ps lists only the processes that run the kiro-cli at the path fake. The real ps lists the
// whole machine: the fake kiro-cli of another run of these tests, in another worktree for example, has the same session
// ids and would count as one of this test. A process whose arguments ps could not read stays in the list, as it may be
// the test's own: it counts by its process id only.
type ownPS struct {
	Runner
	fake string
}

func (o ownPS) Run(ctx context.Context, dir, name string, args []string) (Output, error) {
	out, err := o.Runner.Run(ctx, dir, name, args)
	if err != nil || name != "ps" {
		return out, err
	}

	var own strings.Builder

	for _, proc := range parseProcesses(string(out.Stdout)).list {
		if strings.Contains(proc.command, o.fake) || argsUnread(proc.command, runtime.GOOS) {
			own.WriteString(strconv.Itoa(proc.pid) + " " + proc.command + "\n")
		}
	}

	out.Stdout = []byte(own.String())

	return out, nil
}

// runner returns a Runner that runs the kiro-cli at path and sees only the processes of the fake kiro-cli of tr.
func (tr *testRepo) runner(path string) Runner {
	return ownPS{Runner: ExecRunner{Path: path}, fake: tr.fake}
}

// resolved returns path with its symbolic links resolved, as git and pwd -P print it.
func resolved(t *testing.T, path string) string {
	t.Helper()

	p, err := filepath.EvalSymlinks(path)
	require.NoError(t, err)

	return p
}

// gitIn runs git with args in dir and returns its output.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()

	args = append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir

	out, err := cmd.CombinedOutput()

	require.NoError(t, err, string(out))

	return strings.TrimSpace(string(out))
}

// writeFile writes data to the file at the path made of elem, with its directories.
func writeFile(t *testing.T, data string, elem ...string) {
	t.Helper()

	path := filepath.Join(elem...)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
}

// fixture returns the path of the recorded stream called name.
func fixture(t *testing.T, name string) string {
	t.Helper()

	path, err := filepath.Abs(filepath.Join("testdata", "stream", name+".jsonl"))
	require.NoError(t, err)

	return path
}

// killAtEnd kills the process group of pid when the test ends: the fake kiro-cli and its sleep.
func killAtEnd(t *testing.T, pid int) {
	t.Helper()

	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
}

// startCmd is the command that starts the worker for issue 7.
func startCmd() core.StartWorker {
	return core.StartWorker{Repo: "o/repo", Name: "repo-7", Worktree: "issue-7", PermissionMode: "auto", Issue: 7}
}

// start starts the worker for issue 7 with the recorded stream called stream, which stays running for sleep seconds,
// and returns it.
func (tr *testRepo) start(t *testing.T, stream, sleep string) core.WorkerRef {
	t.Helper()

	t.Setenv("FAKE_STREAM", fixture(t, stream))
	t.Setenv("FAKE_SLEEP", sleep)

	ref, err := tr.r.StartWorker(t.Context(), startCmd())
	require.NoError(t, err)

	j, err := readJob(tr.r.jobDir("issue-7"))
	require.NoError(t, err)
	killAtEnd(t, j.PID)

	return ref
}

// awaitExit waits until the kiro-cli of the worker for issue 7 has exited.
func (tr *testRepo) awaitExit(t *testing.T) {
	t.Helper()

	j, err := readJob(tr.r.jobDir("issue-7"))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return !processExists(j.PID) }, 10*time.Second, 10*time.Millisecond)
}

// worker returns the worker for issue 7 with the session id, as the log has it.
func worker(id string, requested time.Time) core.Worker {
	return core.Worker{ID: id, Issue: 7, Worktree: "issue-7", Name: "repo-7", RequestedAt: requested}
}

func TestOptions_trustFlag(t *testing.T) {
	tests := []struct {
		name string
		want string
		opts Options
	}{
		{name: "unset trusts all", opts: Options{}, want: "--trust-all-tools"},
		{name: "a list", opts: Options{TrustTools: []string{"read", "write", "shell"}}, want: "--trust-tools=read,write,shell"},
		{name: "empty trusts none", opts: Options{TrustTools: []string{}}, want: "--trust-tools="},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.opts.trustFlag())
		})
	}
}

func TestRuntime_JobNotes(t *testing.T) {
	r := New(ExecRunner{}, "/work/repo", "/work/repo/.git", Options{})

	assert.Equal(t, filepath.FromSlash("/work/repo/.git/muster/kiro/issue-7/implement-issue/7"), r.JobNotes("issue-7", 7))
	assert.Equal(t, filepath.FromSlash("/work/repo/.muster/worktrees/issue-7"), r.worktreePath("issue-7"))

	for _, name := range []string{"", ".", "a/b", "../x"} {
		assert.Empty(t, r.JobNotes(name, 7), "no path from the invalid name %q", name)
	}
}
