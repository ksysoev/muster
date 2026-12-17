package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// fakeClaudeScript is a claude that "runs" one worker at a time. Its files are in the directory of the script:
// calls gets one line per call, agents.json is the session list, and result, once a test writes it, is what the
// next worker without a result reports. rm removes the worker, unless the file refuse-rm says why not. %CONFIG% is Claude Code's configuration directory.
const fakeClaudeScript = `#!/bin/sh
cd "$(dirname "$0")" || exit 1
repo="$OLDPWD"
case "$1" in
agents)
  echo agents >> calls
  if [ -f result ] && [ -f issue ]; then
    n="$(cat issue)"
    dir="%CONFIG%/jobs/aaaa000$n/tmp/implement-issue/$n"
    [ -f "$dir/result.md" ] || { mkdir -p "$dir" && mv result "$dir/result.md"; }
    sed 's/"working"/"done","pid":1/' agents.json > list && mv list agents.json
  fi
  if [ -f agents.json ]; then cat agents.json; else echo '[]'; fi ;;
auth)
  echo auth >> calls
  echo '{"loggedIn":true,"authMethod":"claude.ai"}' ;;
--bg)
  echo "start $*" >> calls
  if [ -f refuse ]; then cat refuse >&2; exit 1; fi
  name="$5"; n="${name##*-}"
  echo "$n" > issue
  mkdir -p "$repo/.claude/worktrees/$3"
  echo '[{"id":"aaaa000'"$n"'","name":"'"$name"'","kind":"background","state":"working"}]' > agents.json
  echo "backgrounded · aaaa000$n · $name" ;;
rm)
  echo "rm $2" >> calls
  if [ -f refuse-rm ]; then cat refuse-rm >&2; exit 1; fi
  rm -rf "%CONFIG%/jobs/$2" "$repo/.claude/worktrees/issue-${2#aaaa000}" agents.json issue ;;
*)
  echo "unexpected $*" >> calls; exit 9 ;;
esac
`

// fakeGHScript answers what muster run asks gh about o/repo, which has the ready issues 7 and 8 and no milestone.
// Every pull request is in the state $FAKE_PR_STATE, open when that is not set.
const fakeGHScript = `case "$1 $2" in
"auth status") exit 0 ;;
"api user") echo me ;;
"api graphql") echo '{"data":{"repository":{"nameWithOwner":"o/repo","page":{"nodes":[{"number":8,"title":"Eight"},{"number":7,"title":"Seven"}]}}}}' ;;
pr\ view) [ "$3 $4 $5" = "40 --repo o/repo" ] && echo '{"state":"'"${FAKE_PR_STATE:-OPEN}"'","url":"https://github.com/o/repo/pull/40"}' ;;
*) echo "unexpected gh $*" >&2; exit 9 ;;
esac`

// world is everything "muster run" touches, faked: the programs in PATH and the directories.
type world struct {
	repo   string
	bin    string
	config string
	home   string
}

// newWorld makes a checkout of o/repo the current directory, puts a fake claude and gh in PATH and installs the skill.
func newWorld(t *testing.T) *world {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}

	originRepo(t, "git@github.com:o/repo.git")
	fakeGH(t, fakeGHScript)

	repo, err := os.Getwd()
	require.NoError(t, err)

	w := &world{repo: repo, bin: t.TempDir(), config: t.TempDir(), home: stateHome(t)}

	t.Setenv("CLAUDE_CONFIG_DIR", w.config)
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("PATH", w.bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	script := strings.ReplaceAll(fakeClaudeScript, "%CONFIG%", w.config)
	require.NoError(t, os.WriteFile(filepath.Join(w.bin, "claude"), []byte(script), 0o700)) //nolint:gosec // G306: the fake claude must be executable

	w.write(t, "x", w.config, "skills", "implement-issue", "SKILL.md")

	prev := pollInterval
	pollInterval = 10 * time.Millisecond

	t.Cleanup(func() { pollInterval = prev })

	return w
}

func (*world) write(t *testing.T, data string, elem ...string) {
	t.Helper()

	path := filepath.Join(elem...)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
}

// starts returns the calls that started a worker.
func (w *world) starts(t *testing.T) []string {
	t.Helper()

	return w.calls(t, "start ")
}

// calls returns the calls of claude that begin with prefix.
func (w *world) calls(t *testing.T, prefix string) []string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(w.bin, "calls"))
	if os.IsNotExist(err) {
		return nil
	}

	require.NoError(t, err)

	var calls []string

	for line := range strings.Lines(string(data)) {
		assert.NotContains(t, line, "unexpected")

		if strings.HasPrefix(line, prefix) {
			calls = append(calls, line)
		}
	}

	return calls
}

