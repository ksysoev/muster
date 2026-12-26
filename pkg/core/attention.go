package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// How long something lasts before it needs the user.
const (
	// AnswerWait is how long a worker may stay blocked after an answer was delivered to it.
	AnswerWait = 10 * time.Minute
	// StallAfter is how long a worker without a result may be idle.
	StallAfter = 20 * time.Minute
	// UnreadableAfter is how long the workers' states, or GitHub, may be unreadable.
	UnreadableAfter = 5 * time.Minute
)

// AttentionKind is why something needs the user.
type AttentionKind string

// Attention kinds.
const (
	// AttentionPermission is a worker that waits for a permission. muster never gives it.
	AttentionPermission AttentionKind = "permission"
	// AttentionQuestion is a worker that asks a question in plain text.
	AttentionQuestion AttentionKind = "question"
	// AttentionDialog is a worker that waits in a dialog.
	AttentionDialog AttentionKind = "dialog"
	// AttentionStillBlocked is a worker that still waits AnswerWait after its question was answered.
	AttentionStillBlocked AttentionKind = "still_blocked"
	// AttentionStalled is a worker that has been idle for StallAfter and has no result.
	AttentionStalled AttentionKind = "stalled"
	// AttentionNoResult is an idle worker that has no result while an open pull request closes its issue.
	AttentionNoResult AttentionKind = "no_result"
	// AttentionNeedsTriage is an issue that waits for triage by a person, as muster does not triage or could not.
	AttentionNeedsTriage AttentionKind = "needs_triage"
	// AttentionNeedsReview is an issue that waits for review.
	AttentionNeedsReview AttentionKind = "needs_review"
	// AttentionNotClosed is an issue that is still open closeGrace after its pull request was merged.
	AttentionNotClosed AttentionKind = "not_closed"
	// AttentionMergeDropped is a pull request that GitHub took off its merge queue without merging it.
	AttentionMergeDropped AttentionKind = "merge_dropped"
	// AttentionUnreadable is a run that has not been able to read its workers' states for UnreadableAfter.
	AttentionUnreadable AttentionKind = "workers_unreadable"
	// AttentionGitHubUnreadable is a run whose calls of GitHub have been failing for UnreadableAfter.
	AttentionGitHubUnreadable AttentionKind = "github_unreadable"
	// AttentionFixUndelivered is a pull request that muster sent back to its worker without being sure that the message
	// arrived, or whose fix could not be prepared, so that nothing was sent.
	AttentionFixUndelivered AttentionKind = "fix_undelivered"
	// AttentionCINeedsUser is a pull request whose checks wait for a person, such as a workflow run that needs approval.
	// It is resolved once the verdict moves on.
	AttentionCINeedsUser AttentionKind = "ci_needs_user"
	// AttentionGaveUp is a pull request that muster gave up on after MaxFixes fixes, that was closed without being merged
	// or whose worker ended while it was to fix it. It stays open for the rest of the run.
	AttentionGaveUp AttentionKind = "gave_up"
)

// known reports whether k is one of the attention kinds.
func (k AttentionKind) known() bool {
	return k.ofIssue() || k.ofWorker() || k == AttentionUnreadable || k == AttentionGitHubUnreadable || k == AttentionNotClosed ||
		k == AttentionMergeDropped || k == AttentionGaveUp || k == AttentionCINeedsUser
}

// ofWorker reports whether an item of kind k is about an active worker.
func (k AttentionKind) ofWorker() bool {
	return k.asks() || k == AttentionStalled || k == AttentionNoResult || k == AttentionFixUndelivered
}

// ofIssue reports whether an item of kind k is about an issue that has not been started.
func (k AttentionKind) ofIssue() bool {
	return k == AttentionNeedsTriage || k == AttentionNeedsReview
}

// asks reports whether an item of kind k is about something a worker asks.
func (k AttentionKind) asks() bool {
	return k == AttentionPermission || k == AttentionQuestion || k == AttentionDialog || k == AttentionStillBlocked
}

// AttentionOpened is the payload of EventAttentionOpened.
type AttentionOpened struct {
	// Since is when what the item is about began, zero for an issue and when unknown. It tells an item from a later one.
	Since time.Time `json:"since,omitzero"`
	// Kind is why the item needs the user.
	Kind AttentionKind `json:"kind"`
	// Worker is the short id of the worker's session, empty when the item is not about a worker.
	Worker string `json:"worker,omitempty"`
	// Text is what the worker asks, the open pull requests as "#n", the URL of the pull request, the issue's title or the
	// error, by kind. It is empty
	// when there is nothing to say or it is not known. In State.Attention it is added once it is known.
	Text string `json:"text,omitempty"`
	// Why says what a worker that waits for a permission is doing, or what triage asked about an issue that waits for
	// review. It may be empty.
	Why string `json:"why,omitempty"`
	// Issue is the issue number, 0 when the item is about all workers.
	Issue int `json:"issue,omitempty"`
}

