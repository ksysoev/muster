package workfiles

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// slack allows for the times of muster's log and of the files being rounded differently.
const slack = time.Second

// Job is all a runtime says about where a worker's notes are. The zero value is a job directory that is there and has
// no notes in it.
type Job struct {
	// Notes is the directory in the job that has the worker's notes, "" when it has none.
	Notes string
	// Gone says that the job directory is gone, so the kept notes may be the worker's.
	Gone bool
}

// Result returns the result that w reported, and false when none counts: there is no ResultFile in the notes NotesDir
// returns, or it is blank. A result in the kept notes that was written before w was asked for is that of an earlier
// worker for the issue, whatever else is there, and one written before w was sent back to fix its pull request is the
// one that the fix is for. Neither counts. Of w it reads only Issue, ID, RequestedAt and Fix.StartedAt.
func Result(gitDir string, w *core.Worker, job Job) (result core.WorkerFinished, found bool, err error) {
	dir, err := notesDir(gitDir, w.Issue, w.RequestedAt, job)
	if err != nil || dir == "" {
		return core.WorkerFinished{}, false, err
	}

	path := filepath.Join(dir, ResultFile)

	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return core.WorkerFinished{}, false, nil
	}

	if err != nil {
		return core.WorkerFinished{}, false, fmt.Errorf("failed to read the result of session %s: %w", w.ID, err)
	}

	if dir == KeptNotes(gitDir, w.Issue) && info.ModTime().Before(w.RequestedAt.Add(-slack)) {
		return core.WorkerFinished{}, false, nil
	}

	if !w.Fix.StartedAt.IsZero() && info.ModTime().Before(w.Fix.StartedAt.Add(-slack)) {
		return core.WorkerFinished{}, false, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return core.WorkerFinished{}, false, fmt.Errorf("failed to read the result of session %s: %w", w.ID, err)
	}

	f, ok := ParseResult(string(data))
	if !ok {
		return core.WorkerFinished{}, false, nil
	}

	f.Issue, f.ID = w.Issue, w.ID

	return f, true, nil
}

// NotesDir returns the directory of the notes of w, the one Result reads from, or "" when there are none. It is the
// notes in the job while there are some. Without them it is nothing until the job directory is gone, because until then
// what is kept is from an earlier worker for the issue. Then it is the place in the git directory gitDir where Keep
// puts the notes, if a file in it is not older than the worker: else they are an earlier worker's too.
func NotesDir(gitDir string, w *core.Worker, job Job) (string, error) {
	return notesDir(gitDir, w.Issue, w.RequestedAt, job)
}

// notesDir returns the directory of the notes about issue of the worker that was asked for at requestedAt, as NotesDir
// describes it.
func notesDir(gitDir string, issue int, requestedAt time.Time, job Job) (string, error) {
	if job.Notes != "" {
		return job.Notes, nil
	}

	if !job.Gone {
		return "", nil
	}

	kept := KeptNotes(gitDir, issue)

	ok, err := HasFiles(kept, requestedAt.Add(-slack))
	if err != nil {
		return "", fmt.Errorf("failed to read the kept notes of issue #%d: %w", issue, err)
	}

	if !ok {
		return "", nil
	}

	return kept, nil
}

// Keep copies the notes of the worker that cmd names to the place in the git directory gitDir where they are kept,
// with CopyNotes and now as the time. A worker without notes gives NotesNone. Notes that are in the kept place, or
// whose tree the kept place holds already, give NotesAlreadyKept and are not copied. On an error it returns the zero
// core.NotesKept and what CopyNotes returned.
//
// It never waits and never deletes: the caller waits for the end of the worker's turn and only then says what job is.
func Keep(gitDir string, cmd core.KeepNotes, job Job, now time.Time) (core.NotesKept, error) {
	kept := core.NotesKept{Issue: cmd.Issue, ID: cmd.ID}

	src, err := notesDir(gitDir, cmd.Issue, cmd.RequestedAt, job)
	if err != nil {
		return core.NotesKept{}, err
	}

	if src == "" {
		kept.Outcome = core.NotesNone

		return kept, nil
	}

	dest := KeptNotes(gitDir, cmd.Issue)
	kept.Dir = dest

	// The job directory is left as it is, so a repeated call finds the notes there again, or only some of them when
	// its removal was cut short. A destination that cannot be read is like one with other notes: it is renamed.
	if src == dest || HoldsTree(dest, src) == nil {
		kept.Outcome = core.NotesAlreadyKept

		return kept, nil
	}

	if err := CopyNotes(src, dest, now); err != nil {
		return core.NotesKept{}, err
	}

	kept.Outcome, kept.From = core.NotesCopied, src

	return kept, nil
}
