package kiro

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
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
	// ErrUnpushed means the worktree has commits that are on no remote.
	ErrUnpushed = errors.New("commits that are not pushed")
	// ErrWorktreeLeft means git reported success but the worktree or the job directory is still there.
	ErrWorktreeLeft = errors.New("the worktree or the job directory is left")
)

// removeTimeout limits the git commands that remove a worktree.
const removeTimeout = 2 * time.Minute

// RemoveWorker removes the worktree and the job directory of a worker whose kiro-cli has exited, and the local branch of
// the worktree, whose commits are all on a remote then. A worker that is gone already is not removed again. Work that
// exists only in the worktree, changes that are not committed or commits that are not pushed, stops the removal, with
// an error wrapping ErrUncommitted or ErrUnpushed: muster never forces it. It returns an error wrapping ErrStillRunning
// when kiro-cli still runs, also one that resumes the session of the worker (see processes.kiro), and one wrapping ErrWorktreeLeft when git left something.
func (r *Runtime) RemoveWorker(ctx context.Context, cmd core.RemoveWorker) error {
	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()

	path := r.worktreePath(cmd.Worktree)

	dir, j, found, err := r.locate(cmd.ID, cmd.Worktree)
	if err != nil {
		return err
	}

	// A job directory of the worktree that does not name the worker's session, as when its job.json lacks the id and
	// the stream does not give one, is the worker's all the same: it is checked and removed with the worktree.
	if !found && cmd.Worktree != "" && !workfiles.IsGone(r.jobDir(cmd.Worktree)) {
		dir, found = r.jobDir(cmd.Worktree), true
		j, _ = readJob(dir) // a job that cannot be read is still found running by its directory
	}

	if found {
		if pid, ok := r.kiroRuns(ctx, dir, &j); ok {
			return fmt.Errorf("%w (pid %d) in %s", ErrStillRunning, pid, path)
		}
	}

	if !workfiles.IsGone(path) {
		if err := r.removeWorktree(ctx, path); err != nil {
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

// removeWorktree removes the worktree at path, and its branch, unless it has work that is on no remote.
func (r *Runtime) removeWorktree(ctx context.Context, path string) error {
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

	unpushed, err := r.git(ctx, path, "log", "--oneline", "HEAD", "--not", "--remotes")
	if err != nil {
		return fmt.Errorf("failed to check %s for commits that are not pushed: %w", path, err)
	}

	if s := strings.TrimSpace(unpushed); s != "" {
		commits := strings.Count(s, "\n") + 1

		return fmt.Errorf("%w: %d on %s in %s: push them, or remove the worktree yourself", ErrUnpushed, commits,
			orDetached(branch), path)
	}

	if _, err := r.git(ctx, r.dir, "worktree", "remove", path); err != nil {
		return fmt.Errorf("failed to remove the worktree %s: %w", path, err)
	}

	// Every commit of the branch is on a remote, so deleting it loses nothing. A branch that is left is only clutter.
	if branch != "" {
		if _, err := r.git(ctx, r.dir, "branch", "-D", branch); err != nil {
			slog.Warn("Branch of a removed worker not deleted", slog.String("branch", branch), slog.Any("error", err))
		}
	}

	return nil
}

// orDetached returns the branch, or says that there is none.
func orDetached(branch string) string {
	if branch == "" {
		return "a detached HEAD"
	}

	return "branch " + branch
}