// same reports whether o and p are the same item. An issue that is renamed and an error that changes make no new one.
func (o *AttentionOpened) same(p *AttentionOpened) bool {
	return o.Kind == p.Kind && o.Issue == p.Issue && o.Worker == p.Worker && o.Since.Equal(p.Since) &&
		(!o.Kind.asks() || o.Text == p.Text)
}

// AttentionResolved is the payload of EventAttentionResolved.
type AttentionResolved struct {
	// Kind is the kind of the item.
	Kind AttentionKind `json:"kind"`
	// ID is the ID of the item.
	ID uint64 `json:"id"`
	// Issue is the issue of the item, 0 when it has none.
	Issue int `json:"issue,omitempty"`
}

// Attention is an open item: something that needs the user now.
type Attention struct {
	// OpenedAt is when the item was recorded.
	OpenedAt time.Time `json:"opened_at"`
	AttentionOpened
	// ID is the sequence number of the event that opened the item.
	ID uint64 `json:"id"`
}

// WorkersUnreadable is the payload of EventWorkersUnreadable, which older versions recorded.
type WorkersUnreadable struct {
	// Reason is the runtime's message.
	Reason string `json:"reason"`
}

// AttentionChanges compares what needs the user at the time now with the open items of s and returns the items to open
// and those to resolve. Recording both as events makes the open items right again.
//
// What cannot be judged stays as it is: the items of issues before the backlog is read, and those of workers while their
// states cannot be read (CallAgents is degraded).
func AttentionChanges(s *State, now time.Time) (opened []AttentionOpened, resolved []AttentionResolved) {
	wanted := wantedAttention(s, now)

	for i := range s.Attention {
		item := &s.Attention[i]
		if !slices.ContainsFunc(wanted, func(w AttentionOpened) bool { return w.same(&item.AttentionOpened) }) {
			resolved = append(resolved, AttentionResolved{ID: item.ID, Kind: item.Kind, Issue: item.Issue})
		}
	}

	for i := range wanted {
		if !s.isOpen(&wanted[i]) {
			opened = append(opened, wanted[i])
		}
	}

	return opened, resolved
}

// isOpen reports whether s has o as an open item.
func (s *State) isOpen(o *AttentionOpened) bool {
	return slices.ContainsFunc(s.Attention, func(a Attention) bool { return a.same(o) })
}

// hasItem reports whether an item of one of kinds is open for the session id worker, "" for items about no worker.
func (s *State) hasItem(worker string, kinds ...AttentionKind) bool {
	return slices.ContainsFunc(s.Attention, func(a Attention) bool {
		return a.Worker == worker && slices.Contains(kinds, a.Kind)
	})
}

// wantedAttention returns everything that needs the user at the time now.
func wantedAttention(s *State, now time.Time) []AttentionOpened {
	var wanted []AttentionOpened

	issues := slices.Sorted(maps.Keys(s.Workers))
	watched := slices.ContainsFunc(issues, func(issue int) bool {
		w := s.Workers[issue]

		return w.Active() && w.ID != ""
	})

	agents, blind := s.degraded(CallAgents)
	if blind && watched && now.Sub(agents.Since) >= UnreadableAfter {
		wanted = append(wanted, AttentionOpened{Kind: AttentionUnreadable, Since: agents.Since, Text: agents.Error})
	}

	wanted = append(wanted, gitHubAttention(s, now)...)

	for _, issue := range issues {
		w := s.Workers[issue]

		switch {
		case !w.Active():
			if item, ok := fixAttention(&w); ok {
				wanted = append(wanted, item)
			}

			if item, ok := mergeAttention(s, &w); ok {
				wanted = append(wanted, item)
			}
		case blind:
			wanted = append(wanted, s.openItems(func(a *Attention) bool { return a.Kind.ofWorker() && a.Worker == w.ID })...)
		default:
			if item, ok := workerAttention(s, &w, now); ok {
				wanted = append(wanted, item)
			}
		}
	}

	return append(wanted, issueAttention(s)...)
}