// muster runs "muster run --no-merge --yes" with args and ctx. A run that does not end is interrupted.
func (*world) muster(ctx context.Context, w *bytes.Buffer, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := InitCommand(BuildInfo{Version: "dev", AppName: "app"})
	cmd.SetOut(w)
	cmd.SetErr(w)
	cmd.SetArgs(append([]string{"run", "--no-merge", "--yes", "--log-level=error"}, args...))

	return cmd.ExecuteContext(ctx)
}

func TestRun_EndToEnd(t *testing.T) {
	w := newWorld(t)

	// First run: issue 7 is started, then Ctrl-C comes while its worker works.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	log := filepath.Join(store.RunDir(w.home, "o/repo", ""), store.LogFile)

	go func() {
		for ctx.Err() == nil {
			if data, err := os.ReadFile(log); err == nil && strings.Contains(string(data), string(core.EventWorkerObserved)) {
				cancel()
			}

			time.Sleep(10 * time.Millisecond)
		}
	}()

	var out bytes.Buffer

	require.NoError(t, w.muster(ctx, &out, "--rounds", "2", "--permission-mode", "manual"))
	require.ErrorIs(t, ctx.Err(), context.Canceled, "the worker was never seen working")
	assert.Contains(t, out.String(), "repo: o/repo\n")
	assert.Contains(t, out.String(), "Reminder: all sessions and their subagents share your plan's 5-hour and weekly limits")
	assert.Contains(t, out.String(),
		"#7 started: session repo-7 (aaaa0007) in .claude/worktrees/issue-7, look in with: claude attach aaaa0007\n#7 working\n")
	assert.Contains(t, out.String(), "Interrupted. Workers that still run keep going")

	starts := w.starts(t)
	require.Len(t, starts, 1)
	assert.Contains(t, starts[0], "--bg --worktree issue-7 --name repo-7 --permission-mode manual --append-system-prompt ")
	assert.True(t, strings.HasSuffix(starts[0], " /implement-issue https://github.com/o/repo/issues/7 2\n"), starts[0])
	assert.NotContains(t, starts[0], "--bare")

	status, err := statusCmd(t)
	require.NoError(t, err)
	assert.Contains(t, status, "(interrupted)")

	// Second run: the same worker is watched, and it is done. Its notes are kept and it is removed.
	w.write(t, "status: pr-open https://github.com/o/repo/pull/40 ci=green\n", w.bin, "result")
	out.Reset()

	require.NoError(t, w.muster(t.Context(), &out))
	assert.Contains(t, out.String(), "Resuming the run started at ")
	assert.Contains(t, out.String(), "#7 already has session repo-7 (aaaa0007)")

	kept := filepath.Join(w.gitDir(t), "implement-issue", "7")
	assert.Contains(t, out.String(), "#7 → https://github.com/o/repo/pull/40 (ci=green)\n"+
		"#7: notes kept in "+kept+"\n#7: worker aaaa0007 removed\nRun finished: done\n")
	assert.FileExists(t, filepath.Join(kept, "result.md"))
	assert.NoDirExists(t, filepath.Join(w.repo, ".claude", "worktrees", "issue-7"))
	assert.NoDirExists(t, filepath.Join(w.config, "jobs", "aaaa0007"))
	assert.NotContains(t, out.String(), "Reminder")
	assert.Len(t, w.starts(t), 1, "the worker is not started again")

	// Third run: issue 7 is handled, so issue 8 is next. Its worker gives up and stays.
	w.write(t, "status: stopped needs a decision\n", w.bin, "result")
	out.Reset()

	require.NoError(t, w.muster(t.Context(), &out))
	assert.Contains(t, out.String(), "#8 stopped: needs a decision — claude attach aaaa0008\nRun finished: done\n")
	assert.Len(t, w.starts(t), 2)
	assert.DirExists(t, filepath.Join(w.repo, ".claude", "worktrees", "issue-8"))
	assert.Equal(t, []string{"rm aaaa0007\n"}, w.calls(t, "rm "))

	// Fourth run: every issue had its worker.
	out.Reset()

	require.NoError(t, w.muster(t.Context(), &out))
	assert.Contains(t, out.String(), "Run finished: nothing ready\n")
	assert.Len(t, w.starts(t), 2)
}

// gitDir returns the git directory of the checkout as git prints it.
func (w *world) gitDir(t *testing.T) string {
	t.Helper()

	dir, err := gitCommonDir(t.Context(), w.repo)
	require.NoError(t, err)

	return dir
}

