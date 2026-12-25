package kiro

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// PrepareFix writes the details of a fix to the notes of a finished worker in its job directory and sets its result.md
// aside, so that the worker counts as working again until it writes a new one. It returns the absolute path of the
// details. It first waits, for up to endWait, until no kiro-cli runs for the worker, as one that still works would not
// get the message; nothing is written before. It is safe to repeat: a result that is not there any more was set aside
// before. The job directory is the one named after cmd.Worktree, see locate.
//
// Its errors wrap core.ErrNotSent; also core.ErrWorkerGone for a worker without a job that names its session and
// its worktree, or whose worktree is gone, as it can never be resumed, and ErrBusy when kiro-cli still runs after the wait.
//
//nolint:gocritic // hugeParam: the signature is core.Runtime's
func (r *Runtime) PrepareFix(ctx context.Context, cmd core.PrepareFix) (string, error) {
	for _, name := range []string{cmd.File, cmd.Aside} {
		if name == "" || name == workfiles.ResultFile || filepath.Base(name) != name || !filepath.IsLocal(name) {
			return "", fmt.Errorf("%w: invalid file name %q", core.ErrNotSent, name)
		}
	}

	dir, j, found, err := r.locate(cmd.ID, cmd.Worktree)

	switch {
	case err != nil:
		return "", fmt.Errorf("%w: %w", core.ErrNotSent, err)
	case !found:
		return "", fmt.Errorf("%w: %w: no job of session %s", core.ErrNotSent, core.ErrWorkerGone, cmd.ID)
	}

	// SendFix refuses such a job too, but the result would be set aside by then.
	if err := r.checkWorktree(cmd.ID, cmd.Worktree, &j); err != nil {
		return "", fmt.Errorf("%w: %w: %w", core.ErrNotSent, core.ErrWorkerGone, err)
	}

	if err := r.awaitIdle(ctx, dir, &j); err != nil {
		return "", fmt.Errorf("%w: %w", core.ErrNotSent, err)
	}

	notes := jobNotes(dir, cmd.Issue)
	if err := os.MkdirAll(notes, 0o750); err != nil {
		return "", fmt.Errorf("%w: failed to make the directory for the notes: %w", core.ErrNotSent, err)
	}

	path := filepath.Join(notes, cmd.File)
	if err := workfiles.WriteFileAtomic(path, cmd.Details); err != nil {
		return "", fmt.Errorf("%w: failed to write %s: %w", core.ErrNotSent, path, err)
	}

	if err := workfiles.MoveResult(notes, cmd.Aside, r.now()); err != nil {
		return "", fmt.Errorf("%w: %w", core.ErrNotSent, err)
	}

	return path, nil
}

// awaitIdle waits until no kiro-cli runs for the job j in the job directory dir, see processes.kiro, for up to endWait.
// It returns an error wrapping ErrBusy when one still runs then, also when the processes cannot be listed until then,
// and ctx.Err() when ctx is canceled first.
func (r *Runtime) awaitIdle(ctx context.Context, dir string, j *job) error {
	for until := r.now().Add(r.endWait); ; {
		pid, running, err := r.kiroRunsSure(ctx, dir, j.SessionID, j)

		switch {
		case err != nil && ctx.Err() != nil:
			return ctx.Err()
		case err == nil && !running:
			return nil
		case !r.now().Before(until) && err != nil:
			// Processes that cannot be listed may hide one that resumes the session: it counts as running.
			return fmt.Errorf("%w: %w", ErrBusy, err)
		case !r.now().Before(until):
			return fmt.Errorf("%w: kiro-cli (pid %d) still runs for session %s after %s", ErrBusy, pid, j.SessionID, r.endWait)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.poll):
		}
	}
}
