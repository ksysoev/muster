package cmd

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// fakeKiroScript is a kiro-cli that "runs" workers: a chat writes the stream of a session that ends its turn, with
// the result of a pull request 4<n> for issue 7+n in the notes of its job directory. Its files are in the directory of
// the script: kiro-calls gets the first argument of every call, and all of a chat <option> --help, which only
// exits: with an error while no-engine is there. While logged-out is there whoami fails. While hold
// is there a chat keeps working, for at most 30 seconds, until release-<n> is there too. kiro-trust gets the trust flag
// of every chat, and kiro-prompt-<n> the prompt. A worker reports what the file result-<n> says instead, when it is there.
//
// A chat with the agent muster-triage is a triage session: kiro-triage gets its directory, KIRO_HOME and arguments, one
// line per session, and it answers with the stream in the file triage-stream, or fails without one.
const fakeKiroScript = `#!/bin/sh
here="$(dirname "$0")"
if [ "$1 $3" = "chat --help" ]; then
  echo "$*" >> "$here/kiro-calls"
  if [ -f "$here/no-engine" ]; then echo "error: unexpected argument '--agent-engine' found" >&2; exit 2; fi
  exit 0
fi
echo "$1" >> "$here/kiro-calls"
case "$1" in
--version) echo "kiro-cli 3.10.2" ;;
whoami)
  if [ -f "$here/logged-out" ]; then echo "Not logged in" >&2; exit 1; fi
  echo "Logged in with Builder ID" ;;
chat)
  for a in "$@"; do case "$a" in --trust*) echo "$a" >> "$here/kiro-trust" ;; esac; done
  case "$*" in *" --agent muster-triage "*)
    printf '%s %s %s' "$PWD" "$KIRO_HOME" "$*" | tr '\n' ' ' >> "$here/kiro-triage"; echo >> "$here/kiro-triage"
    if [ ! -f "$here/triage-stream" ]; then
      echo '{"type":"runError","data":{"sessionId":null,"stage":"init","message":"no luck"}}'; exit 1
    fi
    cat "$here/triage-stream"; exit ;;
  esac
  n="${MUSTER_JOB_DIR##*-}"
  for a in "$@"; do :; done; printf '%s' "$a" > "$here/kiro-prompt-$n"
  sid="sess_aaaa000$n-0000-4000-8000-00000000000$n"
  printf '{"type":"runStarted","data":{}}\n{"type":"sandboxStatus","data":{"sessionId":"%s","status":"disabled"}}\n' "$sid"
  i=0
  while [ -f "$here/hold" ] && [ ! -f "$here/release-$n" ] && [ "$i" -lt 600 ]; do sleep 0.05; i=$((i + 1)); done
  printf 'status: pr-open https://github.com/o/repo/pull/4%s ci=green\n' "$((n - 7))" > "$MUSTER_JOB_DIR/implement-issue/$n/result.md"
  if [ -f "$here/result-$n" ]; then cp "$here/result-$n" "$MUSTER_JOB_DIR/implement-issue/$n/result.md"; fi
  printf '{"type":"runFinished","data":{"sessionId":"%s","status":"success","stopReason":"end_turn","finalText":"done"}}\n' "$sid" ;;
*) echo "unexpected $*" >&2; exit 9 ;;
esac
`

// engineCheck is the call that checks whether kiro-cli knows the engine of the workers.
const engineCheck = "chat --agent-engine=v3 --help"