// A worker that cannot be cleaned up stays, the run goes on, and the next run tries again.
func TestRun_CleanupFails(t *testing.T) {
	prOpen := "status: pr-open https://github.com/o/repo/pull/40\n"
	job := func(w *world, elem ...string) string {
		return filepath.Join(append([]string{w.config, "jobs", "aaaa0007", "tmp"}, elem...)...)
	}

	tests := []struct {
		setup func(t *testing.T, w *world)
		fix   func(t *testing.T, w *world)
		want  func(w *world) string
		name  string
		rms   int // calls of claude rm before the fix
		final bool
	}{
		{
			name: "notes split",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, "x", job(w, "notes", "log.md"))
			},
			fix: func(t *testing.T, w *world) {
				t.Helper()
				require.NoError(t, os.RemoveAll(job(w, "notes")))
			},
			want: func(w *world) string {
				return "#7: notes not kept (notes split between " + job(w, "implement-issue", "7") + " and " + job(w, "notes") +
					"), worker aaaa0007 left in place\n"
			},
		},
		{
			name: "copy fails",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, "in the way", w.gitDir(t), "implement-issue")
			},
			fix: func(t *testing.T, w *world) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(w.gitDir(t), "implement-issue")))
			},
			want: func(*world) string { return "#7: notes not kept (failed to make the directory for the notes: " },
		},
		{
			name: "claude refuses",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, "worktree has unpushed commits", w.bin, "refuse-rm")
			},
			fix: func(t *testing.T, w *world) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(w.bin, "refuse-rm")))
			},
			want: func(*world) string {
				return "#7: worker aaaa0007 not removed (failed to remove session aaaa0007: claude rm aaaa0007 failed (exit 1): " +
					"worktree has unpushed commits)\n"
			},
			rms: 1,
		},
		{
			name: "pull request not found",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, "status: pr-open https://github.com/o/repo/pull/41", w.bin, "result")
			},
			fix: func(t *testing.T, w *world) {
				t.Helper()
				fakeGH(t, strings.ReplaceAll(strings.ReplaceAll(fakeGHScript, "pull/40", "pull/41"), `"40 --repo`, `"41 --repo`))
			},
			want: func(*world) string { return "#7: pull request not checked (failed to read the pull request: " },
		},
		{
			name: "pull request closed",
			setup: func(t *testing.T, _ *world) {
				t.Helper()
				t.Setenv("FAKE_PR_STATE", "CLOSED")
			},
			want: func(*world) string { return "#7: pull request is closed, worker aaaa0007 left in place\n" }, final: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.write(t, prOpen, w.bin, "result")
			tt.setup(t, w)

			worktree := filepath.Join(w.repo, ".claude", "worktrees", "issue-7")

			var out bytes.Buffer

			require.NoError(t, w.muster(t.Context(), &out))
			assert.Contains(t, out.String(), tt.want(w))
			assert.Contains(t, out.String(), "Run finished: done\n")
			assert.DirExists(t, worktree)
			assert.FileExists(t, job(w, "implement-issue", "7", "result.md"))
			assert.Len(t, w.calls(t, "rm "), tt.rms)

			// The next run works on issue 8, after the cleanup of issue 7.
			if tt.fix != nil {
				tt.fix(t, w)
			}

			w.write(t, "status: stopped enough", w.bin, "result")
			out.Reset()

			require.NoError(t, w.muster(t.Context(), &out))
			assert.Contains(t, out.String(), "#8 stopped: enough")

			if tt.final {
				assert.NotContains(t, out.String(), "#7")
				assert.DirExists(t, worktree)

				return
			}

			assert.Contains(t, out.String(), "#7: worker aaaa0007 removed\n")
			assert.NoDirExists(t, worktree)
			assert.FileExists(t, filepath.Join(w.gitDir(t), "implement-issue", "7", "result.md"))
		})
	}
}

func TestRun_WorktreeLeftBehind(t *testing.T) {
	w := newWorld(t)
	kept := filepath.Join(w.repo, ".claude", "worktrees", "issue-7", "work.txt")
	w.write(t, "precious", kept)
	w.write(t, "status: failed no network\n", w.bin, "result")

	var out bytes.Buffer

	require.NoError(t, w.muster(t.Context(), &out))
	assert.Regexp(t, `#7 not started: worktree \S+/issue-7 already exists, left from an earlier run\? muster leaves it alone`, out.String())
	assert.Contains(t, out.String(), "#8 failed: no network — claude attach aaaa0008\n")
	assert.FileExists(t, kept)
	assert.Len(t, w.starts(t), 1)
}

