package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeKiroScript is a kiro-cli that "runs" workers: a chat writes the stream of a session that ends its turn, with
// the result of a pull request 4<n> for issue 7+n in the notes of its job directory. Its files are in the directory of
// the script: kiro-calls gets the first argument of every call, and while logged-out is there whoami fails. While hold
// is there a chat keeps working, for at most 30 seconds, until release-<n> is there too.
const fakeKiroScript = `#!/bin/sh
here="$(dirname "$0")"
echo "$1" >> "$here/kiro-calls"
case "$1" in
--version) echo "kiro-cli 3.10.2" ;;
whoami)
  if [ -f "$here/logged-out" ]; then echo "Not logged in" >&2; exit 1; fi
  echo "Logged in with Builder ID" ;;
chat)
  n="${MUSTER_JOB_DIR##*-}"
  sid="sess_aaaa000$n-0000-4000-8000-00000000000$n"
  printf '{"type":"runStarted","data":{}}\n{"type":"sandboxStatus","data":{"sessionId":"%s","status":"disabled"}}\n' "$sid"
  i=0
  while [ -f "$here/hold" ] && [ ! -f "$here/release-$n" ] && [ "$i" -lt 600 ]; do sleep 0.05; i=$((i + 1)); done
  printf 'status: pr-open https://github.com/o/repo/pull/4%s ci=green\n' "$((n - 7))" > "$MUSTER_JOB_DIR/implement-issue/$n/result.md"
  printf '{"type":"runFinished","data":{"sessionId":"%s","status":"success","stopReason":"end_turn","finalText":"done"}}\n' "$sid" ;;
*) echo "unexpected $*" >&2; exit 9 ;;
esac
`

// kiroWorld makes w a world for Kiro workers: a fake kiro-cli in PATH, the skill in a home of its own, and a checkout
// whose origin has a default branch. git fetch does nothing, since origin is on GitHub. It returns the home directory.
func kiroWorld(t *testing.T, w *world) string {
	t.Helper()

	realGit, err := exec.LookPath("git")
	require.NoError(t, err)

	gitWrapper := "#!/bin/sh\nif [ \"$1\" = fetch ]; then exit 0; fi\nexec '" + realGit + "' \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(w.bin, "git"), []byte(gitWrapper), 0o700))          //nolint:gosec // G306: the fake git must be executable
	require.NoError(t, os.WriteFile(filepath.Join(w.bin, "kiro-cli"), []byte(fakeKiroScript), 0o700)) //nolint:gosec // G306: the fake kiro-cli must be executable

	// A kiro-cli that is installed is not found: only the fake one.
	var path []string

	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(dir, "kiro-cli")); err != nil { //nolint:gosec // G703: only looks at the directories of PATH
			path = append(path, dir)
		}
	}

	t.Setenv("PATH", strings.Join(append([]string{w.bin}, path...), string(os.PathListSeparator)))

	home := t.TempDir()
	t.Setenv("HOME", home)
	w.write(t, "x", home, ".kiro", "skills", "implement-issue", "SKILL.md")

	w.write(t, "hello\n", w.repo, "README.md")
	git(t, w.repo, "add", "README.md")
	git(t, w.repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "first")
	git(t, w.repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	git(t, w.repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")

	return home
}

// kiroCalls returns the first arguments of the calls of the fake kiro-cli.
func (w *world) kiroCalls(t *testing.T) []string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(w.bin, "kiro-calls"))
	if os.IsNotExist(err) {
		return nil
	}

	require.NoError(t, err)

	return strings.Fields(string(data))
}

