package claude

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/ksysoev/muster/pkg/core"
)

// States of a session as claude agents reports them. Any other state counts as working.
const (
	stateBlocked = "blocked"
	stateDone    = "done"
	stateStopped = "stopped"
	stateFailed  = "failed"
)

// permissionPrompts are the values of waitingFor that ask the user to allow something.
var permissionPrompts = []string{"permission prompt", "sandbox request", "worker request", "goal proposal"}

// ObserveWorkers reports the result of every worker that wrote one and the state of the others. The sessions are
// listed before the notes are read, so a result written just before a session ended is never missed. When the list
// cannot be read, only the workers with a result are reported, next to the error.
func (r *Runtime) ObserveWorkers(ctx context.Context, workers []core.Worker) ([]core.Observation, error) {
	agents, listErr := r.agents(ctx)
	errs := []error{listErr}

	var obs []core.Observation

	for i := range workers {
		w := &workers[i]

		result, err := r.result(w.Issue, w.ID)

		switch {
		case err != nil:
			errs = append(errs, err)
		case result != nil:
			obs = append(obs, core.Observation{Finished: result})
		case listErr == nil:
			observed, err := r.observe(w, agents)
			if err != nil {
				errs = append(errs, err)

				continue
			}

			obs = append(obs, core.Observation{Observed: observed})
		}
	}

	return obs, errors.Join(errs...)
}

// observe returns the state of w, which has no result, from its row in agents and its last message.
func (r *Runtime) observe(w *core.Worker, agents []agent) (core.WorkerObserved, error) {
	o := core.WorkerObserved{Issue: w.Issue, ID: w.ID}

	i := slices.IndexFunc(agents, func(a agent) bool { return a.ID == w.ID })
	if i < 0 || agents[i].State == "" {
		o.State, o.EndState = core.WorkerEnded, core.EndGone

		return o, nil
	}

	row := &agents[i]

	switch row.State {
	case stateStopped:
		o.State, o.EndState = core.WorkerEnded, core.EndStopped

		return o, nil
	case stateFailed:
		o.State, o.EndState = core.WorkerEnded, core.EndFailed

		return o, nil
	case stateBlocked, stateDone:
	default:
		o.State = core.WorkerWorking

		return o, nil
	}

	last, err := r.lastMessage(row.SessionID)

	switch {
	case row.State == stateBlocked && row.WaitingFor != "":
		// The row alone says that the user is needed. Without the transcript only the time is missing.
		if err != nil {
			slog.Debug("Time of the prompt not known", slog.Any("error", err))
		}

		o.BlockedOn = core.BlockedOnDialog
		if slices.Contains(permissionPrompts, row.WaitingFor) {
			o.BlockedOn = core.BlockedOnPermission
		}
	case err != nil:
		return o, err
	case last.isQuestion():
		o.BlockedOn = core.BlockedOnQuestion
	case row.State == stateDone && row.PID == 0:
		// An idle session that is stopped stays done and only loses its process.
		o.State, o.EndState = core.WorkerEnded, core.EndStopped

		return o, nil
	default:
		o.State = core.WorkerIdle

		return o, nil
	}

	o.State, o.AskedAt = core.WorkerBlocked, last.Time

	return o, nil
}