// kiroWorld makes w a world for Kiro workers: a fake kiro-cli in PATH, a home of its own, and a checkout
// whose origin has a default branch. git fetch does nothing, since origin is on GitHub. It returns the home directory.
func kiroWorld(t *testing.T, w *world) string {
	t.Helper()

	realGit, err := exec.LookPath("git")
	require.NoError(t, err)

	gitWrapper := "#!/bin/sh\nif [ \"$1\" = fetch ]; then exit 0; fi\nexec '" + realGit + "' \"$@\"\n"
	//nolint:gosec // G306: the fake git must be executable
	require.NoError(t, os.WriteFile(filepath.Join(w.bin, "git"), []byte(gitWrapper), 0o700))
	//nolint:gosec // G306: the fake kiro-cli must be executable
	require.NoError(t, os.WriteFile(filepath.Join(w.bin, "kiro-cli"), []byte(fakeKiroScript), 0o700))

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

	w.write(t, "hello\n", w.repo, "README.md")
	git(t, w.repo, "add", "README.md")
	git(t, w.repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "first")
	git(t, w.repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	git(t, w.repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")

	return home
}

// kiroCalls returns the calls of the fake kiro-cli: the first argument of each, or engineCheck.
func (w *world) kiroCalls(t *testing.T) []string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(w.bin, "kiro-calls"))
	if os.IsNotExist(err) {
		return nil
	}

	require.NoError(t, err)

	return strings.Split(strings.TrimSpace(string(data)), "\n")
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
	assert.Equal(t, []string{"--version", engineCheck, "whoami", "chat", "chat"}, w.kiroCalls(t))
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
			name: "does not know the engine",
			setup: func(t *testing.T, w *world, _ string) {
				t.Helper()
				w.write(t, "", w.bin, "no-engine")
			},
			wantErr: "this kiro-cli does not know --agent-engine=v3, which muster needs: update Kiro CLI with kiro-cli update",
		},
		{
			name: "no default branch",
			setup: func(t *testing.T, w *world, _ string) {
				t.Helper()
				git(t, w.repo, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
			},
			wantErr: "origin has no default branch here: run git remote set-head origin --auto",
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
			require.ErrorContains(t, err, tt.wantErr)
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
	assert.Equal(t, []string{"--version", engineCheck, "whoami", "chat"}, w.kiroCalls(t))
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
	require.Equal(t, []string{"--version", engineCheck, "whoami", "chat", "--version", engineCheck, "whoami", "chat"}, w.kiroCalls(t),
		"the worker of issue 7 is not started again")
	assert.Empty(t, w.calls(t, ""), "claude is not run")

	// Third run: every issue had its worker.
	var third output

	require.NoError(t, w.muster(t.Context(), &third))
	assert.True(t, strings.HasSuffix(third.messages(), "Run finished: done\n"), third.messages())
	assert.NotContains(t, w.kiroCalls(t)[8:], "chat")
}

// A run without merging whose Kiro worker has a commit that is on no remote, as when its branch was pushed, deleted and
// pruned: the worker is not removed while its pull request is open, and the command to remove it by hand is shown.
// Once the pull request is squash-merged at that commit, muster reads its head and removes the worker with its branch.
func TestRun_KiroMergedAndPruned(t *testing.T) {
	w := newWorld(t)
	kiroWorld(t, w)
	w.write(t, "", w.bin, "hold")
	w.write(t, "", w.bin, "release-8")

	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(w.bin, "release-7"), nil, 0o600)

		time.Sleep(200 * time.Millisecond)
	})

	gitDir := w.gitDir(t)
	worktree := filepath.Join(w.repo, ".muster", "worktrees", "issue-7")
	jobDir := filepath.Join(gitDir, "muster", "kiro", "issue-7")
	sid := "sess_aaaa0007-0000-4000-8000-000000000007"

	// commit makes the worker's commit on feat/40 while it works, and lets it finish. GitHub merged the pull request at
	// that commit.
	committed := make(chan error, 1)
	commit := func() {
		defer func() { _ = os.WriteFile(filepath.Join(w.bin, "release-7"), nil, 0o600) }()

		git := func(args ...string) (string, error) {
			//nolint:gosec // G204: the test's own git commands
			out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", worktree}, args...)...).Output()

			return strings.TrimSpace(string(out)), err
		}

		if _, err := git("switch", "-q", "-c", "feat/40"); err != nil {
			committed <- err

			return
		}

		if _, err := git("-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false",
			"commit", "-q", "--allow-empty", "-m", "change"); err != nil {
			committed <- err

			return
		}

		head, err := git("rev-parse", "HEAD")
		if err == nil {
			err = os.WriteFile(filepath.Join(w.github, "head-40"), []byte(head), 0o600)
		}

		committed <- err
	}

	var out output

	out.when(t, commit, "#7 working\n")
	out.when(t, func() { _ = os.WriteFile(filepath.Join(w.github, "merge-in"), []byte("0"), 0o600) },
		"#7: worker "+sid+" not removed (", "#8: worker sess_aaaa0008-0000-4000-8000-000000000008 removed\n")
	require.NoError(t, w.muster(t.Context(), &out, "--agent", "kiro"))
	require.NoError(t, <-committed)

	// Kiro names the worktree by its real path.
	repo, err := filepath.EvalSymlinks(w.repo)
	require.NoError(t, err)

	shown := filepath.Join(repo, ".muster", "worktrees", "issue-7")
	assert.Contains(t, out.messages(), "#7: worker "+sid+" not removed (commits that are not pushed: 1 on branch feat/40 in "+
		shown+": push them, or remove the worktree yourself: git -C "+repo+" worktree remove "+shown+" && rm -r "+jobDir+")\n")
	assert.Contains(t, out.messages(), "#7: pull request is merged\n")
	assert.Contains(t, out.messages(), "#7: worker "+sid+" removed\n")
	assert.True(t, strings.HasSuffix(out.messages(), "Run finished: done\n"), out.messages())
	assert.NoFileExists(t, filepath.Join(w.github, "merges"), "the user merges")

	assert.NoDirExists(t, worktree)
	assert.NoDirExists(t, jobDir)
	//nolint:gosec // G204: the test's own git command
	branches, err := exec.CommandContext(t.Context(), "git", "-C", w.repo, "branch", "--list", "feat/40").Output()
	require.NoError(t, err)
	assert.Empty(t, string(branches), "the branch is deleted")

	// The head that was read is in the log.
	events, err := store.Load(filepath.Join(store.RunDir(w.home, "o/repo", ""), store.LogFile))
	require.NoError(t, err)

	var heads []string

	for _, e := range events {
		var p core.PullRequestObserved
		if e.Type == core.EventPullRequestObserved && json.Unmarshal(e.Payload, &p) == nil && p.Head != "" {
			heads = append(heads, strconv.Itoa(p.Issue)+" "+p.Head)
		}
	}

	assert.Equal(t, []string{"7 " + w.file(t, "head-40")}, heads)
}