func TestRun_Refused(t *testing.T) {
	w := newWorld(t)
	w.write(t, "Workspace not trusted. Run `claude` in /x once and accept the trust prompt, then retry.", w.bin, "refuse")

	var out bytes.Buffer

	err := w.muster(t.Context(), &out)

	require.ErrorContains(t, err, "failed to start a worker for issue #7: workspace not trusted: run `claude` in ")
	assert.Contains(t, out.String(), "Run finished: worker not started\n")
	assert.Len(t, w.starts(t), 1, "issue 8 is not tried")
}

// Nothing may be started, and nothing recorded, while something a run needs is missing.
func TestRun_StartupChecks(t *testing.T) {
	tests := []struct {
		setup   func(t *testing.T, w *world)
		name    string
		wantErr []string
		args    []string
	}{
		{
			name: "every check at once",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				require.NoError(t, os.RemoveAll(filepath.Join(w.config, "skills")))
				w.write(t, "not a list", w.bin, "agents.json")
				fakeGH(t, "echo 'You are not logged into any GitHub hosts.' >&2; exit 1")
				t.Setenv("PATH", os.Getenv("PATH"))
			},
			wantErr: []string{
				"nothing was started", "unexpected output of claude agents --json", "run gh auth login",
				"skill implement-issue not found: install it in ",
			},
		},
		{
			name: "claude missing",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(w.bin, "claude")))

				gitPath, err := exec.LookPath("git")
				require.NoError(t, err)

				// Only the tools the test needs, so that an installed claude is not found.
				require.NoError(t, os.Symlink(gitPath, filepath.Join(w.bin, "git")))
				require.NoError(t, os.Symlink("/bin/sh", filepath.Join(w.bin, "sh")))
				fakeGH(t, fakeGHScript)
				t.Setenv("PATH", strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]+string(os.PathListSeparator)+w.bin)
			},
			wantErr: []string{"claude (Claude Code) not found in PATH: install it from "},
		},
		{
			name: "permission mode not allowed", args: []string{"--permission-mode", "bypassPermissions"},
			wantErr: []string{"must be one of auto, manual, acceptEdits, dontAsk"},
		},
		{name: "merging", args: []string{"--no-merge=false"}, wantErr: []string{"not implemented yet: pass --no-merge"}},
		{name: "parallel", args: []string{"--parallel", "2"}, wantErr: []string{"not implemented yet: use --parallel 1"}},
		{name: "another repository", args: []string{"o/other"}, wantErr: []string{"run muster from a local clone of o/other"}},
		{
			name: "another muster",
			setup: func(t *testing.T, w *world) {
				t.Helper()

				l, err := store.Open(store.RunDir(w.home, "o/repo", ""), systemClock{})
				require.NoError(t, err)
				t.Cleanup(func() { _ = l.Close() })
			},
			wantErr: []string{"run is in use by another muster process"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			if tt.setup != nil {
				tt.setup(t, w)
			}

			err := w.muster(t.Context(), &bytes.Buffer{}, tt.args...)

			require.Error(t, err)

			for _, want := range tt.wantErr {
				require.ErrorContains(t, err, want)
			}

			assert.Empty(t, w.starts(t))

			events, lerr := store.Load(filepath.Join(store.RunDir(w.home, "o/repo", ""), store.LogFile))
			require.NoError(t, lerr)
			assert.Empty(t, events)
		})
	}
}

func TestRun_APIKeyNeedsConfirmation(t *testing.T) {
	w := newWorld(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-secret")

	cmd := InitCommand(BuildInfo{Version: "dev", AppName: "app"})

	var out bytes.Buffer

	cmd.SetIn(strings.NewReader("\n"))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"run", "--no-merge", "--log-level=error"})

	require.ErrorContains(t, cmd.Execute(), "pass --yes")
	assert.Contains(t, out.String(), "ANTHROPIC_API_KEY in the environment")
	assert.NotContains(t, out.String(), "sk-secret")
	assert.Empty(t, w.starts(t))
}

// TestRunConfig_core checks that no setting is lost on the way to the log, except the notify command, which may hold
// a secret.
func TestRunConfig_core(t *testing.T) {
	rounds := 2
	cfg := runConfig{
		Rounds: &rounds, Repo: "o/r", Milestone: "v1", PermissionMode: "auto", NotifyCommand: "secret", Parallel: 1,
		UpdateEvery: 5, IdleExit: 6, NoMerge: true,
	}

	raw, err := json.Marshal(cfg.core())

	require.NoError(t, err)
	assert.JSONEq(t, `{"rounds":2,"repo":"o/r","milestone":"v1","permission_mode":"auto","parallel":1,"update_every":5,
		"idle_exit":6,"no_merge":true}`, string(raw))
}
