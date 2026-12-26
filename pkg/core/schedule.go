package core

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// closeGrace is how long an issue may still be open after its pull request was merged before muster takes it that the
// merge did not close it. GitHub closes the issue a moment after the merge.
const closeGrace = 5 * time.Minute

// Activity is what keeps a run going.
type Activity string

// Activities, in the order Remaining looks for them.
const (
	// ActivityNone is a run in which nothing can happen any more.
	ActivityNone Activity = ""
	// ActivityWorker is a worker that has not reached its end, also one that fixes its pull request.
	ActivityWorker Activity = "worker"
	// ActivityCleanup is a finished worker that is being put away.
	ActivityCleanup Activity = "cleanup"
	// ActivityReady is an issue that can be started.
	ActivityReady Activity = "ready"
	// ActivityPullRequest is a pull request of the run that is neither merged nor closed.
	ActivityPullRequest Activity = "pull_request"
	// ActivityBlocked is a blocked issue whose blockers are all still moving in this run.
	ActivityBlocked Activity = "blocked"
	// ActivityTriage is an issue that is being triaged, waits for its first triage or whose verdict is being applied.
	ActivityTriage Activity = "triage"
	// ActivityClosing is a merged pull request whose issue is still open, while GitHub may yet close it.
	ActivityClosing Activity = "closing"
)

// Remaining is the stop rule: it returns what keeps the run going, or ActivityNone when the run is over. A blocked
// issue keeps it going only while each of its blockers is an issue of this run that can still close: one that is ready,
// has an active worker or a pull request that waits, was merged a moment ago, or is blocked by such issues only.
// Blockers that failed, that muster does not work on or that are outside the queue do not move.
func Remaining(s *State) Activity { return newSchedule(s).remaining() }

// Closing reports whether an issue whose pull request was merged a moment ago is still open, so that the backlog is about
// to change.
func Closing(s *State) bool {
	for issue := range s.Workers {
		w := s.Workers[issue]
		if closing(&s.Backlog, &w) && slices.Contains(s.Backlog.OpenIssues, issue) {
			return true
		}
	}

	return false
}

// closing reports whether the pull request of w was merged less than closeGrace before b was read.
func closing(b *Backlog, w *Worker) bool {
	return !w.MergedAt.IsZero() && b.ObservedAt.Sub(w.MergedAt) < closeGrace
}

// WaitingPR is a pull request of a run that waits to be merged.
type WaitingPR struct {
	// PullRequest is the URL the worker reported, or "#n" when it did not report the pull request.
	PullRequest string
	// Issue is the issue number.
	Issue int
	// ByUser is true when only the user merges it: muster does not merge, did not get the pull request from a worker or
	// saw GitHub drop it from its merge queue.
	ByUser bool
}

// WaitingPRs returns the pull requests of the run that are neither merged nor closed, by issue number.
func WaitingPRs(s *State) []WaitingPR {
	sc := newSchedule(s)

	var prs []WaitingPR

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		w := s.Workers[issue]
		if !sc.waits(&w) {
			continue
		}

		pr := WaitingPR{Issue: issue, ByUser: true}

		if w.WaitsForMerge() {
			pr.PullRequest = w.Result.PRURL
			pr.ByUser = s.Run.Config.NoMerge || w.Merge.State == MergeDropped
		} else if item, ok := sc.items[issue]; ok {
			pr.PullRequest = item.Detail
		}

		prs = append(prs, pr)
	}

	return prs
}

// Left returns the issues of the queue that nobody has worked on and that wait for something: blocked ones, ones that
// need a person and ones whose worker could not be started. Issues that are not muster's to do, such as those assigned
// to someone else, are not left over.
func Left(s *State) []QueueItem { return newSchedule(s).left() }

// schedule is the queue of a run next to the workers it had.
type schedule struct {
	state *State
	// items holds the queue by issue number.
	items map[int]*QueueItem
	// moves remembers what moving found.
	moves map[int]bool
	queue []QueueItem
}