// recordedTrust returns the kiro_trust_tools that each run_started and run_resumed event of the run of o/repo
// records, as JSON, empty when the event has none.
func (w *world) recordedTrust(t *testing.T) []string {
	t.Helper()

	events, err := store.Load(filepath.Join(store.RunDir(w.home, "o/repo", ""), store.LogFile))
	require.NoError(t, err)

	var trust []string

	for _, e := range events {
		if e.Type != core.EventRunStarted && e.Type != core.EventRunResumed {
			continue
		}

		var p struct {
			Config map[string]json.RawMessage `json:"config"`
		}

		require.NoError(t, json.Unmarshal(e.Payload, &p))

		trust = append(trust, string(p.Config["kiro_trust_tools"]))
	}

	return trust
}

// kiroTrust returns the trust flag of each chat of the fake kiro-cli, in the order they were started.
func (w *world) kiroTrust(t *testing.T) []string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(w.bin, "kiro-trust"))
	require.NoError(t, err)

	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// A Kiro run records the tools its workers may use. A resume that gives none keeps them, and one that gives others,
// by a flag, the environment or the config file, goes on with those and says so. Issue 7 is started by the first run,
// which Ctrl-C ends, and issue 8 by the resumed one.
func TestRun_KiroTrustToolsOnResume(t *testing.T) {
	tests := []struct {
		resumeEnv    *string
		name         string
		resumeFile   string
		wantOut      string
		wantChange   string
		startArgs    []string
		resumeArgs   []string
		wantFlags    []string
		wantRecorded []string
	}{
		{
			name: "a list is kept", startArgs: []string{"--kiro-trust-tools", "fs_read"},
			wantFlags: []string{"--trust-tools=fs_read", "--trust-tools=fs_read"}, wantRecorded: []string{`["fs_read"]`, `["fs_read"]`},
			wantOut: "agent: kiro\nkiro_trust_tools: fs_read\n",
		},
		{
			name: "no tools is kept", startArgs: []string{"--kiro-trust-tools="},
			wantFlags: []string{"--trust-tools=", "--trust-tools="}, wantRecorded: []string{`[]`, `[]`},
			wantOut: "agent: kiro\nkiro_trust_tools: (none)\n",
		},
		{
			name:      "all tools is kept",
			wantFlags: []string{"--trust-all-tools", "--trust-all-tools"}, wantRecorded: []string{"", ""},
			wantOut: "agent: kiro\nkiro_trust_tools: (all)\n",
		},
		{
			name: "a flag replaces it", startArgs: []string{"--kiro-trust-tools", "fs_read"},
			resumeArgs:   []string{"--kiro-trust-tools", "fs_read,fs_write"},
			wantFlags:    []string{"--trust-tools=fs_read", "--trust-tools=fs_read,fs_write"},
			wantRecorded: []string{`["fs_read"]`, `["fs_read","fs_write"]`},
			wantChange:   "kiro_trust_tools changes from fs_read to fs_read,fs_write.\n",
			wantOut:      "agent: kiro\nkiro_trust_tools: fs_read,fs_write\n",
		},
		{
			name: "the environment replaces it", startArgs: []string{"--kiro-trust-tools", "fs_read"}, resumeEnv: new(string),
			wantFlags: []string{"--trust-tools=fs_read", "--trust-tools="}, wantRecorded: []string{`["fs_read"]`, `[]`},
			wantChange: "kiro_trust_tools changes from fs_read to (none).\n",
			wantOut:    "agent: kiro\nkiro_trust_tools: (none)\n",
		},
		{
			name: "the config file replaces it", resumeFile: "kiro_trust_tools: [fs_read]\n",
			wantFlags: []string{"--trust-all-tools", "--trust-tools=fs_read"}, wantRecorded: []string{"", `["fs_read"]`},
			wantChange: "kiro_trust_tools changes from (all) to fs_read.\n",
			wantOut:    "agent: kiro\nkiro_trust_tools: fs_read\n",
		},
		{
			name: "all replaces a list", startArgs: []string{"--kiro-trust-tools", "fs_read"}, resumeArgs: []string{"--kiro-trust-tools", "all"},
			wantFlags: []string{"--trust-tools=fs_read", "--trust-all-tools"}, wantRecorded: []string{`["fs_read"]`, ""},
			wantChange: "kiro_trust_tools changes from fs_read to (all).\n",
			wantOut:    "agent: kiro\nkiro_trust_tools: (all)\n",
		},
		{
			name: "all replaces no tools", startArgs: []string{"--kiro-trust-tools="}, resumeArgs: []string{"--kiro-trust-tools", "all"},
			wantFlags: []string{"--trust-tools=", "--trust-all-tools"}, wantRecorded: []string{`[]`, ""},
			wantChange: "kiro_trust_tools changes from (none) to (all).\n",
			wantOut:    "agent: kiro\nkiro_trust_tools: (all)\n",
		},
		{
			name: "all on a run that trusts all says nothing", startArgs: []string{"--kiro-trust-tools", "all"},
			resumeArgs: []string{"--kiro-trust-tools", "all"},
			wantFlags:  []string{"--trust-all-tools", "--trust-all-tools"}, wantRecorded: []string{"", ""},
			wantOut: "agent: kiro\nkiro_trust_tools: (all)\n",
		},
		{
			name: "the same value says nothing", startArgs: []string{"--kiro-trust-tools", "fs_read"},
			resumeArgs: []string{"--kiro-trust-tools", "fs_read"},
			wantFlags:  []string{"--trust-tools=fs_read", "--trust-tools=fs_read"}, wantRecorded: []string{`["fs_read"]`, `["fs_read"]`},
			wantOut: "agent: kiro\nkiro_trust_tools: fs_read\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			kiroWorld(t, w)
			w.write(t, "", w.bin, "hold")

			// A worker still held when the test fails is let go, so that it ends before its files are removed.
			t.Cleanup(func() {
				_ = os.WriteFile(filepath.Join(w.bin, "release-7"), nil, 0o600)
				_ = os.WriteFile(filepath.Join(w.bin, "release-8"), nil, 0o600)

				time.Sleep(200 * time.Millisecond)
			})

			// First run: issue 7 is started, then Ctrl-C comes while its worker works.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var first output

			first.when(t, cancel, "#7 working\n")
			require.NoError(t, w.muster(ctx, &first, append([]string{"--agent", "kiro"}, tt.startArgs...)...))
			require.ErrorIs(t, ctx.Err(), context.Canceled, "the worker was never seen working")

			// Second run: the agent comes from the log, and the tools too unless they are given.
			if tt.resumeEnv != nil {
				t.Setenv("MUSTER_KIRO_TRUST_TOOLS", *tt.resumeEnv)
			}

			args := append([]string{"--no-merge=false"}, tt.resumeArgs...)
			if tt.resumeFile != "" {
				args = append(args, "--config", writeConfig(t, "c.yaml", tt.resumeFile))
			}

			w.write(t, "", w.bin, "release-7")
			w.write(t, "", w.bin, "release-8")

			var second output

			require.NoError(t, w.muster(t.Context(), &second, args...))
			assert.True(t, strings.HasSuffix(second.messages(), "Run finished: done\n"), second.messages())

			assert.Equal(t, tt.wantFlags, w.kiroTrust(t), "the worker of issue 7, then that of issue 8")
			assert.Equal(t, tt.wantRecorded, w.recordedTrust(t), "run_started, then run_resumed")
			// The agent line, the configuration and then, once the checks passed and right before the run goes on, the change.
			assert.Contains(t, second.messages(), "The run goes on with agent kiro, which it was started with.\nrepo: o/repo\n")
			assert.Contains(t, second.messages(), tt.wantOut)
			// With no tools, a warning follows that the workers may not read the skill.
			notes := tt.wantChange
			if strings.Contains(tt.wantOut, "(none)") {
				notes += "Warning: kiro_trust_tools has no fs_read, so the workers may not be able to read the skill they are to follow.\n"
			}

			assert.Regexp(t,
				`(?s)\nagent: kiro\nkiro_trust_tools: [^\n]*\n(?:[a-z_]+: [^\n]*\n)*`+regexp.QuoteMeta(notes)+`Resuming the run started at `,
				second.messages())

			if tt.wantChange == "" {
				assert.NotContains(t, second.messages(), "kiro_trust_tools changes")
			}

			status, err := statusCmd(t)
			require.NoError(t, err)
			assert.Contains(t, status, strings.TrimPrefix(tt.wantOut, "agent: kiro\n"))
		})
	}
}