// A run with Kiro workers: each is started, reports its pull request, and is removed with its notes kept.
func TestRun_Kiro(t *testing.T) {
	w := newWorld(t)
	kiroWorld(t, w)

	var out output

	out.when(t, func() { _ = os.WriteFile(filepath.Join(w.github, "merge-in"), []byte("0"), 0o600) },
		"#8: worker sess_aaaa0008-0000-4000-8000-000000000008 removed\n")
	require.NoError(t, w.muster(t.Context(), &out, "--agent", "kiro"))

	gitDir := w.gitDir(t)
	kept := filepath.Join(gitDir, "implement-issue", "7")
	sid := "sess_aaaa0007-0000-4000-8000-000000000007"

	assert.Contains(t, out.messages(), "agent: kiro\nkiro_trust_tools: (all)\n")
	assert.Contains(t, out.messages(), "Reminder: Kiro workers use the credits of your Kiro plan.")
	assert.Contains(t, out.messages(), "#7 started: session repo-7 ("+sid+") in .muster/worktrees/issue-7, look in with: "+
		"cd .muster/worktrees/issue-7 && kiro-cli chat --resume-id "+sid+"\n")
	assert.Contains(t, out.messages(), "#7 → https://github.com/o/repo/pull/40 (ci=green)\n")
	assert.Contains(t, out.messages(), "#7: notes kept in "+kept+"\n#7: worker "+sid+" removed\n")
	assert.Contains(t, out.messages(), "#8 → https://github.com/o/repo/pull/41 (ci=green)\n")
	assert.True(t, strings.HasSuffix(out.messages(), "Run finished: done\n"), out.messages())
	assert.NoFileExists(t, filepath.Join(w.github, "merges"), "the user merges")

	assert.FileExists(t, filepath.Join(kept, "result.md"))
	assert.NoDirExists(t, filepath.Join(w.repo, ".muster", "worktrees", "issue-7"))
	assert.NoDirExists(t, filepath.Join(gitDir, "muster", "kiro", "issue-7"))
	assert.Equal(t, []string{"--version", "whoami", "chat", "chat"}, w.kiroCalls(t))
	assert.Empty(t, w.calls(t, ""), "claude is not run")

	exclude, err := os.ReadFile(filepath.Join(gitDir, "info", "exclude"))
	require.NoError(t, err)
	assert.Contains(t, string(exclude), "\n.muster/\n")

	// The status of the run shows the commands of Kiro.
	status, err := statusCmd(t)
	require.NoError(t, err)
	assert.Contains(t, status, "| 7 | Seven | sess_aaaa0007-0000-… | merged |")
}

// The checks before a run with Kiro workers say what to do, and nothing is started.
func TestRun_KiroStartupChecks(t *testing.T) {
	tests := []struct {
		setup   func(t *testing.T, w *world, home string)
		name    string
		wantErr string
	}{
		{
			name: "kiro-cli missing",
			setup: func(t *testing.T, w *world, _ string) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(w.bin, "kiro-cli")))
			},
			wantErr: "kiro-cli (Kiro CLI) not found in PATH: install it from https://kiro.dev/docs/cli/ and run kiro-cli login",
		},
		{
			name: "logged out",
			setup: func(t *testing.T, w *world, _ string) {
				t.Helper()
				w.write(t, "", w.bin, "logged-out")
			},
			wantErr: "kiro-cli is not logged in: run kiro-cli login (Not logged in)",
		},
		{
			name: "skill missing",
			setup: func(t *testing.T, _ *world, home string) {
				t.Helper()
				require.NoError(t, os.RemoveAll(filepath.Join(home, ".kiro")))
			},
			wantErr: "skill implement-issue not found for Kiro: install it as implement-issue/SKILL.md in one of ",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			home := kiroWorld(t, w)
			tt.setup(t, w, home)

			var out output

			err := w.muster(t.Context(), &out, "--agent", "kiro")

			require.ErrorContains(t, err, "startup checks failed, nothing was started:\n")
			assert.ErrorContains(t, err, tt.wantErr)
			assert.NotContains(t, w.kiroCalls(t), "chat")
			assert.NoDirExists(t, filepath.Join(w.repo, ".muster"))
		})
	}
}

