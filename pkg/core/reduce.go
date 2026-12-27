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
	case EventTaskObserved, EventBacklogObserved, EventIssueChanged:
		err = applyBacklogEvent(&next, &e)
	case EventIdleStarted:
		err = applyIdleStarted(&next, &e)
	case EventIdleExpired:
		err = applyIdleExpired(&next, &e)
	case EventWorkerStarting, EventWorkerStarted, EventWorkerStartFailed, EventWorkerObserved, EventWorkerFinished:
		err = applyWorkerEvent(&next, &e)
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
	case EventProviderDegraded, EventProviderRecovered, EventWorkersUnreadable, EventWorkersReadable:
		err = applyProviderEvent(&next, &e)
	case EventAttentionOpened:
		err = applyAttentionOpened(&next, &e)
	case EventAttentionResolved:
		err = applyAttentionResolved(&next, &e)
	case EventAnswerGiven, EventAnswerDelivered, EventAnswerFailed, EventAnswerRefused:
		err = applyAnswerEvent(&next, &e)
	case EventTriageStarted, EventTriageFinished, EventVerdictApplied, EventVerdictFailed:
		err = applyTriageEvent(&next, &e)
	default:
		err = unknownEvent(&e)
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

// applyBacklogEvent records one step of a read of the backlog, or that the user was told of a change in it.
func applyBacklogEvent(s *State, e *Event) error {
	switch e.Type {
	case EventTaskObserved:
		return applyTaskObserved(s, e)
	case EventBacklogObserved:
		return applyBacklogObserved(s, e)
	case EventIssueChanged:
		return applyIssueChanged(s, e)
	default:
		return unknownEvent(e)
	}
}

// applyWorkerEvent records one step in the life of a worker, from its start to its result.
func applyWorkerEvent(s *State, e *Event) error {
	switch e.Type {
	case EventWorkerStarting:
		return applyWorkerStarting(s, e)
	case EventWorkerStarted:
		return applyWorkerStarted(s, e)
	case EventWorkerStartFailed:
		return applyWorkerStartFailed(s, e)
	case EventWorkerObserved:
		return applyWorkerObserved(s, e)
	case EventWorkerFinished:
		return applyWorkerFinished(s, e)
	default:
		return unknownEvent(e)
	}
}

// applyProviderEvent records that a provider, or the states of the workers, cannot be read or can be read again.
func applyProviderEvent(s *State, e *Event) error {
	switch e.Type {
	case EventProviderDegraded:
		return applyProviderDegraded(s, e)
	case EventProviderRecovered:
		return applyProviderRecovered(s, e)
	case EventWorkersUnreadable:
		return applyWorkersUnreadable(s, e)
	case EventWorkersReadable:
		return applyWorkersReadable(s, e)
	default:
		return unknownEvent(e)
	}
}

// applyAnswerEvent records one step on the way of the user's answer to a worker.
func applyAnswerEvent(s *State, e *Event) error {
	switch e.Type {
	case EventAnswerGiven:
		return applyAnswerGiven(s, e)
	case EventAnswerDelivered, EventAnswerFailed:
		return applyAnswerSettled(s, e)
	case EventAnswerRefused:
		// It is there for the one who waits for the outcome.
		return decodePayload(e, &AnswerRefused{})
	default:
		return unknownEvent(e)
	}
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
// that did not come to its end starts again, and the merge gate looks at every pull request anew, except one that is
// being given up on or already was. A fix that was being sent is not sent again: nobody knows whether it arrived. What
// the user knows of the backlog is kept, and so are a wait for new work, see keepsWait, and one for a usage limit to
// reset, see resumeLimit.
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

	s.resumeLimit(e.Time, &p.Config)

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

		// A pull request being given up on or already given up on is not looked at again: it may be closed.
		if !w.Fix.GiveUp && w.Fix.GaveUp == "" {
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
	s.resumeTriage(e.Time)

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
// A pull request that the run has to wait for is work, so it ends the wait for new work. While a follow-up is held back the
// wait goes on, as it does for one that is ready: its start ends the wait, and an older log, whose run started it at once,
// replays the same.
// It is also what ends a usage limit of the triage whose time has come.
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
	backlog.MilestoneNumber = p.MilestoneNumber
	backlog.Viewer = p.Viewer
	backlog.OpenIssues = slices.Clone(p.OpenIssues)
	backlog.Scope = slices.Clone(p.Tasks)
	backlog.Duplicates = p.Duplicates
	backlog.Unread = p.Unread
	backlog.Tasks = tasks
	backlog.ObservedAt = e.Time
	backlog.Observed = true
	backlog.Stale = false

	s.endLimit(e.Time)

	sc := newSchedule(s)
	s.settleSeen(sc.queue, s.followTriage(sc.queue))

	if s.Idle != nil && len(sc.held) == 0 && sc.remaining() == ActivityPullRequest {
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

// unknownEvent returns the error for an event of a type that Reduce does not know.
func unknownEvent(e *Event) error {
	return invalidEvent(e, fmt.Sprintf("unknown event type %q", e.Type))
}

// invalidEvent returns an error wrapping ErrInvalidEvent that names the event's type and sequence number.
func invalidEvent(e *Event, reason string) error {
	return fmt.Errorf("%w %s (seq %d): %s", ErrInvalidEvent, e.Type, e.Seq, reason)
}
