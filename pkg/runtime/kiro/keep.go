package kiro

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// Errors wrapped by the errors KeepNotes returns.
var (
	// ErrCopyDiffers means a copy of the notes does not have all that is in the notes.
	ErrCopyDiffers = workfiles.ErrCopyDiffers
	// ErrLinkOutside means the notes have a symbolic link to something that is not in them and may go with the worker.
	ErrLinkOutside = workfiles.ErrLinkOutside
	// ErrStillWorking means kiro-cli goes on after the result, or may do so, so the notes may not be complete.
	ErrStillWorking = errors.New("the worker is still working")
	// ErrAsksQuestion means the worker ended its turn with a question to the user.
	ErrAsksQuestion = errors.New("the worker asks a question")
)

// endWait is how long KeepNotes waits for kiro-cli to end its turn. The result is the last thing a worker writes, so
// little is left to do then.
const endWait = 2 * time.Minute

// KeepNotes copies the notes of a worker from its job directory, which RemoveWorker deletes, to implement-issue/<issue>
// in the git directory of the checkout. The job directory is found as RemoveWorker finds it: it is the one named after
// cmd.Worktree, whatever its job.json says, so that no notes are deleted that were not kept. The copy is made next to its final
// place, compared with the notes and only then put there, so a failure leaves nothing half done. Notes of an earlier
// worker that are in the way are renamed to <issue>.prev-<timestamp>. Once the job directory is gone, the notes kept
// before are found there.
//
// It first waits until kiro-cli has exited. It returns errors wrapping ErrStillWorking, also when it cannot tell
// whether kiro-cli has exited (see awaitExit), ErrAsksQuestion, ErrLinkOutside or ErrCopyDiffers. A cmd.Worktree that is not
// the name of a worktree is refused with an error wrapping ErrInvalidName before anything is touched.
func (r *Runtime) KeepNotes(ctx context.Context, cmd core.KeepNotes) (core.NotesKept, error) {
	if err := checkName(cmd.Worktree); err != nil {
		return core.NotesKept{}, err
	}

	// The job directory is the one RemoveWorker deletes, see locateWorker.
	dir, j, found, err := r.locateWorker(cmd.ID, cmd.Worktree)
	if err != nil {
		return core.NotesKept{}, err
	}

	if !found {
		return workfiles.Keep(r.gitDir, cmd, workfiles.Job{Gone: true}, r.now())
	}

	if err := r.awaitExit(ctx, dir, cmd.ID, &j); err != nil {
		return core.NotesKept{}, err
	}

	job, err := notesIn(dir, cmd.Issue, cmd.ID)
	if err != nil {
		return core.NotesKept{}, err
	}

	// A directory that does not name the worker's session and has no notes is what a removal that was cut short
	// leaves, maybe with the stream: when the worker's notes were kept before it, they are the worker's, as when the
	// directory is gone, and a question at the end of the stream was answered.
	if job.Notes == "" && j.SessionID != cmd.ID {
		kept, err := workfiles.Keep(r.gitDir, cmd, workfiles.Job{Gone: true}, r.now())
		if err != nil || kept.Outcome == core.NotesAlreadyKept {
			return kept, err
		}
	}

	if err := asksQuestion(dir, cmd.Issue); err != nil {
		return core.NotesKept{}, err
	}

	return workfiles.Keep(r.gitDir, cmd, job, r.now())
}

// awaitExit waits until the kiro-cli of the worker with the session id, whose job in the job directory dir is j, has
// exited, for up to endWait: the process of the job, or one that resumes the session, as the user does to answer it,
// also when the job does not name it (see kiroRunsSure). It does not guess: while the processes cannot be listed (see
// kiroRunsSure), a kiro-cli may run that still writes the notes, so it waits as when one runs. It returns an error
// wrapping ErrStillWorking when kiro-cli still runs after the wait, or when it still cannot tell then, and ctx.Err()
// when ctx is canceled first.
func (r *Runtime) awaitExit(ctx context.Context, dir, id string, j *job) error {
	for until := r.now().Add(r.endWait); ; {
		pid, running, err := r.kiroRunsSure(ctx, dir, id, j)

		switch {
		case err != nil && ctx.Err() != nil:
			return ctx.Err()
		case err == nil && !running:
			return nil
		case !r.now().Before(until) && err != nil:
			return fmt.Errorf("%w, or may be: the notes in %s are not kept: %w", ErrStillWorking, dir, err)
		case !r.now().Before(until):
			return fmt.Errorf("%w: kiro-cli (pid %d) still runs for %s after %s", ErrStillWorking, pid, dir, r.endWait)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.poll):
		}
	}
}

// asksQuestion returns an error wrapping ErrAsksQuestion when the last message of the worker in the job directory dir,
// whose kiro-cli has exited, asks the user something, unless the worker's result about issue is newer than the stream:
// the user answered in the resumed session, which writes no stream, and the worker finished there.
func asksQuestion(dir string, issue int) error {
	stream := filepath.Join(dir, streamFile)

	end, finished, err := readFinish(stream, tailSize)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", stream, err)
	}

	if !finished || !end.isQuestion() {
		return nil
	}

	if answered(stream, filepath.Join(jobNotes(dir, issue), workfiles.ResultFile)) {
		return nil
	}

	return ErrAsksQuestion
}

// answered reports whether the file result was written after the stream: a question at the end of the stream was
// answered then. A file that cannot be read says nothing.
func answered(stream, result string) bool {
	streamInfo, err := os.Stat(stream)
	if err != nil {
		return false
	}

	resultInfo, err := os.Stat(result)
	if err != nil {
		return false
	}

	return resultInfo.ModTime().After(streamInfo.ModTime())
}