// A whole queue with Kiro workers: issue 7 is started, Ctrl-C comes while its worker works, and the next run resumes
// with the same worker, merges its pull request, keeps its notes and removes it, then does the same for issue 8.
func TestRun_KiroEndToEnd(t *testing.T) {
	w := newWorld(t)
	kiroWorld(t, w)
	w.write(t, "", w.bin, "hold")

	// A worker still held when the test fails is let go, so that it ends before its files are removed.
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(w.bin, "release-7"), nil, 0o600)
		_ = os.WriteFile(filepath.Join(w.bin, "release-8"), nil, 0o600)

		time.Sleep(200 * time.Millisecond)
	})

	gitDir := w.gitDir(t)
	worktree := filepath.Join(w.repo, ".muster", "worktrees", "issue-7")
	jobDir := filepath.Join(gitDir, "muster", "kiro", "issue-7")
	sid := "sess_aaaa0007-0000-4000-8000-000000000007"

	// First run: issue 7 is started, then Ctrl-C comes while its worker works.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var first output

	first.when(t, cancel, "#7 working\n")
	require.NoError(t, w.muster(ctx, &first, "--agent", "kiro"))
	require.ErrorIs(t, ctx.Err(), context.Canceled, "the worker was never seen working")
	assert.Contains(t, first.messages(), "agent: kiro\nkiro_trust_tools: (all)\n")
	assert.Contains(t, first.messages(), "#7 started: session repo-7 ("+sid+") in .muster/worktrees/issue-7, look in with: "+
		"cd .muster/worktrees/issue-7 && kiro-cli chat --resume-id "+sid+"\n#7 working\n")
	assert.Contains(t, first.messages(), "Interrupted. Workers that still run keep going")
	assert.Equal(t, []string{"--version", "whoami", "chat"}, w.kiroCalls(t))
	assert.DirExists(t, worktree, "the worker goes on after Ctrl-C")
	assert.FileExists(t, filepath.Join(jobDir, "job.json"))

	status, err := statusCmd(t)
	require.NoError(t, err)
	assert.Contains(t, status, "(interrupted)")

	// Second run: the agent comes from the log. The worker of issue 7 is watched until it is done, its pull request
	// is merged, its notes are kept and it is removed. Then issue 8 goes the same way.
	w.write(t, "", w.bin, "release-8")

	var second output

	second.when(t, func() { _ = os.WriteFile(filepath.Join(w.bin, "release-7"), nil, 0o600) },
		"#7 already has session repo-7 ("+sid+")")
	require.NoError(t, w.muster(t.Context(), &second, "--no-merge=false"))

	kept := filepath.Join(gitDir, "implement-issue", "7")

	assert.Contains(t, second.messages(), "Resuming the run started at ")
	assert.Contains(t, second.messages(), "#7 already has session repo-7 ("+sid+")")
	assert.Contains(t, second.messages(), "#7 → https://github.com/o/repo/pull/40 (ci=green)\n")
	assert.Contains(t, second.messages(), "#7: pull request passed, merging it\n#7 merged → ")
	assert.Contains(t, second.messages(), "#7: notes kept in "+kept+"\n#7: worker "+sid+" removed\n")
	assert.Contains(t, second.messages(), "#8 → https://github.com/o/repo/pull/41 (ci=green)\n")
	assert.Contains(t, second.messages(), "#8: pull request passed, merging it\n#8 merged → ")
	assert.True(t, strings.HasSuffix(second.messages(), "Run finished: done\n"), second.messages())
	assert.Contains(t, second.String(), "Final report for o/repo, all open issues: finished (done)\n")
	assert.Contains(t, second.String(), "| #7 | Seven | #40 | green | merged |")

	assert.Equal(t, "pr merge 40 --repo o/repo --merge --match-head-commit abc40\n"+
		"pr merge 41 --repo o/repo --merge --match-head-commit abc41\n", w.file(t, "merges"))
	assert.Equal(t, "DELETE repos/o/repo/git/refs/heads/feat/40\nDELETE repos/o/repo/git/refs/heads/feat/41\n", w.file(t, "deleted"))
	assert.FileExists(t, filepath.Join(kept, "result.md"))
	assert.FileExists(t, filepath.Join(gitDir, "implement-issue", "8", "result.md"))
	assert.NoDirExists(t, worktree)
	assert.NoDirExists(t, jobDir)
	assert.NoDirExists(t, filepath.Join(w.repo, ".muster", "worktrees", "issue-8"))
	assert.NoDirExists(t, filepath.Join(gitDir, "muster", "kiro", "issue-8"))
	require.Equal(t, []string{"--version", "whoami", "chat", "--version", "whoami", "chat"}, w.kiroCalls(t),
		"the worker of issue 7 is not started again")
	assert.Empty(t, w.calls(t, ""), "claude is not run")

	// Third run: every issue had its worker.
	var third output

	require.NoError(t, w.muster(t.Context(), &third))
	assert.True(t, strings.HasSuffix(third.messages(), "Run finished: done\n"), third.messages())
	assert.NotContains(t, w.kiroCalls(t)[6:], "chat")
}
