package kiro

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// Errors wrapped by the errors RemoveWorker returns.
var (
	// ErrStillRunning means kiro-cli still runs in the worktree.
	ErrStillRunning = errors.New("kiro-cli still runs")
	// ErrUncommitted means the worktree has changes that are not committed.
	ErrUncommitted = errors.New("uncommitted changes")
	// ErrUnpushed means the worktree has commits that are on no remote and not in the worker's merged pull request.
	ErrUnpushed = errors.New("commits that are not pushed")
	// ErrWorktreeLeft means git reported success but the worktree or the job directory is still there.
	ErrWorktreeLeft = errors.New("the worktree or the job directory is left")
)

// commitID matches the id of a commit, whole or abbreviated, as git and GitHub write it.
var commitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// removeTimeout limits the git commands that remove a worktree.
const removeTimeout = 2 * time.Minute

// RemoveWorker removes the worktree and the job directory of a worker whose kiro-cli has exited, and the local branch of
// the worktree, whose commits are all on a remote or in the merged pull request then. A worker that is gone already is
// not removed again. Work that exists only in the worktree, changes that are not committed or commits that are not
// pushed, stops the removal, with an error wrapping ErrUncommitted or ErrUnpushed: muster never forces it. The error of
// commits that are not pushed names the commands that remove the worker by hand and keep its branch. The commits
// that cmd.MergedHead holds, the head of the worker's merged pull request, are merged and do not count as not pushed,
// also when the branch is gone from the remote. A head that is empty, not a commit id or not in the repository is
// ignored. It returns an error wrapping ErrStillRunning
// when kiro-cli still runs, also one that resumes the session of the worker (see processes.kiro), and one wrapping
// ErrWorktreeLeft when git left something. When it cannot tell whether a kiro-cli runs for the worker, as when the
// processes cannot be listed (see kiroRunsSure), it removes nothing and returns an error. The processes are looked at
// the same way when the job directory is gone but the worktree is left, as when the job directory was deleted by hand:
// a kiro-cli that runs in the worktree or resumes the session stops the removal then too. A cmd.Worktree that is not the
// name of a worktree is refused with an error wrapping ErrInvalidName before anything is touched.
func (r *Runtime) RemoveWorker(ctx context.Context, cmd core.RemoveWorker) error {
	if err := checkName(cmd.Worktree); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()

	path := r.worktreePath(cmd.Worktree)

	// The job directory is the one KeepNotes kept the notes of, see locateWorker.
	dir, j, found, err := r.locateWorker(cmd.ID, cmd.Worktree)
	if err != nil {
		return err
	}

	switch {
	case found:
		if err := r.refuseWhileRunning(ctx, dir, cmd.ID, &j, path); err != nil {
			return err
		}
	case !workfiles.IsGone(path):
		// The job directory is gone, as when it was deleted by hand, but a session the user opened in the worktree may
		// still run there: the look at the processes is as strict as for a job that is found.
		if err := r.refuseWhileRunning(ctx, r.jobDir(cmd.Worktree), cmd.ID, &job{}, path); err != nil {
			return err
		}
	}

	if !workfiles.IsGone(path) {
		if err := r.removeWorktree(ctx, path, dir, cmd.MergedHead); err != nil {
			return err
		}
	}

	if found {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("failed to remove the job directory %s: %w", dir, err)
		}
	}

	for _, left := range []string{path, dir} {
		if left != "" && !workfiles.IsGone(left) {
			return fmt.Errorf("%w: %s", ErrWorktreeLeft, left)
		}
	}

	return nil
}

// refuseWhileRunning returns an error when the kiro-cli of the worker with the session id, whose job in the job
// directory dir is j, or one in its worktree at path, runs, see kiroRunsSure: one wrapping ErrStillRunning, or
// ctx.Err() when ctx was canceled meanwhile, or one that says that nothing is removed when it cannot tell. dir need not
// exist. The removal must not guess: a job whose process id is not recorded, that has no job.json or no job directory,
// has nothing but the list of the processes to say that its kiro-cli runs.
func (r *Runtime) refuseWhileRunning(ctx context.Context, dir, id string, j *job, path string) error {
	pid, running, err := r.kiroRunsSure(ctx, dir, id, j)

	switch {
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return fmt.Errorf("cannot tell whether kiro-cli still runs in %s, nothing is removed: %w", path, err)
	case running:
		return fmt.Errorf("%w (pid %d) in %s", ErrStillRunning, pid, path)
	}

	return nil
}

