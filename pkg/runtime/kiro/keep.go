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
	// ErrStillWorking means kiro-cli goes on after the result, so the notes may not be complete.
	ErrStillWorking = errors.New("the worker is still working")
	// ErrAsksQuestion means the worker ended its turn with a question to the user.
	ErrAsksQuestion = errors.New("the worker asks a question")
)

// endWait is how long KeepNotes waits for kiro-cli to end its turn. The result is the last thing a worker writes, so
// little is left to do then.
const endWait = 2 * time.Minute

// KeepNotes copies the notes of a worker from its job directory, which RemoveWorker deletes, to implement-issue/<issue>
// in the git directory of the checkout. The copy is made next to its final place, compared with the notes and only then
// put there, so a failure leaves nothing half done. Notes of an earlier worker that are in the way are renamed to
// <issue>.prev-<timestamp>. Once the job directory is gone, the notes kept before are found there.
//
// It first waits until kiro-cli has exited. It returns errors wrapping ErrStillWorking, ErrAsksQuestion, ErrLinkOutside
// or ErrCopyDiffers.
func (r *Runtime) KeepNotes(ctx context.Context, cmd core.KeepNotes) (core.NotesKept, error) {
	kept := core.NotesKept{Issue: cmd.Issue, ID: cmd.ID}

	dir, j, found, err := r.locate(cmd.ID, "")
	if err != nil {
		return core.NotesKept{}, err
	}

	if found {
		if err := r.awaitEnd(ctx, dir, cmd.Issue, &j); err != nil {
			return core.NotesKept{}, err
		}
	}

	src, err := r.notesDir(cmd.Issue, cmd.ID, "", cmd.RequestedAt)
	if err != nil {
		return core.NotesKept{}, err
	}

	if src == "" {
		kept.Outcome = core.NotesNone

		return kept, nil
	}

	dest := workfiles.KeptNotes(r.gitDir, cmd.Issue)
	kept.Dir = dest

	// The job directory is left as it is, so a repeated call finds the notes there again. A destination that cannot be
	// read is like one with other notes: it is renamed.
	if src == dest || workfiles.HoldsTree(dest, src) == nil {
		kept.Outcome = core.NotesAlreadyKept

		return kept, nil
	}

	if err := workfiles.CopyNotes(src, dest, r.now()); err != nil {
		return core.NotesKept{}, err
	}

	kept.Outcome, kept.From = core.NotesCopied, src

	return kept, nil
}

// awaitEnd waits until the kiro-cli of the job j in the job directory dir has exited, for up to endWait: the process of
// the job, or one that resumes its session, as the user does to answer it (see processes.kiro). It returns an error
// wrapping ErrAsksQuestion when the worker's last message asks the user something, unless the worker's result about
// issue is newer than the stream: the user answered in the resumed session, which writes no stream, and the worker
// finished there. It returns ErrStillWorking when kiro-cli still runs after the wait.
func (r *Runtime) awaitEnd(ctx context.Context, dir string, issue int, j *job) error {
	for until := r.now().Add(r.endWait); r.running(ctx, dir, j); {
		if !r.now().Before(until) {
			return ErrStillWorking
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.poll):
		}
	}

	stream := filepath.Join(dir, streamFile)

	end, err := readFinish(stream, tailSize)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", stream, err)
	}

	if end == nil || !end.isQuestion() {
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
