package core

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"
)

const (
	// mergeRetry is the time between two requests to merge a pull request while the gate says the same.
	mergeRetry = 10 * time.Minute
	// queueGrace is how long a pull request may be missing from GitHub's merge queue before muster takes it that it was
	// dropped. One that is being merged is missing for a moment.
	queueGrace = 2 * time.Minute
	// askLimit is how long a request of a process that ended may still be under way: longer than a merge may take.
	askLimit = 5 * time.Minute
)

// MergeState is what became of muster's request to merge a pull request.
type MergeState string

// Merge states. A pull request that muster never asked to merge has the empty state.
const (
	// MergeAsking is a request whose outcome is not known. It stays so when muster ends meanwhile.
	MergeAsking MergeState = "asking"
	// MergeDone is a pull request that the request merged.
	MergeDone MergeState = "merged"
	// MergeQueued is one that GitHub merges by itself, through a merge queue or auto-merge. It is never asked for again.
	MergeQueued MergeState = "queued"
	// MergeFailed is a request that GitHub refused. It is asked for again.
	MergeFailed MergeState = "failed"
	// MergeDropped is a queued one that GitHub took off the queue and did not merge. It is for the user then.
	MergeDropped MergeState = "dropped"
)

// Merge is how far muster is with merging the pull request of a worker.
type Merge struct {
	// AskedAt is the time of the last request, zero when there was none.
	AskedAt time.Time `json:"asked_at,omitzero"`
	// UnqueuedAt is when a queued pull request was first seen off the queue, zero while it is on it.
	UnqueuedAt time.Time `json:"unqueued_at,omitzero"`
	// State is what became of the last request.
	State MergeState `json:"state,omitempty"`
	// Reason says why State is MergeFailed.
	Reason string `json:"reason,omitempty"`
	// Wanted is true from the moment the gate passes until the request is made.
	Wanted bool `json:"wanted,omitempty"`
	// BranchSettled is true once the branch of the merged pull request was deleted or could not be.
	BranchSettled bool `json:"branch_settled,omitempty"`
}

