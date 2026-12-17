package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"

	"github.com/ksysoev/muster/pkg/core"
)

// reporter tells the user what happens in a run, one line per event.
type reporter struct {
	w io.Writer
}

// event prints e, where s is the state after it. Events that say nothing new to the user print nothing.
func (r *reporter) event(e core.Event, s *core.State) { //nolint:gocritic // hugeParam: the signature is engine.Config's
	switch e.Type {
	case core.EventRunResumed:
		r.resumed(s)
	case core.EventRunFinished:
		if s.Run.FinishReason == core.ReasonInterrupted {
			r.line("Interrupted. Workers that still run keep going; run the same command again to resume.")

			return
		}

		r.line("Run finished: %s", s.Run.FinishReason)
	case core.EventWorkerStarting, core.EventWorkerStarted, core.EventWorkerStartFailed, core.EventWorkerObserved, core.EventWorkerFinished:
		var p struct {
			Kind   core.StartFailure `json:"kind"`
			Reason string            `json:"reason"`
			Issue  int               `json:"issue"`
		}

		if err := json.Unmarshal(e.Payload, &p); err != nil {
			slog.Warn("Event not shown", slog.String("type", string(e.Type)), slog.Any("error", err))

			return
		}

		// The state has no worker any more then.
		if p.Kind == core.StartFailedNoSession {
			r.line("#%d not started by the earlier run: %s", p.Issue, p.Reason)

			return
		}

		w := s.Workers[p.Issue]
		r.worker(&w)
	case core.EventPullRequestObserved, core.EventNotesKept, core.EventWorkerRemoved, core.EventWorkerRemoveFailed:
		if err := r.cleanup(&e, s); err != nil {
			slog.Warn("Event not shown", slog.String("type", string(e.Type)), slog.Any("error", err))
		}
	default:
	}
}

// resumed prints that an earlier run goes on and which workers it still has.
func (r *reporter) resumed(s *core.State) {
	r.line("Resuming the run started at %s", formatTime(s.Run.StartedAt))

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		w := s.Workers[issue]
		if w.Phase == core.PhaseStarting {
			r.line("#%d was being started, looking for its session (up to 2 minutes)", w.Issue)
		}

		if w.Active() && w.ID != "" {
			r.line("#%d already has session %s (%s), look in with: claude attach %s", w.Issue, w.Name, w.ID, w.ID)

			// Only changes are events, so a worker that waits already would not be mentioned again.
			if w.Phase == core.PhaseBlocked || w.Phase == core.PhaseIdle {
				r.worker(&w)
			}
		}
	}
}

// worker prints where w is now.
func (r *reporter) worker(w *core.Worker) {
	switch w.Phase {
	case core.PhaseStarting:
		r.line("#%d starting, this can take a minute", w.Issue)
	case core.PhaseStarted:
		r.line("#%d started: session %s (%s) in .claude/worktrees/%s, look in with: claude attach %s",
			w.Issue, w.Name, w.ID, w.Worktree, w.ID)
	case core.PhaseStartFailed:
		if w.StartFailure == core.StartFailedWorktreeExists {
			r.line("#%d not started: %s, left from an earlier run? muster leaves it alone", w.Issue, w.Reason)

			return
		}

		r.line("#%d not started: %s", w.Issue, w.Reason)
	case core.PhaseWorking:
		r.line("#%d working", w.Issue)
	case core.PhaseIdle:
		r.line("#%d idle with no result yet, it may wait for a background job or for you: claude attach %s", w.Issue, w.ID)
	case core.PhaseBlocked:
		r.line("#%d %s: claude attach %s", w.Issue, blockedText(w.BlockedOn), w.ID)
	case core.PhaseEnded:
		if w.EndState == core.EndGone {
			r.line("#%d ended without a result (%s)", w.Issue, w.EndState)

			return
		}

		r.line("#%d ended without a result (%s): claude attach %s", w.Issue, w.EndState, w.ID)
	case core.PhaseFinished:
		r.result(w)
	default:
	}
}

// result prints the result w reported.
func (r *reporter) result(w *core.Worker) {
	if w.Result.Status != core.ResultPROpen {
		r.line("#%d %s: %s — claude attach %s", w.Issue, w.Result.Status, w.Result.Reason, w.ID)

		return
	}

	ci := ""
	if w.Result.CI != "" {
		ci = " (ci=" + w.Result.CI + ")"
	}

	r.line("#%d → %s%s", w.Issue, w.Result.PRURL, ci)
}

// cleanup prints how e, a step of the cleanup of a finished worker, went. An open pull request is not mentioned again.
func (r *reporter) cleanup(e *core.Event, s *core.State) error {
	switch e.Type {
	case core.EventPullRequestObserved:
		var p core.PullRequestObserved
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}

		id := s.Workers[p.Issue].ID

		switch p.State {
		case core.PullRequestOpen:
		case core.PullRequestUnknown:
			r.line("#%d: pull request not checked (%s), worker %s left in place", p.Issue, p.Reason, id)
		default:
			r.line("#%d: pull request is %s, worker %s left in place", p.Issue, p.State, id)
		}
	case core.EventNotesKept:
		var p core.NotesKept
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}

		switch p.Outcome {
		case core.NotesFailed:
			r.line("#%d: notes not kept (%s), worker %s left in place", p.Issue, p.Reason, p.ID)
		case core.NotesNone:
			r.line("#%d: the worker left no notes", p.Issue)
		default:
			r.line("#%d: notes kept in %s", p.Issue, p.Dir)
		}
	case core.EventWorkerRemoved:
		var p core.WorkerRemoved
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}

		r.line("#%d: worker %s removed", p.Issue, p.ID)
	default:
		var p core.WorkerRemoveFailed
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}

		r.line("#%d: worker %s not removed (%s)", p.Issue, p.ID, p.Reason)
	}

	return nil
}

// blockedText says what a blocked worker needs.
func blockedText(on core.BlockedOn) string {
	switch on {
	case core.BlockedOnPermission:
		return "needs a permission"
	case core.BlockedOnQuestion:
		return "asks a question"
	default:
		return "waits in a dialog"
	}
}

// line prints one line. Much of it comes from the workers, so it is cleaned.
func (r *reporter) line(format string, args ...any) {
	_, _ = fmt.Fprintln(r.w, cleanText(fmt.Sprintf(format, args...)))
}
