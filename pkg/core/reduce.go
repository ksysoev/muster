package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

// ErrInvalidEvent is wrapped by every error Reduce returns: the event cannot be applied to the state.
var ErrInvalidEvent = errors.New("invalid event")

// Reduce applies event e to state s and returns the new state and the commands to execute.
// It is pure: it does no I/O, reads no clock, uses no randomness and does not modify s.
// It returns an error wrapping ErrInvalidEvent when the event has an unknown type or a payload that cannot be
// decoded, or does not fit the state, such as a second run_started, a run_finished before the run started, a
// backlog_observed naming an issue no task_observed event recorded or a second worker for an issue.
// On error the returned state is s.
//
//nolint:gocritic // s and e are taken by value so that Reduce cannot change the caller's state or event
func Reduce(s State, e Event) (State, []Command, error) {
	// next is a copy of s. The apply functions change only its fields; they must copy any slice or map they change.
	next := s

	var err error

	switch e.Type {
	case EventRunStarted:
		err = applyRunStarted(&next.Run, &e)
	case EventRunResumed:
		err = applyRunResumed(&next, &e)
	case EventRunFinished:
		err = applyRunFinished(&next.Run, &e)
	case EventTaskObserved:
		err = applyTaskObserved(&next, &e)
	case EventBacklogObserved:
		err = applyBacklogObserved(&next, &e)
	case EventIssueChanged:
		err = applyIssueChanged(&next, &e)
	case EventIdleStarted:
		err = applyIdleStarted(&next, &e)
	case EventIdleExpired:
		err = applyIdleExpired(&next, &e)
	case EventWorkerStarting:
		err = applyWorkerStarting(&next, &e)
	case EventWorkerStarted:
		err = applyWorkerStarted(&next, &e)
	case EventWorkerStartFailed:
		err = applyWorkerStartFailed(&next, &e)
	case EventWorkerObserved:
		err = applyWorkerObserved(&next, &e)
	case EventWorkerFinished:
		err = applyWorkerFinished(&next, &e)
	case EventPullRequestObserved:
		err = applyPullRequestObserved(&next, &e)
	case EventGateObserved, EventMergeStarted, EventMergeFinished, EventBranchDeleted, EventBranchDeleteFailed,
		EventFixStarted, EventFixDelivered, EventFixFailed, EventGaveUp:
		err = applyMergeEvent(&next, &e)
	case EventNotesKept:
		err = applyNotesKept(&next, &e)
	case EventWorkerRemoved:
		err = applyWorkerRemoval(&next, &e, CleanupDone)
	case EventWorkerRemoveFailed:
		err = applyWorkerRemoval(&next, &e, CleanupFailed)
	case EventProviderDegraded:
		err = applyProviderDegraded(&next, &e)
	case EventProviderRecovered:
		err = applyProviderRecovered(&next, &e)
	case EventWorkersUnreadable:
		err = applyWorkersUnreadable(&next, &e)
	case EventWorkersReadable:
		err = applyWorkersReadable(&next, &e)
	case EventAttentionOpened:
		err = applyAttentionOpened(&next, &e)
	case EventAttentionResolved:
		err = applyAttentionResolved(&next, &e)
	case EventAnswerGiven:
		err = applyAnswerGiven(&next, &e)
	case EventAnswerDelivered, EventAnswerFailed:
		err = applyAnswerSettled(&next, &e)
	case EventAnswerRefused:
		// It is there for the one who waits for the outcome.
		err = decodePayload(&e, &AnswerRefused{})
	default:
		err = invalidEvent(&e, fmt.Sprintf("unknown event type %q", e.Type))
	}

	if err != nil {
		return s, nil, err
	}

	cmds, err := commands(&next, &e)
	if err != nil {
		return s, nil, err
	}

	return next, cmds, nil
}

// applyRunStarted records the start of the run and its configuration in run.
func applyRunStarted(run *Run, e *Event) error {
	if run.Started {
		return invalidEvent(e, "run already started")
	}

	var p RunStarted
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	run.Started = true
	run.StartedAt = e.Time
	run.Config = p.Config

	return nil
}

// applyRunResumed continues the run with a new configuration. The backlog is forgotten, so that nothing is decided on
// facts from before the pause, and so are workers that never got a session: their issues may be tried again. A cleanup
// that did not come to its end starts again, and the merge gate looks at every pull request anew, except one to give up
// on. A fix that was being sent is not sent again: nobody knows whether it arrived. What the user knows of the backlog
// is kept, and so is a wait for new work, see keepsWait.
func applyRunResumed(s *State, e *Event) error {
	if !s.Run.Started {
		return invalidEvent(e, "run not started")
	}

	var p RunResumed
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	if !keepsWait(s, &p.Config) {
		s.stopWatching(time.Time{})
	}

	s.Run = Run{Started: true, StartedAt: s.Run.StartedAt, Config: p.Config}
	s.Backlog = Backlog{}
	s.Workers = maps.Clone(s.Workers)
	maps.DeleteFunc(s.Workers, func(_ int, w Worker) bool { return w.Phase == PhaseStartFailed })

	for issue := range s.Workers {
		w := s.Workers[issue]
		w.startCleanup(&s.Run.Config)
		w.Merge.Wanted, w.Fix.Wanted = false, false

		// Without merging there is no fix loop, and a pull request that waits is checked instead.
		if s.Run.Config.NoMerge {
			w.Fix.GiveUp = false
		}

		// A pull request to give up on is not looked at again: it may be closed.
		if !w.Fix.GiveUp {
			w.Gate = Verdict{}
		}

		// Nobody knows how the worker was in between, so the time without muster does not count.
		if w.Phase == PhaseIdle && !s.hasItem(w.ID, AttentionStalled, AttentionNoResult) {
			w.Since = e.Time
		}

		// The process that was sending it is gone.
		if w.Answer.Sending() {
			answer := *w.Answer
			answer.Failure = "muster ended while it was sending the answer"
			w.Answer = &answer
		}

		if w.Fix.Sending {
			w.Fix.Sending, w.Fix.Failure = false, "muster ended while it was sending the fix"
		}

		s.Workers[issue] = w
	}

	s.forgetDegraded()

	return nil
}

