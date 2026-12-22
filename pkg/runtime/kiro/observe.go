package kiro

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// psTimeout limits a look at a process with ps.
const psTimeout = 10 * time.Second

// ObserveWorkers reports the result of every worker that wrote one and the state of the others, from their job
// directories: a worker whose kiro-cli runs is working; one whose kiro-cli is gone ended its turn, with a question, with
// nothing more to do, or with a failure; one without a job directory is gone. Workers whose job cannot be read are left
// out, next to an error that wraps core.ErrWorkersUnreadable when that is so for all of them.
func (r *Runtime) ObserveWorkers(ctx context.Context, workers []core.Worker) ([]core.Observation, error) {
	var (
		obs  []core.Observation
		errs []error
	)

	for i := range workers {
		w := &workers[i]

		o, err := r.observeOne(ctx, w)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to observe worker %s of issue #%d: %w", w.ID, w.Issue, err))

			continue
		}

		obs = append(obs, o)
	}

	err := errors.Join(errs...)
	if err != nil && len(obs) == 0 {
		err = fmt.Errorf("%w: %w", core.ErrWorkersUnreadable, err)
	}

	return obs, err
}

// observeOne returns the result of w or, while there is none, its state. The process is looked at before the result is
// read, so that a result written just before kiro-cli exited is never missed.
func (r *Runtime) observeOne(ctx context.Context, w *core.Worker) (core.Observation, error) {
	dir, j, found, err := r.locate(w.ID, w.Worktree)
	if err != nil {
		return core.Observation{}, err
	}

	running := found && r.alive(ctx, j.PID)

	result, err := r.result(w)
	if err != nil {
		return core.Observation{}, err
	}

	if result != nil {
		return core.Observation{Finished: result}, nil
	}

	o := core.WorkerObserved{Issue: w.Issue, ID: w.ID}

	switch {
	case !found:
		o.State, o.EndState = core.WorkerEnded, core.EndGone

		return core.Observation{Observed: o}, nil
	case running:
		notes := jobNotes(dir, w.Issue)
		if ok, _ := workfiles.HasFiles(notes, time.Time{}); !ok {
			notes = ""
		}

		o.State, o.Step, o.ActiveAt = core.WorkerWorking, workfiles.Step(notes), newest(filepath.Join(dir, streamFile), notes)

		return core.Observation{Observed: o}, nil
	}

	stream := filepath.Join(dir, streamFile)

	end, err := readFinish(stream, tailSize)
	if err != nil {
		return core.Observation{}, fmt.Errorf("failed to read %s: %w", stream, err)
	}

	switch {
	case end == nil:
		// kiro-cli was killed, or crashed, in the middle of its turn.
		o.State, o.EndState = core.WorkerEnded, core.EndFailed
	case end.isQuestion():
		o.State, o.BlockedOn, o.Ask, o.AskedAt = core.WorkerBlocked, core.BlockedOnQuestion, end.question(), newest(stream, "")
	case end.Status != statusSuccess:
		o.State, o.EndState = core.WorkerEnded, core.EndFailed
	default:
		// The turn ended without a result and nothing goes on in non-interactive mode.
		o.State, o.EndState = core.WorkerEnded, core.EndStopped
	}

	return core.Observation{Observed: o}, nil
}

// ReadResults reports the result of every worker that wrote one. It reads only the notes, never a process.
func (r *Runtime) ReadResults(_ context.Context, workers []core.Worker) ([]core.WorkerFinished, error) {
	var (
		results []core.WorkerFinished
		errs    []error
	)

	for i := range workers {
		result, err := r.result(&workers[i])

		switch {
		case err != nil:
			errs = append(errs, err)
		case result != nil:
			results = append(results, *result)
		}
	}

	return results, errors.Join(errs...)
}

// alive reports whether pid is a kiro-cli that runs. The command of the process is checked, so that a process that got
// the id of one that is gone is not taken for it. When ps cannot be run, the process counts as kiro-cli.
func (r *Runtime) alive(ctx context.Context, pid int) bool {
	if !processExists(pid) {
		return false
	}

	ctx, cancel := context.WithTimeout(ctx, psTimeout)
	defer cancel()

	out, err := r.runner.Run(ctx, "", "ps", []string{"-o", "command=", "-p", fmt.Sprint(pid)})

	var exitErr *CommandError

	switch {
	case errors.As(err, &exitErr):
		return false
	case err != nil:
		return true
	default:
		return strings.Contains(string(out.Stdout), kiroCLI)
	}
}

// notesDir returns the directory of the notes of the worker with the session id about issue, whose worktree is called
// worktree, or "" when there are none yet. since is when the worker was asked for. While the job directory of the
// worker exists it is the notes in there. Once it is gone it is the place in the git directory where KeepNotes puts
// them, if a file in it is not older than the worker: else they are an earlier worker's.
func (r *Runtime) notesDir(issue int, id, worktree string, since time.Time) (string, error) {
	dir, _, found, err := r.locate(id, worktree)
	if err != nil {
		return "", err
	}

	if found {
		notes := jobNotes(dir, issue)

		ok, err := workfiles.HasFiles(notes, time.Time{})
		if err != nil {
			return "", fmt.Errorf("failed to read the notes of session %s: %w", id, err)
		}

		if !ok {
			return "", nil
		}

		return notes, nil
	}

	kept := workfiles.KeptNotes(r.gitDir, issue)

	ok, err := workfiles.HasFiles(kept, since.Add(-startSlack))
	if err != nil {
		return "", fmt.Errorf("failed to read the kept notes of issue #%d: %w", issue, err)
	}

	if !ok {
		return "", nil
	}

	return kept, nil
}

// result returns the result that w reported, or nil when there is none yet. A result in the kept notes that was
// written before w was asked for is that of an earlier worker for the issue, whatever else is there, and one written
// before w was sent back to fix its pull request is the one that the fix is for.
func (r *Runtime) result(w *core.Worker) (*core.WorkerFinished, error) {
	dir, err := r.notesDir(w.Issue, w.ID, w.Worktree, w.RequestedAt)
	if err != nil || dir == "" {
		return nil, err
	}

	path := filepath.Join(dir, workfiles.ResultFile)

	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to read the result of session %s: %w", w.ID, err)
	}

	if dir == workfiles.KeptNotes(r.gitDir, w.Issue) && info.ModTime().Before(w.RequestedAt.Add(-startSlack)) {
		return nil, nil
	}

	if !w.Fix.StartedAt.IsZero() && info.ModTime().Before(w.Fix.StartedAt.Add(-startSlack)) {
		return nil, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read the result of session %s: %w", w.ID, err)
	}

	f, ok := workfiles.ParseResult(string(data))
	if !ok {
		return nil, nil
	}

	f.Issue, f.ID = w.Issue, w.ID

	return &f, nil
}

// newest returns the time of the newest of the file stream and the files in the directory notes, "" for none, or the
// zero time when there is none. What cannot be read says nothing.
func newest(stream, notes string) time.Time {
	var at time.Time

	if info, err := os.Stat(stream); err == nil {
		at = info.ModTime()
	}

	if notes == "" {
		return at
	}

	_ = filepath.WalkDir(notes, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil //nolint:nilerr // what cannot be read says nothing
		}

		if info, err := d.Info(); err == nil && info.ModTime().After(at) {
			at = info.ModTime()
		}

		return nil
	})

	return at
}
