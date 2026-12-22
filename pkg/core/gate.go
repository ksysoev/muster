package core

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// How long the merge gate waits for more checks of a pull request, counted from its last change.
const (
	// checksGrace is for a pull request without checks whose base branch has some, so that its own are likely to come.
	checksGrace = 15 * time.Minute
	// noChecksGrace is for any other one of which no check is required: more checks may be on their way.
	noChecksGrace = 2 * time.Minute
)

// ownGrace is how much older than its worker a pull request may be, as the clocks of GitHub and muster differ.
const ownGrace = 5 * time.Minute

// CheckState is how a check of a pull request went.
type CheckState string

// Check states.
const (
	CheckPassed  CheckState = "pass"
	CheckFailed  CheckState = "fail"
	CheckPending CheckState = "pending"
	// CheckNeedsUser is a check that waits for a person, such as a workflow run that needs a maintainer's approval, or
	// one that was canceled and not run again. Events recorded before it existed hold CheckFailed for these.
	CheckNeedsUser CheckState = "needs_user"
)

// Mergeable is what GitHub says about conflicts between a pull request and its base branch.
type Mergeable string

// Values of Mergeable.
const (
	MergeableYes         Mergeable = "mergeable"
	MergeableConflicting Mergeable = "conflicting"
	// MergeableUnknown is a pull request of which GitHub is still working it out.
	MergeableUnknown Mergeable = "unknown"
)

// MergeStatus is what GitHub says about merging a pull request, as GitHub names it in lower case. Only the values that
// the gate looks at have a constant.
type MergeStatus string

// Values of MergeStatus.
const (
	// MergeStatusBehind is a pull request that must be brought up to date with its base branch first.
	MergeStatusBehind MergeStatus = "behind"
	// MergeStatusBlocked is one that a rule of the repository blocks.
	MergeStatusBlocked MergeStatus = "blocked"
	// MergeStatusDirty is one with conflicts.
	MergeStatusDirty MergeStatus = "dirty"
	// MergeStatusUnknown is one of which GitHub is still working it out.
	MergeStatusUnknown MergeStatus = "unknown"
)

// ReviewDecision is what the review rules of a repository say about a pull request, empty when there are none.
type ReviewDecision string

// Review decisions.
const (
	ReviewApproved         ReviewDecision = "approved"
	ReviewChangesRequested ReviewDecision = "changes_requested"
	ReviewRequired         ReviewDecision = "review_required"
)

// Check is one check of a pull request.
type Check struct {
	// Name is the name of the check.
	Name string `json:"name"`
	// State is how it went.
	State CheckState `json:"state"`
	// Required is true when the base branch requires the check.
	Required bool `json:"required,omitempty"`
}

// Review is the latest review of one reviewer that is more than a comment.
type Review struct {
	// At is when it was submitted.
	At time.Time `json:"at"`
	// Author is the reviewer's login, empty when the account is gone.
	Author string `json:"author,omitempty"`
	// ChangesRequested is true when the review requests changes.
	ChangesRequested bool `json:"changes_requested,omitempty"`
}

