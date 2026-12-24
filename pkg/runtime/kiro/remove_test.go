package kiro

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestRuntime_RemoveWorker(t *testing.T) {
	// commit makes a commit on the branch feat/7 of the worktree, which it creates when needed.
	commit := func(t *testing.T, worktree, file string) {
		t.Helper()

		if gitIn(t, worktree, "branch", "--show-current") != "feat/7" {
			gitIn(t, worktree, "switch", "-q", "-c", "feat/7")
		}

		writeFile(t, file, worktree, file)
		gitIn(t, worktree, "add", file)
		gitIn(t, worktree, "commit", "-q", "-m", file)
	}

	// mergedAndPruned makes a commit on feat/7 whose branch was pushed, deleted on the remote and pruned, as after a
	// squash merge that deletes the branch: the commit is on no remote ref then.
	mergedAndPruned := func(t *testing.T, _ *testRepo, worktree string) {
		t.Helper()
		commit(t, worktree, "change.txt")
		gitIn(t, worktree, "push", "-q", "origin", "feat/7")
		gitIn(t, worktree, "push", "-q", "origin", "--delete", "feat/7")
		gitIn(t, worktree, "fetch", "-q", "--prune", "origin")
		require.Empty(t, gitIn(t, worktree, "branch", "--remotes", "--list", "origin/feat/7"), "the remote branch is pruned")
	}

	head := func(t *testing.T, worktree string) string {
		t.Helper()

		return gitIn(t, worktree, "rev-parse", "HEAD")
	}

	tests := []struct {
		change     func(t *testing.T, tr *testRepo, worktree string)
		mergedHead func(t *testing.T, worktree string) string // nil means that no merged head is known
		want       error
		name       string
		wantText   string
		wantBranch string
	}{
		{name: "clean", change: func(*testing.T, *testRepo, string) {}},
		{
			name: "branch pushed",
			change: func(t *testing.T, _ *testRepo, worktree string) {
				t.Helper()
				gitIn(t, worktree, "switch", "-q", "-c", "feat/7")
				writeFile(t, "change", worktree, "change.txt")
				gitIn(t, worktree, "add", "change.txt")
				gitIn(t, worktree, "commit", "-q", "-m", "change")
				gitIn(t, worktree, "push", "-q", "origin", "feat/7")
			},
		},
		{
			name: "uncommitted changes",
			change: func(t *testing.T, _ *testRepo, worktree string) {
				t.Helper()
				writeFile(t, "new", worktree, "new.txt")
			},
			want: ErrUncommitted, wantText: "uncommitted changes in ",
		},
		{
			name: "unpushed commits",
			change: func(t *testing.T, _ *testRepo, worktree string) {
				t.Helper()
				gitIn(t, worktree, "switch", "-q", "-c", "feat/7")

				for _, f := range []string{"a.txt", "b.txt"} {
					writeFile(t, f, worktree, f)
					gitIn(t, worktree, "add", f)
					gitIn(t, worktree, "commit", "-q", "-m", f)
				}
			},
			want: ErrUnpushed, wantText: "commits that are not pushed: 2 on branch feat/7 in ", wantBranch: "feat/7",
		},
		{name: "merged and pruned", change: mergedAndPruned, mergedHead: head},
		{
			name: "merged and pruned, head not known", change: mergedAndPruned,
			want: ErrUnpushed, wantText: "commits that are not pushed: 1 on branch feat/7 in ", wantBranch: "feat/7",
		},
		{
			name:   "behind the merged head",
			change: func(*testing.T, *testRepo, string) {},
			mergedHead: func(t *testing.T, worktree string) string {
				t.Helper()
				commit(t, worktree, "a.txt")
				commit(t, worktree, "b.txt")

				merged := head(t, worktree)
				gitIn(t, worktree, "reset", "-q", "--hard", "HEAD~1")

				return merged
			},
		},
		{
			name:   "commits after the merged head",
			change: func(*testing.T, *testRepo, string) {},
			mergedHead: func(t *testing.T, worktree string) string {
				t.Helper()
				commit(t, worktree, "a.txt")

				merged := head(t, worktree)
				commit(t, worktree, "b.txt")

				return merged
			},
			want: ErrUnpushed, wantText: "commits that are not pushed: 1 on branch feat/7 in ", wantBranch: "feat/7",
		},
		{
			name: "merged head, uncommitted changes", change: mergedAndPruned,
			mergedHead: func(t *testing.T, worktree string) string {
				t.Helper()
				writeFile(t, "new", worktree, "new.txt")

				return head(t, worktree)
			},
			want: ErrUncommitted, wantText: "uncommitted changes in ", wantBranch: "feat/7",
		},
		{
			name: "merged head is an option of git", change: mergedAndPruned,
			mergedHead: func(*testing.T, string) string { return "--all" },
			want:       ErrUnpushed, wantText: "commits that are not pushed: 1 on branch feat/7 in ", wantBranch: "feat/7",
		},
		{
			name: "merged head is a ref and not a commit id", change: mergedAndPruned,
			mergedHead: func(*testing.T, string) string { return "feat/7" },
			want:       ErrUnpushed, wantText: "commits that are not pushed: 1 on branch feat/7 in ", wantBranch: "feat/7",
		},
		{
			name: "merged head not in the repository", change: mergedAndPruned,
			mergedHead: func(*testing.T, string) string { return strings.Repeat("0123456789", 4) },
			want:       ErrUnpushed, wantText: "commits that are not pushed: 1 on branch feat/7 in ", wantBranch: "feat/7",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			ref := tr.start(t, "done", "0")
			tr.awaitExit(t)

			worktree := tr.r.worktreePath("issue-7")
			tt.change(t, tr, worktree)

			cmd := core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"}
			if tt.mergedHead != nil {
				cmd.MergedHead = tt.mergedHead(t, worktree)
			}

			err := tr.r.RemoveWorker(t.Context(), cmd)

			if tt.want != nil {
				require.ErrorIs(t, err, tt.want)
				require.ErrorContains(t, err, tt.wantText+worktree)
				assert.DirExists(t, worktree, "nothing is removed")
				assert.DirExists(t, tr.r.jobDir("issue-7"), "nothing is removed")
				assert.Equal(t, tt.wantBranch, gitIn(t, worktree, "branch", "--show-current"))

				return
			}

			require.NoError(t, err)
			assert.NoDirExists(t, worktree)
			assert.NoDirExists(t, tr.r.jobDir("issue-7"))
			assert.NotContains(t, gitIn(t, tr.dir, "worktree", "list"), "issue-7")
			assert.Empty(t, gitIn(t, tr.dir, "branch", "--list", "feat/7"), "the local branch is deleted")

			// Removing it again is fine.
			require.NoError(t, tr.r.RemoveWorker(t.Context(), cmd))
		})
	}
}