// removeWorktree removes the worktree at path, and its branch, unless it has work that is on no remote. The commits
// that mergedHead holds, the head of the worker's merged pull request, are not such work. The error of commits that are
// not pushed names the commands that remove the worktree and the job directory dir, "" when there is none, by hand.
func (r *Runtime) removeWorktree(ctx context.Context, path, dir, mergedHead string) error {
	status, err := r.git(ctx, path, "status", "--porcelain")
	if err != nil {
		return fmt.Errorf("failed to check %s for uncommitted changes: %w", path, err)
	}

	if strings.TrimSpace(status) != "" {
		return fmt.Errorf("%w in %s: commit and push them, or remove the worktree yourself", ErrUncommitted, path)
	}

	out, err := r.git(ctx, path, "branch", "--show-current")
	if err != nil {
		return fmt.Errorf("failed to read the branch of %s: %w", path, err)
	}

	branch := strings.TrimSpace(out)

	args := []string{"log", "--oneline", "HEAD", "--not", "--remotes"}
	if merged := r.mergedCommit(ctx, path, mergedHead); merged != "" {
		args = append(args, merged)
	}

	unpushed, err := r.git(ctx, path, args...)
	if err != nil {
		return fmt.Errorf("failed to check %s for commits that are not pushed: %w", path, err)
	}

	if s := strings.TrimSpace(unpushed); s != "" {
		commits := strings.Count(s, "\n") + 1

		return fmt.Errorf("%w: %d on %s in %s: push them, or remove the worktree yourself: %s", ErrUnpushed, commits,
			orDetached(branch), path, r.removeByHand(path, dir))
	}

	if _, err := r.git(ctx, r.dir, "worktree", "remove", path); err != nil {
		return fmt.Errorf("failed to remove the worktree %s: %w", path, err)
	}

	// Every commit of the branch is on a remote or in the merged pull request, so deleting it loses nothing. A branch that
	// is left is only clutter.
	if branch != "" {
		if _, err := r.git(ctx, r.dir, "branch", "-D", branch); err != nil {
			slog.Warn("Branch of a removed worker not deleted", slog.String("branch", branch), slog.Any("error", err))
		}
	}

	return nil
}

// mergedCommit returns head when the commits it holds may be left out of the check for commits that are not pushed: it
// is a commit id, so that git never reads it as an option, and the repository of the worktree at path has that commit.
// It returns "" otherwise, also when git fails, and the check is as strict as without a merged head then.
func (r *Runtime) mergedCommit(ctx context.Context, path, head string) string {
	if !commitID.MatchString(head) {
		return ""
	}

	if _, err := r.git(ctx, path, "cat-file", "-e", head+"^{commit}"); err != nil {
		return ""
	}

	return head
}

// removeByHand returns the commands that remove the worktree at path and the job directory dir, "" when there is none,
// and keep the branch of the worktree. They run from any directory, and the paths are quoted for a POSIX shell.
func (r *Runtime) removeByHand(path, dir string) string {
	cmd := "git -C " + shellWord(r.dir) + " worktree remove " + shellWord(path)
	if dir == "" {
		return cmd
	}

	return cmd + " && rm -r " + shellWord(dir)
}

// plainWord matches a word that a POSIX shell takes as it is.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)

// shellWord returns s as one word for a POSIX shell: as it is when that is safe, else in single quotes.
func shellWord(s string) string {
	if plainWord.MatchString(s) {
		return s
	}

	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// orDetached returns the branch, or says that there is none.
func orDetached(branch string) string {
	if branch == "" {
		return "a detached HEAD"
	}

	return "branch " + branch
}