// applyRunFinished records the end of the run in run.
func applyRunFinished(run *Run, e *Event) error {
	if !run.Started {
		return invalidEvent(e, "run not started")
	}

	if run.Finished {
		return invalidEvent(e, "run already finished")
	}

	var p RunFinished
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	run.Finished = true
	run.FinishedAt = e.Time
	run.FinishReason = p.Reason

	return nil
}

// applyTaskObserved records the facts of one issue in the read in progress. They replace what an earlier read recorded
// for it when the read ends; until then Tasks holds the facts of the last closed read.
// It does not need a started run: "muster plan" observes a backlog without one.
// An issue that had an open pull request and has none any more may have been merged a moment ago.
func applyTaskObserved(s *State, e *Event) error {
	backlog := &s.Backlog

	var p TaskObserved
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	if p.Number <= 0 {
		return invalidEvent(e, fmt.Sprintf("invalid issue number %d", p.Number))
	}

	before := backlog.Tasks[p.Number]
	gone := len(openPRs(before.ClosingPRs, backlog.Repo)) > 0 && len(openPRs(p.ClosingPRs, backlog.Repo)) == 0

	if w, ok := s.Workers[p.Number]; ok && gone && !w.Active() {
		// The read after a pull request was seen closed only confirms that. One that is gone later was opened again.
		if closed := w.PullRequest == PullRequestClosed && backlog.Stale; !closed {
			w.MergedAt = e.Time
			s.setWorker(&w)
		}
	}

	// Tasks is not changed: a state before this event may share it. The facts wait in Pending until the read is closed.
	backlog.Pending = backlog.Pending.add(&p)

	return nil
}

// applyBacklogObserved closes a read of the backlog: it records the read's scope and keeps only the facts of the
// issues in it, so issues that were closed or left the scope drop out. Every issue in scope must have been
// observed by a task_observed event of this read, that is since the previous backlog_observed event, or be named as
// unchanged: other facts left over from an earlier read do not count.
// A pull request that the run has to wait for is work, so it ends the wait for new work.
func applyBacklogObserved(s *State, e *Event) error {
	backlog := &s.Backlog

	var p BacklogObserved
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	observed := backlog.Pending.latest()

	unchanged := make(map[int]struct{}, len(p.Unchanged))
	for _, n := range p.Unchanged {
		unchanged[n] = struct{}{}
	}

	tasks := make(map[int]TaskObserved, len(p.Tasks))

	for _, n := range p.Tasks {
		// Unchanged means the same as in Tasks, the last closed read, whatever a read that was cut off left in Pending.
		t, ok := backlog.Tasks[n]
		if _, isUnchanged := unchanged[n]; !ok || !isUnchanged {
			t, ok = observed[n]
		}

		if !ok {
			return invalidEvent(e, fmt.Sprintf("task #%d not observed in this read", n))
		}

		tasks[n] = t
	}

	backlog.Pending = nil

	backlog.Repo = p.Repo
	backlog.Milestone = p.Milestone
	backlog.Viewer = p.Viewer
	backlog.OpenIssues = slices.Clone(p.OpenIssues)
	backlog.Scope = slices.Clone(p.Tasks)
	backlog.Tasks = tasks
	backlog.ObservedAt = e.Time
	backlog.Observed = true
	backlog.Stale = false

	sc := newSchedule(s)
	s.settleSeen(sc.queue)

	if s.Idle != nil && sc.remaining() == ActivityPullRequest {
		s.stopWatching(e.Time)
	}

	return nil
}

// decodePayload decodes the payload of e into v. Unknown fields are ignored, so that a newer writer may add fields.
func decodePayload(e *Event, v any) error {
	if err := json.Unmarshal(e.Payload, v); err != nil {
		return fmt.Errorf("%w %s (seq %d): bad payload: %w", ErrInvalidEvent, e.Type, e.Seq, err)
	}

	return nil
}

// invalidEvent returns an error wrapping ErrInvalidEvent that names the event's type and sequence number.
func invalidEvent(e *Event, reason string) error {
	return fmt.Errorf("%w %s (seq %d): %s", ErrInvalidEvent, e.Type, e.Seq, reason)
}