// A worker whose merged pull request is on no remote any more and whose merged head is not known is not removed, and
// the error names the commands that remove it by hand.
func TestRuntime_RemoveWorker_ByHand(t *testing.T) {
	tr := newTestRepo(t)
	ref := tr.start(t, "done", "0")
	tr.awaitExit(t)

	worktree := tr.r.worktreePath("issue-7")
	gitIn(t, worktree, "switch", "-q", "-c", "feat/7")
	writeFile(t, "change", worktree, "change.txt")
	gitIn(t, worktree, "add", "change.txt")
	gitIn(t, worktree, "commit", "-q", "-m", "change")
	gitIn(t, worktree, "push", "-q", "origin", "feat/7")
	gitIn(t, worktree, "push", "-q", "origin", "--delete", "feat/7")
	gitIn(t, worktree, "fetch", "-q", "--prune", "origin")

	err := tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})

	require.ErrorIs(t, err, ErrUnpushed)
	require.ErrorContains(t, err,
		"remove the worktree yourself: git -C "+tr.r.dir+" worktree remove "+worktree+" && rm -r "+tr.r.jobDir("issue-7"))
	assert.DirExists(t, worktree, "nothing is removed")
}

func TestShellWord(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain path", in: "/repo/.muster/worktrees/issue-7", want: "/repo/.muster/worktrees/issue-7"},
		{name: "space", in: "/Users/me/My Projects/repo", want: "'/Users/me/My Projects/repo'"},
		{name: "single quote", in: "/it's", want: `'/it'\''s'`},
		{name: "metacharacters", in: "/a;rm -rf $HOME", want: "'/a;rm -rf $HOME'"},
		{name: "empty", in: "", want: "''"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, shellWord(tt.in))
		})
	}
}

func TestRuntime_RemoveWorker_StillRunning(t *testing.T) {
	tr := newTestRepo(t)
	ref := tr.start(t, "working", "30")

	err := tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})

	require.ErrorIs(t, err, ErrStillRunning)
	assert.DirExists(t, tr.r.worktreePath("issue-7"))
	assert.DirExists(t, tr.r.jobDir("issue-7"))
}

// A job directory whose job.json lacks the session id, and whose stream does not give it, is removed with the worktree.
func TestRuntime_RemoveWorker_NoSessionID(t *testing.T) {
	tr := newTestRepo(t)
	ref := tr.start(t, "done", "0")
	tr.awaitExit(t)

	dir := tr.r.jobDir("issue-7")
	j, err := readJob(dir)
	require.NoError(t, err)

	j.SessionID = ""
	require.NoError(t, writeJob(dir, &j))
	require.NoError(t, os.WriteFile(filepath.Join(dir, streamFile), nil, 0o600))

	require.NoError(t, tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"}))
	assert.NoDirExists(t, tr.r.worktreePath("issue-7"))
	assert.NoDirExists(t, dir)
}
