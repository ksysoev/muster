package claude

import (
	"context"
	"errors"
	"fmt"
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

// asksPermission reports whether waitingFor, of a row of claude agents, asks the user to allow something.
func asksPermission(waitingFor string) bool {
	switch waitingFor {
	case "permission prompt", "sandbox request", "worker request", "goal proposal":
		return true
	default:
		return false
	}
}

// ObserveWorkers reports the result of every worker that wrote one and the state of the others. The sessions are
// listed before the notes are read, so a result written just before a session ended is never missed. When the list
// cannot be read, only the workers with a result are reported, next to the error.
func (r *Runtime) ObserveWorkers(ctx context.Context, workers []core.Worker) ([]core.Observation, error) {
	agents, listErr := r.agents(ctx)
	if listErr != nil {
		listErr = fmt.Errorf("%w: %w", core.ErrWorkersUnreadable, listErr)
	}

	errs := []error{listErr}

	var obs []core.Observation

	for i := range workers {
		w := &workers[i]

		result, found, err := r.result(w)

		switch {
		case err != nil:
			errs = append(errs, err)
		case found:
			obs = append(obs, core.Observation{Finished: &result})
		case listErr == nil:
			observed, err := r.observe(w, agents)
			if err != nil {
				errs = append(errs, err)

				continue
			}

			r.addProgress(&observed, w, agents)
			obs = append(obs, core.Observation{Observed: observed})
		}
	}

	return obs, errors.Join(errs...)
}

// ReadResults reports the result of every worker that wrote one. It reads only the notes, never the list of sessions.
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
		return r.observeStopped(&o, w, row)
	case stateFailed:
		o.State, o.EndState = core.WorkerEnded, core.EndFailed

		return o, nil
	case stateBlocked, stateDone:
		return r.observeWaiting(&o, w, row)
	default:
		o.State = core.WorkerWorking

		return o, nil
	}
}

// observeStopped returns the state of w, whose session was stopped, by the user or by muster to send it something. o
// names the worker and row is its row in the list of agents.
func (r *Runtime) observeStopped(o *core.WorkerObserved, w *core.Worker, row *agent) (core.WorkerObserved, error) {
	// A worker is stopped to send it an answer. When that went wrong, it still has its question and goes on
	// once the user attaches to it. An end is final, so a question that cannot be read right now is not taken for one.
	if w.Answer.Undelivered() || w.NotSent != "" {
		last, err := r.lastMessage(row.SessionID)
		if err != nil {
			return *o, err
		}

		if last.isQuestion() {
			return ask(o, core.BlockedOnQuestion, &last, last.question()), nil
		}
	}

	// Likewise a worker that muster may have stopped for a fix that did not reach it waits for the user to paste it.
	// One that muster did not stop was stopped by the user.
	if w.Fix.Failure != "" && !w.Fix.NotSent {
		o.State = core.WorkerIdle

		return *o, nil
	}

	o.State, o.EndState = core.WorkerEnded, core.EndStopped

	return *o, nil
}

// observeWaiting returns the state of w, whose session is blocked or done, so that it waits for something or ended. o
// names the worker and row is its row in the list of agents.
func (r *Runtime) observeWaiting(o *core.WorkerObserved, w *core.Worker, row *agent) (core.WorkerObserved, error) {
	last, err := r.lastMessage(row.SessionID)

	switch {
	case row.State == stateBlocked && row.WaitingFor != "":
		// The row alone says that the user is needed. Without the transcript only the time is missing.
		if err != nil {
			slog.Debug("Time of the prompt not known", slog.Any("error", err))
		}

		if !asksPermission(row.WaitingFor) {
			return ask(o, core.BlockedOnDialog, &last, r.prompt(w.ID, &last)), nil
		}

		o.Why = r.why(w)

		return ask(o, core.BlockedOnPermission, &last, r.prompt(w.ID, &last)), nil
	case err != nil:
		return *o, err
	case w.Fix.Failure != "" && last.Time.Before(w.Fix.StartedAt) && (row.PID != 0 || !w.Fix.NotSent):
		// The fix did not reach the worker, and what it said last is from before: it waits for the user to paste it.
		// Without its process and with nothing sent, the user stopped it.
		o.State = core.WorkerIdle

		return *o, nil
	case last.isQuestion():
		return ask(o, core.BlockedOnQuestion, &last, last.question()), nil
	case row.State == stateDone && row.PID == 0 && (w.Fix.Failure == "" || w.Fix.NotSent):
		// An idle session that is stopped stays done and only loses its process.
		o.State, o.EndState = core.WorkerEnded, core.EndStopped

		return *o, nil
	default:
		o.State = core.WorkerIdle

		return *o, nil
	}
}

// ask returns a copy of o as the observation of a worker that is blocked on what it asks in text, with last as its last message.
func ask(o *core.WorkerObserved, on core.BlockedOn, last *message, text string) core.WorkerObserved {
	asked := *o
	asked.State, asked.BlockedOn, asked.AskedAt, asked.Ask = core.WorkerBlocked, on, last.Time, shorten(text, maxAsk)

	return asked
}