// gitHubAttention returns the item about calls of GitHub that have been failing for UnreadableAfter at the time now. The
// item stays open while any call of GitHub fails, so that a streak makes only one.
func gitHubAttention(s *State, now time.Time) []AttentionOpened {
	first, ok := s.gitHubDegraded()
	if !ok || s.Run.Finished {
		return nil
	}

	if open := s.openItems(func(a *Attention) bool { return a.Kind == AttentionGitHubUnreadable }); len(open) > 0 {
		return open
	}

	if now.Sub(first.Since) < UnreadableAfter {
		return nil
	}

	return []AttentionOpened{{Kind: AttentionGitHubUnreadable, Since: first.Since, Text: first.Call + ": " + first.Error}}
}

// openItems returns the open items of s that match.
func (s *State) openItems(match func(a *Attention) bool) []AttentionOpened {
	var items []AttentionOpened

	for i := range s.Attention {
		if match(&s.Attention[i]) {
			items = append(items, s.Attention[i].AttentionOpened)
		}
	}

	return items
}

// workerAttention returns the item of the active worker w at the time now, if it needs the user. A fix that may not have
// reached the worker comes before all but what the worker asks: until it does, the worker has nothing else to do.
func workerAttention(s *State, w *Worker, now time.Time) (AttentionOpened, bool) {
	item, ok := phaseAttention(s, w, now)

	// What the worker asks comes first: the user may have pasted the fix already.
	if w.Fix.Failure != "" && (!ok || !item.Kind.asks()) {
		return AttentionOpened{Kind: AttentionFixUndelivered, Issue: w.Issue, Worker: w.ID, Since: w.Fix.StartedAt, Text: w.Fix.Failure}, true
	}

	return item, ok
}

// phaseAttention returns the item that the phase of w, an active worker, calls for at the time now, if any.
func phaseAttention(s *State, w *Worker, now time.Time) (AttentionOpened, bool) {
	item := AttentionOpened{Issue: w.Issue, Worker: w.ID, Since: w.AskedAt, Text: w.Ask}

	switch w.Phase {
	case PhaseBlocked:
		switch {
		case w.BlockedOn == BlockedOnPermission:
			item.Kind, item.Why = AttentionPermission, w.Why
		case w.BlockedOn == BlockedOnDialog:
			item.Kind = AttentionDialog
		case !w.answered() || w.Answer.Undelivered():
			item.Kind = AttentionQuestion
		default:
			item.Kind, item.Since = AttentionStillBlocked, w.Answer.DeliveredAt

			return item, now.Sub(w.Answer.DeliveredAt) >= AnswerWait
		}

		return item, true
	case PhaseIdle:
		item.Since, item.Text = w.Since, strings.Join(s.closingPRs(w.Issue), ", ")

		// Before the backlog is read nobody knows whether the pull request is still open. A worker that was sent back
		// has its pull request open: it is to fix it.
		item.Kind = AttentionNoResult
		if w.Fix.StartedAt.IsZero() && (item.Text != "" || (!s.Backlog.Observed && s.isOpen(&item))) {
			return item, true
		}

		item.Kind = AttentionStalled

		return item, now.Sub(w.Since) >= StallAfter
	default:
		return AttentionOpened{}, false
	}
}

// fixAttention returns the item about the fix of the pull request of w, which has reached its end, if it needs the user.
func fixAttention(w *Worker) (AttentionOpened, bool) {
	item := AttentionOpened{Issue: w.Issue, Worker: w.ID}

	switch {
	case w.Fix.GaveUp != "":
		item.Kind, item.Since, item.Text = AttentionGaveUp, w.Fix.GaveUpAt, w.prURL()
	case w.WaitsForMerge() && w.Fix.Failure != "":
		item.Kind, item.Since, item.Text = AttentionFixUndelivered, w.Fix.StartedAt, w.Fix.Failure
	default:
		return AttentionOpened{}, false
	}

	return item, true
}