// MergeStarted is the payload of EventMergeStarted.
type MergeStarted struct {
	// Head is the commit that is merged.
	Head string `json:"head"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// MergeFinished is the payload of EventMergeFinished.
type MergeFinished struct {
	// State is MergeDone, MergeQueued or MergeFailed.
	State MergeState `json:"state"`
	// Method is how it was merged, "squash", "merge" or "rebase", empty when State is MergeFailed or when it was merged
	// already.
	Method string `json:"method,omitempty"`
	// Reason says why State is MergeFailed.
	Reason string `json:"reason,omitempty"`
	// Head is the commit that was merged, empty when State is not MergeDone or when it is not known.
	Head string `json:"head,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// BranchDeleted is the payload of EventBranchDeleted.
type BranchDeleted struct {
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// BranchDeleteFailed is the payload of EventBranchDeleteFailed.
type BranchDeleteFailed struct {
	// Reason says why the branch is still there.
	Reason string `json:"reason"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// gated returns w after its pull request was seen with the facts o at the time now. Merge.Wanted of the result says
// whether muster is to merge it, Fix.Wanted whether it is to send it back to the worker and Fix.GiveUp whether it is to
// give up on it. One that is not the worker's is PullRequestNone, whatever its state: what the worker reported is wrong.
func (w *Worker) gated(o *GateObserved, noMerge bool, now time.Time) Worker {
	next := *w
	next.Gate = Gate(o, now)
	next.Merge.Wanted = false
	next.Fix.Wanted, next.Fix.GiveUp = false, false

	if reason := w.notOwn(o); reason != "" {
		next.Gate, next.PullRequest = Verdict{Kind: VerdictUnknown, Detail: reason}, PullRequestNone

		return next
	}

	switch next.Gate.Kind {
	case VerdictClosed:
		// Closed without being merged: nobody is to fix it any more.
		next.Fix.GiveUp = !noMerge

		return next
	case VerdictUnknown, VerdictMerged:
		return next
	default:
	}

	next.Merge.observe(o.Queued, now)

	if !noMerge {
		next.wantMerge(&w.Gate, o.Queued, now)
		next.wantFix(&w.Gate, o.Queued, now)
	}

	return next
}

// observe takes the state of m further after its pull request was seen at the time now, where queued tells whether it
// is in GitHub's merge queue.
func (m *Merge) observe(queued bool, now time.Time) {
	switch {
	case m.State == "" || m.State == MergeDone:
	case m.State == MergeAsking && !queued && now.Sub(m.AskedAt) >= askLimit:
		// The process that asked died, and GitHub did not take the request. Its gh may still be at it for a while.
		*m = Merge{}
	case m.State == MergeAsking && !queued:
	case queued:
		// Also a request that seemed to fail, or whose outcome nobody saw.
		m.State, m.Reason, m.UnqueuedAt = MergeQueued, "", time.Time{}
	case m.State != MergeQueued:
	case m.UnqueuedAt.IsZero():
		m.UnqueuedAt = now
	case now.Sub(m.UnqueuedAt) >= queueGrace:
		m.State, m.UnqueuedAt = MergeDropped, time.Time{}
	}
}

// wantMerge sets Merge.Wanted of w, whose pull request was just judged at the time now, when it passed and GitHub was
// not asked to merge it yet. A request that failed is made again when the verdict is not the one before, or after
// mergeRetry.
func (w *Worker) wantMerge(before *Verdict, queued bool, now time.Time) {
	m := &w.Merge

	switch {
	case queued || w.Gate.Kind != VerdictPass:
	case m.State == MergeQueued || m.State == MergeDropped:
	case m.State == MergeAsking:
	case m.State == MergeFailed && (before.Kind == "" || w.Gate.same(before)) && now.Sub(m.AskedAt) < mergeRetry:
		// A verdict that is the same, also the first one of a run that was resumed, waits.
	default:
		m.Wanted = true
	}
}

// passesAlone reports whether the pull request of w, which muster merges, may pass or be merged without the user doing
// anything about it, as far as the last look tells.
func (w *Worker) passesAlone() bool {
	switch w.Gate.Kind {
	case "", VerdictUnknown:
		return true
	case VerdictPass:
		// GitHub refuses the merge for a reason that muster does not know.
		return w.Merge.State != MergeFailed
	case VerdictPending:
		return w.Gate.Wait == WaitChecks || w.Gate.Wait == WaitMergeable || w.Merge.State == MergeQueued
	default:
		return w.Merge.State == MergeQueued
	}
}

// settleMerged records in w that its pull request was seen merged at the time at. The worker is put away then.
func (s *State) settleMerged(w *Worker, at time.Time) {
	w.PullRequest = PullRequestMerged
	w.MergedAt = at
	s.Backlog.Stale = true

	if w.Cleanup != CleanupDone && w.Cleanup != CleanupSkipped {
		w.Cleanup = CleanupKeepNotes
	}
}

// applyMergeEvent records one step on the way from the merge gate to the deleted branch, also one of sending the pull
// request back to its worker.
func applyMergeEvent(s *State, e *Event) error {
	switch e.Type {
	case EventGateObserved:
		return applyGateObserved(s, e)
	case EventFixStarted, EventFixDelivered, EventFixFailed, EventGaveUp:
		return applyFixEvent(s, e)
	case EventMergeStarted:
		return applyMergeStarted(s, e)
	case EventMergeFinished:
		return applyMergeFinished(s, e)
	default:
		return applyBranchSettled(s, e)
	}
}

// applyMergeStarted records that GitHub is about to be asked to merge a pull request.
func applyMergeStarted(s *State, e *Event) error {
	var p MergeStarted
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, ok := s.Workers[p.Issue]
	if !ok || !w.WaitsForMerge() || !w.Merge.Wanted || w.Gate.Detail != p.Head {
		return invalidEvent(e, fmt.Sprintf("the pull request of issue #%d is not to be merged at %q", p.Issue, p.Head))
	}

	w.Merge = Merge{State: MergeAsking, AskedAt: e.Time}
	s.setWorker(&w)

	return nil
}

// applyMergeFinished records what became of the request to merge a pull request.
func applyMergeFinished(s *State, e *Event) error {
	var p MergeFinished
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, ok := s.Workers[p.Issue]
	if !ok || w.Merge.State != MergeAsking {
		return invalidEvent(e, fmt.Sprintf("the pull request of issue #%d is not being merged", p.Issue))
	}

	switch p.State {
	case MergeDone:
		w.Gate = Verdict{Kind: VerdictMerged}
		s.settleMerged(&w, e.Time)

		if p.Head != "" {
			w.MergedHead = p.Head
		}
	case MergeQueued, MergeFailed:
	default:
		return invalidEvent(e, fmt.Sprintf("unknown outcome %q", p.State))
	}

	w.Merge.State = p.State
	w.Merge.Reason = p.Reason
	s.setWorker(&w)

	return nil
}

// applyBranchSettled records that the branch of a merged pull request was deleted, or that it could not be.
func applyBranchSettled(s *State, e *Event) error {
	// Both payloads have this field.
	var p BranchDeleted
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, ok := s.Workers[p.Issue]
	if !ok || !w.leavesBranch() {
		return invalidEvent(e, fmt.Sprintf("the branch of issue #%d is not to be deleted", p.Issue))
	}

	w.Merge.BranchSettled = true
	s.setWorker(&w)

	return nil
}

// leavesBranch reports whether the branch of w's pull request is to be deleted: it was merged because muster asked for
// it, as far as that is known, and the branch was not dealt with yet. When the last request came to nothing the user
// merged it.
func (w *Worker) leavesBranch() bool {
	if w.PullRequest != PullRequestMerged || w.Merge.BranchSettled {
		return false
	}

	return w.Merge.State == MergeAsking || w.Merge.State == MergeQueued || w.Merge.State == MergeDone
}

// mergeNext returns what follows from event e about a pull request: to merge it, to delete its branch, or
// what else the run does next. A verdict on one that still waits leads to nothing else: other pull requests may not have
// been looked at since, so whether the run is over is decided with the next read of the backlog.
func mergeNext(s *State, e *Event) ([]Command, error) {
	issue, err := issueOf(e)
	if err != nil {
		return nil, err
	}

	cmds, err := mergeCommands(s, issue)
	if err != nil {
		return nil, err
	}

	if w := s.Workers[issue]; e.Type == EventGateObserved && w.WaitsForMerge() {
		return cmds, nil
	}

	next, err := cleanUpNext(s, e)
	if err != nil {
		return nil, err
	}

	return append(cmds, next...), nil
}

// mergeCommands returns the command that merges the pull request of issue, sends it back to its worker, gives up on it
// or deletes its branch, if it is time to.
func mergeCommands(s *State, issue int) ([]Command, error) {
	w := s.Workers[issue]

	var (
		payload any
		typ     CommandType
	)

	switch {
	case !s.Run.active():
		return nil, nil
	case w.Fix.Wanted || w.Fix.GiveUp:
		return fixCommands(s, &w)
	case w.Merge.Wanted:
		typ = CommandMergePullRequest
		payload = MergePullRequest{Issue: issue, Repo: s.Run.Config.Repo, URL: w.Result.PRURL, Head: w.Gate.Detail}
	case w.leavesBranch() && !s.Run.Config.NoMerge:
		typ, payload = CommandDeleteBranch, DeleteBranch{Issue: issue, Repo: s.Run.Config.Repo, URL: w.Result.PRURL}
	default:
		return nil, nil
	}

	cmd, err := newCommand(string(typ)+"/"+strconv.Itoa(issue), typ, payload)
	if err != nil {
		return nil, err
	}

	return []Command{cmd}, nil
}

// mergeAll returns the command of every pull request that has one.
func mergeAll(s *State) ([]Command, error) {
	var cmds []Command

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		next, err := mergeCommands(s, issue)
		if err != nil {
			return nil, err
		}

		cmds = append(cmds, next...)
	}

	return cmds, nil
}

// Unblocks returns the issues that closing issue lets start, in queue order: those that it blocks and no other open issue
// does, and the ready follow-ups that name it as their source and had no worker yet, which a merge releases. It is the
// same before and after the backlog shows issue as closed.
func Unblocks(s *State, issue int) []int {
	rules := DefaultRules()
	queue := BuildQueue(&s.Backlog, &rules)
	ref := "#" + strconv.Itoa(issue)

	unblocked := make([]int, 0, len(queue))

	for i := range queue {
		item := &queue[i]
		task := s.Backlog.Tasks[item.Number]
		_, taken := s.Workers[item.Number]

		switch {
		case item.Status == StatusBlocked && slices.Equal(item.Blockers, []string{ref}):
		case item.Status == StatusReady && item.SourceNamed && item.Source == issue && !taken:
		case item.Status == StatusReady && s.Backlog.waitedFor(&task, issue):
		default:
			continue
		}

		unblocked = append(unblocked, item.Number)
	}

	return unblocked
}

// waitedFor reports whether t waited for issue, another one, open or not: it names it as a blocker, or a duplicate that
// leads to it.
func (b *Backlog) waitedFor(t *TaskObserved, issue int) bool {
	return t.Number != issue && slices.ContainsFunc(b.blockerRefs(t), func(ref IssueRef) bool {
		return slices.ContainsFunc(b.duplicateChain(ref), func(r IssueRef) bool { return r.is(b.Repo, issue) })
	})
}
