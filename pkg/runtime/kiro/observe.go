package kiro

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// ObserveWorkers reports the result of every worker that wrote one and the state of the others, from their job
// directories: a worker whose kiro-cli runs is working; one whose kiro-cli is gone ended its turn, with a question, with
// nothing more to do, or with a failure; one without a job directory, or whose job names another session, is gone.
// Workers whose job cannot be read are left out, next to an error that wraps core.ErrWorkersUnreadable when that is so
// for all of them.
func (r *Runtime) ObserveWorkers(ctx context.Context, workers []core.Worker) ([]core.Observation, error) {
	var (
		obs  []core.Observation
		errs []error
	)

	var procs processes
	if len(workers) > 0 {
		procs = r.processes(ctx)
	}

	for i := range workers {
		w := &workers[i]

		o, err := r.observeOne(w, &procs)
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

// observeOne returns the result of w or, while there is none, its state, with procs the processes that run. They were
// listed before the result is read, so that a result written just before kiro-cli exited is never missed. A kiro-cli
// that resumes the session of w, as the user does to answer it, counts as w working.
func (r *Runtime) observeOne(w *core.Worker, procs *processes) (core.Observation, error) {
	dir, j, found, err := r.locate(w.ID, w.Worktree)
	if err != nil {
		return core.Observation{}, err
	}

	running := false
	if found {
		_, running = procs.kiro(dir, r.jobWorktree(dir), &j)
	}

	result, reported, err := r.result(w)
	if err != nil {
		return core.Observation{}, err
	}

	if reported {
		return core.Observation{Finished: &result}, nil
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

	end, finished, err := readFinish(stream, tailSize)
	if err != nil {
		return core.Observation{}, fmt.Errorf("failed to read %s: %w", stream, err)
	}

	switch {
	case !finished:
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
		result, found, err := r.result(&workers[i])

		switch {
		case err != nil:
			errs = append(errs, err)
		case found:
			results = append(results, result)
		}
	}

	return results, errors.Join(errs...)
}

// notesJob says where the notes of the worker with the session id about issue are, whose worktree is called worktree: in
// its job directory while locate finds it and it has some.
func (r *Runtime) notesJob(issue int, id, worktree string) (workfiles.Job, error) {
	dir, _, found, err := r.locate(id, worktree)
	if err != nil {
		return workfiles.Job{}, err
	}

	if !found {
		return workfiles.Job{Gone: true}, nil
	}

	return notesIn(dir, issue, id)
}

// notesIn says where the notes about issue of the worker with the session id are in its job directory dir, which
// exists: there when it has some.
func notesIn(dir string, issue int, id string) (workfiles.Job, error) {
	notes := jobNotes(dir, issue)

	ok, err := workfiles.HasFiles(notes, time.Time{})
	if err != nil {
		return workfiles.Job{}, fmt.Errorf("failed to read the notes of session %s: %w", id, err)
	}

	if !ok {
		return workfiles.Job{}, nil
	}

	return workfiles.Job{Notes: notes}, nil
}

// result returns the result that w reported, and false when there is none yet. Which result counts is for
// workfiles.Result to say.
func (r *Runtime) result(w *core.Worker) (result core.WorkerFinished, found bool, err error) {
	job, err := r.notesJob(w.Issue, w.ID, w.Worktree)
	if err != nil {
		return core.WorkerFinished{}, false, err
	}

	return workfiles.Result(r.gitDir, w, job)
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