// mergeAttention returns the item about the pull request of the finished worker w, if it needs the user.
func mergeAttention(s *State, w *Worker) (AttentionOpened, bool) {
	if w.Result == nil {
		return AttentionOpened{}, false
	}

	item := AttentionOpened{Issue: w.Issue, Text: w.Result.PRURL}

	switch {
	case w.PullRequest == PullRequestMerged:
		item.Kind, item.Since = AttentionNotClosed, w.MergedAt

		if !s.Backlog.Observed {
			open := s.isOpen(&item)

			return item, open
		}

		return item, !closing(&s.Backlog, w) && slices.Contains(s.Backlog.OpenIssues, w.Issue)
	case w.WaitsForMerge() && w.Gate.Kind == VerdictPending && w.Gate.Wait == WaitApproval && w.Merge.State != MergeQueued:
		item.Kind, item.Text = AttentionCINeedsUser, w.Result.PRURL+": "+strings.ReplaceAll(w.Gate.Detail, ",", ", ")

		return item, true
	case w.WaitsForMerge() && w.Merge.State == MergeDropped:
		item.Kind, item.Since = AttentionMergeDropped, w.Merge.AskedAt

		return item, true
	default:
		return AttentionOpened{}, false
	}
}

// closingPRs returns the open pull requests that close issue, as the backlog was last observed.
func (s *State) closingPRs(issue int) []string {
	return openPRs(s.Backlog.Tasks[issue].ClosingPRs, s.Backlog.Repo)
}

// issueAttention returns the items of the issues that wait for a person.
func issueAttention(s *State) []AttentionOpened {
	if !s.Backlog.Observed {
		return s.openItems(func(a *Attention) bool { return a.Kind.ofIssue() })
	}

	var items []AttentionOpened

	sc := newSchedule(s)

	for i := range sc.queue {
		item := AttentionOpened{Issue: sc.queue[i].Number, Text: sc.queue[i].Title}

		switch sc.queue[i].Status {
		case StatusNeedsTriage:
			// The user hears of it once muster is done with it.
			if sc.triageHolds(item.Issue) {
				continue
			}

			item.Kind = AttentionNeedsTriage
		case StatusNeedsReview:
			item.Kind, item.Why = AttentionNeedsReview, s.triageQuestion(item.Issue)
		default:
			continue
		}

		items = append(items, item)
	}

	slices.SortFunc(items, func(a, b AttentionOpened) int { return a.Issue - b.Issue })

	return items
}

// IdleUnchecked reports whether a worker became idle after the backlog was read, so that it is not known whether an open
// pull request closes its issue.
func IdleUnchecked(s *State) bool {
	return s.anyIdle(func(w *Worker) bool { return s.Backlog.ObservedAt.Before(w.Since) })
}

// IdleWithoutPR reports whether a worker is idle and no open pull request that closes its issue is known yet.
func IdleWithoutPR(s *State) bool {
	return s.anyIdle(func(w *Worker) bool { return len(s.closingPRs(w.Issue)) == 0 })
}

// anyIdle reports whether a worker is idle and matches.
func (s *State) anyIdle(match func(w *Worker) bool) bool {
	for issue := range s.Workers {
		if w := s.Workers[issue]; w.Phase == PhaseIdle && match(&w) {
			return true
		}
	}

	return false
}

// applyAttentionOpened records something that needs the user.
func applyAttentionOpened(s *State, e *Event) error {
	var p AttentionOpened
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	if !p.Kind.known() {
		return invalidEvent(e, fmt.Sprintf("unknown kind %q", p.Kind))
	}

	if s.isOpen(&p) {
		return invalidEvent(e, fmt.Sprintf("%s of issue #%d is already open", p.Kind, p.Issue))
	}

	s.Attention = append(slices.Clone(s.Attention), Attention{AttentionOpened: p, ID: e.Seq, OpenedAt: e.Time})

	return nil
}

// nameAttention adds what the blocked worker w asks to its open item when that was not known as the item was opened. So
// it stays the same item, and the next prompt is told from it also when both have the same time.
func (s *State) nameAttention(w *Worker) {
	if w.Phase != PhaseBlocked || w.Ask == "" {
		return
	}

	i := slices.IndexFunc(s.Attention, func(a Attention) bool {
		return a.Kind == AttentionKind(w.BlockedOn) && a.Issue == w.Issue && a.Worker == w.ID && a.Text == "" && a.Since.Equal(w.AskedAt)
	})
	if i < 0 {
		return
	}

	s.Attention = slices.Clone(s.Attention)
	s.Attention[i].Text = w.Ask
}

// applyAttentionResolved drops an open item.
func applyAttentionResolved(s *State, e *Event) error {
	var p AttentionResolved
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	i := slices.IndexFunc(s.Attention, func(a Attention) bool { return a.ID == p.ID })
	if i < 0 {
		return invalidEvent(e, fmt.Sprintf("item %d is not open", p.ID))
	}

	s.Attention = slices.Delete(slices.Clone(s.Attention), i, i+1)
	if len(s.Attention) == 0 {
		s.Attention = nil
	}

	return nil
}