// newSchedule builds the queue of s.
func newSchedule(s *State) *schedule {
	rules := DefaultRules()
	sc := &schedule{state: s, queue: BuildQueue(&s.Backlog, &rules), moves: make(map[int]bool)}
	sc.items = make(map[int]*QueueItem, len(sc.queue))

	for i := range sc.queue {
		sc.items[sc.queue[i].Number] = &sc.queue[i]
	}

	return sc
}

// next returns the first ready issue of the queue that had no worker yet and can be started now.
func (sc *schedule) next() (int, bool) {
	for i := range sc.queue {
		number := sc.queue[i].Number

		// GitHub may still show an issue as open that muster closed a moment ago.
		t := sc.state.Triage.Issues[number]
		if _, ok := sc.state.Workers[number]; ok || sc.queue[i].Status != StatusReady || t.closedLately() {
			continue
		}

		// One that is to be closed may be closed already, which the engine finds out first.
		if !sc.state.closesDuplicate(number) && !sc.state.awaitsDetail(number) {
			return number, true
		}
	}

	return 0, false
}

// remaining implements Remaining.
func (sc *schedule) remaining() Activity {
	var cleaning, waiting, open bool

	for issue := range sc.state.Workers {
		w := sc.state.Workers[issue]
		if w.Active() {
			return ActivityWorker
		}

		cleaning = cleaning || w.Cleanup.pending()
		waiting = waiting || sc.waits(&w)
		open = open || (w.PullRequest == PullRequestMerged && closing(&sc.state.Backlog, &w) &&
			slices.Contains(sc.state.Backlog.OpenIssues, issue))
	}

	if cleaning {
		return ActivityCleanup
	}

	if _, ok := sc.next(); ok {
		return ActivityReady
	}

	if waiting {
		return ActivityPullRequest
	}

	for i := range sc.queue {
		item := &sc.queue[i]
		if _, ok := sc.state.Workers[item.Number]; !ok && item.Status == StatusBlocked && sc.moving(item.Number) {
			return ActivityBlocked
		}
	}

	if sc.state.triaging() || len(sc.untriaged()) > 0 {
		return ActivityTriage
	}

	if open {
		return ActivityClosing
	}

	return ActivityNone
}

// waits reports whether a pull request for the issue of w waits to be merged: the one w reported or, when w reached its
// end another way, one that closes the issue. One that muster gave up on is the user's, and nothing waits for it.
func (sc *schedule) waits(w *Worker) bool {
	if w.WaitsForMerge() {
		return true
	}

	if w.Fix.GaveUp != "" {
		return false
	}

	item, ok := sc.items[w.Issue]

	return ok && (w.Phase == PhaseEnded || w.Phase == PhaseFinished) && item.Status == StatusHasPR
}

// moving reports whether issue can still close through this run.
func (sc *schedule) moving(issue int) bool {
	if w, ok := sc.state.Workers[issue]; ok {
		return w.Active() || closing(&sc.state.Backlog, &w) || sc.waits(&w)
	}

	if moves, ok := sc.moves[issue]; ok {
		return moves
	}

	// An issue that is met again while its blockers are looked at blocks itself.
	sc.moves[issue] = false

	if item, ok := sc.items[issue]; ok {
		sc.moves[issue] = item.Status == StatusReady ||
			(item.Status == StatusBlocked && !slices.ContainsFunc(item.Blockers, sc.stuck))
	}

	return sc.moves[issue]
}

// stuck reports whether blocker, as written in QueueItem.Blockers, does not move. An issue of another repository never
// does.
func (sc *schedule) stuck(blocker string) bool {
	number, local := strings.CutPrefix(blocker, "#")
	n, err := strconv.Atoi(number)

	return !local || err != nil || !sc.moving(n)
}

// left implements Left.
func (sc *schedule) left() []QueueItem {
	var items []QueueItem

	for i := range sc.queue {
		if w, ok := sc.state.Workers[sc.queue[i].Number]; ok && w.Phase != PhaseStartFailed {
			continue
		}

		switch sc.queue[i].Status {
		case StatusReady, StatusBlocked, StatusNeedsTriage, StatusNeedsReview:
			items = append(items, sc.queue[i])
		default:
		}
	}

	return items
}