// A resume that gives other tools and fails its startup checks changes nothing: it does not say that the tools
// change, records no run_resumed and starts no worker. The next resume that gives none goes on with the recorded tools.
func TestRun_KiroTrustToolsNotChangedWhenChecksFail(t *testing.T) {
	w := newWorld(t)
	kiroWorld(t, w)
	w.write(t, "", w.bin, "hold")

	// A worker still held when the test fails is let go, so that it ends before its files are removed.
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(w.bin, "release-7"), nil, 0o600)
		_ = os.WriteFile(filepath.Join(w.bin, "release-8"), nil, 0o600)

		time.Sleep(200 * time.Millisecond)
	})

	// First run: issue 7 is started, then Ctrl-C comes while its worker works.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var first output

	first.when(t, cancel, "#7 working\n")
	require.NoError(t, w.muster(ctx, &first, "--agent", "kiro", "--kiro-trust-tools", "fs_read"))
	require.ErrorIs(t, ctx.Err(), context.Canceled, "the worker was never seen working")

	// Second run: other tools are given, and kiro-cli is logged out.
	w.write(t, "", w.bin, "logged-out")

	var second output

	err := w.muster(t.Context(), &second, "--no-merge=false", "--kiro-trust-tools", "fs_read,fs_write")

	require.ErrorContains(t, err, "startup checks failed, nothing was started:\n")
	assert.Contains(t, second.String(), "agent: kiro\nkiro_trust_tools: fs_read,fs_write\n", "the configuration it would go on with")
	assert.NotContains(t, second.String(), "kiro_trust_tools changes")
	assert.Equal(t, []string{`["fs_read"]`}, w.recordedTrust(t), "run_started only")
	assert.Equal(t, []string{"--trust-tools=fs_read"}, w.kiroTrust(t), "the worker of issue 7 only")

	// Third run: logged in again and given no tools, it goes on with the recorded ones.
	require.NoError(t, os.Remove(filepath.Join(w.bin, "logged-out")))
	w.write(t, "", w.bin, "release-7")
	w.write(t, "", w.bin, "release-8")

	var third output

	require.NoError(t, w.muster(t.Context(), &third, "--no-merge=false"))
	assert.True(t, strings.HasSuffix(third.messages(), "Run finished: done\n"), third.messages())
	assert.NotContains(t, third.messages(), "kiro_trust_tools changes")
	assert.Equal(t, []string{`["fs_read"]`, `["fs_read"]`}, w.recordedTrust(t), "run_started, then run_resumed")
	assert.Equal(t, []string{"--trust-tools=fs_read", "--trust-tools=fs_read"}, w.kiroTrust(t))
}

// A Kiro run whose log was written before the tools were recorded trusts them all when it is resumed, and says so.
func TestRun_KiroOldLogTrustsAllTools(t *testing.T) {
	w := newWorld(t)
	kiroWorld(t, w)
	w.startedWith(t, `{"repo":"o/repo","permission_mode":"auto","agent":"kiro","parallel":1,"update_every":10,"idle_exit":0,"no_merge":true}`)

	var out output

	require.NoError(t, w.muster(t.Context(), &out, "--no-merge=false"))

	assert.Contains(t, out.messages(), "Resuming the run started at ")
	assert.Contains(t, out.messages(), "agent: kiro\nkiro_trust_tools: (all)\n")
	assert.NotContains(t, out.messages(), "kiro_trust_tools changes")
	assert.True(t, strings.HasSuffix(out.messages(), "Run finished: done\n"), out.messages())
	assert.Equal(t, []string{"--trust-all-tools", "--trust-all-tools"}, w.kiroTrust(t))
	assert.Equal(t, []string{"", ""}, w.recordedTrust(t))
}