// GateObserved is the payload of EventGateObserved: what GitHub says about a pull request that muster may merge. It
// holds no verdict; Gate derives that from the facts and the time of the event.
type GateObserved struct {
	// HeadAt is when the head commit was made.
	HeadAt time.Time `json:"head_at,omitzero"`
	// UpdatedAt is when the pull request changed last. A push changes it.
	UpdatedAt time.Time `json:"updated_at,omitzero"`
	// CreatedAt is when the pull request was opened.
	CreatedAt time.Time `json:"created_at,omitzero"`
	// URL is the pull request.
	URL string `json:"url"`
	// Reason says why the pull request could not be read. The other facts are not known then.
	Reason string `json:"reason,omitempty"`
	// State is whether the pull request is open, closed or merged.
	State PullRequestState `json:"state,omitempty"`
	// Mergeable is whether it has conflicts.
	Mergeable Mergeable `json:"mergeable,omitempty"`
	// MergeStatus is what else GitHub says about merging it.
	MergeStatus MergeStatus `json:"merge_status,omitempty"`
	// ReviewDecision is what the review rules say, empty without any.
	ReviewDecision ReviewDecision `json:"review_decision,omitempty"`
	// Base is the branch it is to be merged into.
	Base string `json:"base,omitempty"`
	// Head is the commit at its head. The checks are those of this commit.
	Head string `json:"head,omitempty"`
	// Checks are the checks of the head commit, the latest run of each.
	Checks []Check `json:"checks,omitempty"`
	// Reviews are the latest reviews of the reviewers.
	Reviews []Review `json:"reviews,omitempty"`
	// Closes are the issues of the same repository that a merge closes.
	Closes []int `json:"closes,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// OtherAuthor is true when someone else than the user that muster acts as opened the pull request.
	OtherAuthor bool `json:"other_author,omitempty"`
	// Draft is true for a draft.
	Draft bool `json:"draft,omitempty"`
	// BaseHasChecks is true when the last commit of the base branch has checks.
	BaseHasChecks bool `json:"base_has_checks,omitempty"`
	// Queued is true when GitHub merges the pull request by itself: it is in a merge queue or has auto-merge on.
	Queued bool `json:"queued,omitempty"`
}

// VerdictKind is what the merge gate says about a pull request.
type VerdictKind string

// Verdict kinds.
const (
	// VerdictPass is a pull request that can be merged at the commit in Detail.
	VerdictPass VerdictKind = "pass"
	// VerdictPending is one that waits for what Wait says.
	VerdictPending VerdictKind = "pending"
	// VerdictRed is one whose checks in Detail failed.
	VerdictRed VerdictKind = "red"
	// VerdictConflict is one that has conflicts with the branch in Detail.
	VerdictConflict VerdictKind = "conflict"
	// VerdictBehind is one that must be brought up to date with the branch in Detail.
	VerdictBehind VerdictKind = "behind"
	// VerdictChangesRequested is one for which a reviewer requested changes.
	VerdictChangesRequested VerdictKind = "changes-requested"
	VerdictDraft            VerdictKind = "draft"
	VerdictMerged           VerdictKind = "merged"
	VerdictClosed           VerdictKind = "closed"
	// VerdictUnknown is one that could not be read or that is not the worker's, for the reason in Detail.
	VerdictUnknown VerdictKind = "unknown"
)

// Wait is what a pending pull request waits for.
type Wait string

// Waits.
const (
	// WaitChecks is for the checks in Detail, or for the first one when Detail is empty.
	WaitChecks Wait = "ci"
	// WaitReview is for a review, also a new one after changes were requested and something was pushed.
	WaitReview Wait = "review"
	// WaitMergeable is for GitHub to find out whether there are conflicts.
	WaitMergeable Wait = "mergeable"
	// WaitApproval is for a person to approve or run again the checks in Detail. Nothing muster or the worker does helps.
	WaitApproval Wait = "approval"
	// WaitBlocked is for a rule of the repository that muster does not know more about.
	WaitBlocked Wait = "blocked"
)

// Verdict is what the merge gate says about a pull request. The zero Verdict is one that was not looked at yet.
type Verdict struct {
	// Kind is the verdict.
	Kind VerdictKind `json:"kind"`
	// Wait is set if and only if Kind is VerdictPending.
	Wait Wait `json:"wait,omitempty"`
	// Detail is the commit, the checks separated by commas, the base branch or the reason, by kind.
	Detail string `json:"detail,omitempty"`
}

// String returns the verdict in one line, such as "pass <sha>", "pending ci a,b" or "draft".
func (v *Verdict) String() string {
	return strings.Join(slices.DeleteFunc([]string{string(v.Kind), string(v.Wait), v.Detail}, func(s string) bool {
		return s == ""
	}), " ")
}

// same reports whether o says nothing new compared with v. Of a pull request that waits only what it waits for counts,
// and of one that cannot be read only that.
func (v *Verdict) same(o *Verdict) bool {
	if v.Kind == VerdictPending || v.Kind == VerdictUnknown {
		return v.Kind == o.Kind && v.Wait == o.Wait
	}

	return *v == *o
}

// Gate is the merge gate: it returns the verdict on the pull request with the facts o at the time now. It is pure, and
// the first verdict that applies wins.
//
// The checks that the base branch requires count, and when none of them is required all do. A request for changes counts
// until something is pushed; then the pull request waits for another review.
func Gate(o *GateObserved, now time.Time) Verdict {
	failed, pending, needsUser := countedChecks(o.Checks)
	requestedAt, requested := changesRequested(o)

	switch {
	case o.Reason != "":
		return Verdict{Kind: VerdictUnknown, Detail: o.Reason}
	case o.State == PullRequestMerged:
		return Verdict{Kind: VerdictMerged}
	case o.State == PullRequestClosed:
		return Verdict{Kind: VerdictClosed}
	case o.Draft:
		return Verdict{Kind: VerdictDraft}
	case o.Mergeable == MergeableConflicting || o.MergeStatus == MergeStatusDirty:
		return Verdict{Kind: VerdictConflict, Detail: o.Base}
	case requested && !requestedAt.Before(o.HeadAt):
		return Verdict{Kind: VerdictChangesRequested}
	case failed != "":
		return Verdict{Kind: VerdictRed, Detail: failed}
	case pending != "":
		return Verdict{Kind: VerdictPending, Wait: WaitChecks, Detail: pending}
	case awaitsChecks(o, now):
		return Verdict{Kind: VerdictPending, Wait: WaitChecks}
	case o.MergeStatus == MergeStatusBehind:
		return Verdict{Kind: VerdictBehind, Detail: o.Base}
	case needsUser != "":
		return Verdict{Kind: VerdictPending, Wait: WaitApproval, Detail: needsUser}
	case requested || o.ReviewDecision == ReviewRequired:
		return Verdict{Kind: VerdictPending, Wait: WaitReview}
	case o.Mergeable != MergeableYes || o.MergeStatus == MergeStatusUnknown:
		return Verdict{Kind: VerdictPending, Wait: WaitMergeable}
	case o.MergeStatus == MergeStatusBlocked:
		return Verdict{Kind: VerdictPending, Wait: WaitBlocked}
	default:
		return Verdict{Kind: VerdictPass, Detail: o.Head}
	}
}

// countedChecks returns the names of those checks that count and failed, of those that have not finished and of those
// that wait for a person, each sorted and separated by commas.
func countedChecks(checks []Check) (failed, pending, needsUser string) {
	required := slices.ContainsFunc(checks, func(c Check) bool { return c.Required })

	names := func(state CheckState) string {
		var out []string

		for i := range checks {
			if checks[i].State == state && (checks[i].Required || !required) {
				out = append(out, checks[i].Name)
			}
		}

		slices.Sort(out)

		return strings.Join(slices.Compact(out), ",")
	}

	return names(CheckFailed), names(CheckPending), names(CheckNeedsUser)
}

// changesRequested reports whether changes are requested and when that was last done, zero when it is not known. Without
// review rules the latest reviews decide.
func changesRequested(o *GateObserved) (at time.Time, requested bool) {
	for i := range o.Reviews {
		if r := &o.Reviews[i]; r.ChangesRequested {
			requested = true

			if r.At.After(at) {
				at = r.At
			}
		}
	}

	if o.ReviewDecision != "" {
		requested = o.ReviewDecision == ReviewChangesRequested
	}

	return at, requested
}

// notOwn says why the pull request with the facts o cannot be the one of w, or is empty. A worker writes the URL of its
// pull request itself, so it may be wrong.
func (w *Worker) notOwn(o *GateObserved) string {
	switch {
	case o.OtherAuthor:
		return "someone else opened it"
	case len(o.Closes) > 0 && !slices.Contains(o.Closes, w.Issue):
		return fmt.Sprintf("it closes #%d and not #%d", o.Closes[0], w.Issue)
	case !o.CreatedAt.IsZero() && o.CreatedAt.Before(w.RequestedAt.Add(-ownGrace)):
		return "it is older than the worker"
	default:
		return ""
	}
}

// awaitsChecks reports whether more checks of a pull request may still come. With a required one GitHub blocks the
// merge itself until all required ones are there.
func awaitsChecks(o *GateObserved, now time.Time) bool {
	if slices.ContainsFunc(o.Checks, func(c Check) bool { return c.Required }) {
		return false
	}

	pushed := o.HeadAt
	if o.UpdatedAt.After(pushed) {
		pushed = o.UpdatedAt
	}

	if o.BaseHasChecks && len(o.Checks) == 0 {
		return now.Sub(pushed) < checksGrace
	}

	return now.Sub(pushed) < noChecksGrace
}

// GateNews reports whether o, seen at the time now, is worth an event: the verdict is another one, the pull request is
// not the worker's, something about a merge that was asked for changed, or it is time to ask for one, to send the pull
// request back to its worker or to give up on it.
func GateNews(s *State, o *GateObserved, now time.Time) bool {
	w := s.Workers[o.Issue]
	next := w.gated(o, s.Run.Config.NoMerge, now)

	return !next.Gate.same(&w.Gate) || next.Merge != w.Merge || next.Fix != w.Fix || next.PullRequest != w.PullRequest
}

// applyGateObserved records what the merge gate says about a pull request that waits to be merged.
func applyGateObserved(s *State, e *Event) error {
	var p GateObserved
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, ok := s.Workers[p.Issue]
	if !ok || !w.WaitsForMerge() {
		return invalidEvent(e, fmt.Sprintf("the worker of issue #%d waits for no pull request", p.Issue))
	}

	next := w.gated(&p, s.Run.Config.NoMerge, e.Time)

	switch {
	case p.Reason != "":
	case next.PullRequest == PullRequestNone:
		s.Backlog.Stale = true
	case p.State == PullRequestOpen:
		next.PullRequest = PullRequestOpen
	case p.State == PullRequestMerged:
		s.settleMerged(&next, e.Time)

		// A head that is known is kept when this look does not tell one.
		if p.Head != "" {
			next.MergedHead = p.Head
		}
	case p.State == PullRequestClosed:
		next.PullRequest = PullRequestClosed
		s.Backlog.Stale = true
	default:
		return invalidEvent(e, fmt.Sprintf("unknown state %q", p.State))
	}

	s.setWorker(&next)

	return nil
}
