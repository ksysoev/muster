package core

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxTriageTries is how many sessions may end without a usable verdict for an issue before it is left to the user.
	MaxTriageTries = 2
	// MaxApplyTries is how many times applying a verdict may fail before the issue is left to the user.
	MaxApplyTries = 3
	// MaxTriageRounds is how many verdicts on one issue a run applies, as the issue may get the triage label again and again.
	MaxTriageRounds = 3
	// maxTriageBatch is how many issues one session judges at most, so that it can finish in its time.
	maxTriageBatch = 20
	// closedWindow is how long ago an issue may have been closed to be shown to the triage session.
	closedWindow = 90 * 24 * time.Hour
	// maxVerdictText is the most characters of a text of a verdict that are kept. It ends up in a comment.
	maxVerdictText = 2000
	// triageCommand is the ID of CommandRunTriage. Only one triage runs at a time.
	triageCommand = "run_triage"
)

var (
	// emailPattern matches an email address.
	emailPattern = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	// encodedAt matches the ways to write an @ that Markdown shows as one.
	encodedAt = regexp.MustCompile(`(?i)&(#0*64|#x0*40|commat);?`)
	// mentionPattern matches the beginning of what may mention an account or a team on GitHub.
	mentionPattern = regexp.MustCompile(`@([A-Za-z0-9])`)
)

// TriageDecision is what a triage session says is to become of an issue.
type TriageDecision string

// Triage decisions. A session may report others, which are never applied.
const (
	// TriageAccept is an issue that can be worked on.
	TriageAccept TriageDecision = "accept"
	// TriageReview is an issue that a person has to decide on.
	TriageReview TriageDecision = "review"
	// TriageDuplicate is an issue that another open one covers. It is closed.
	TriageDuplicate TriageDecision = "duplicate"
)

// TriageVerdict is what a triage session says about one issue, as it reported it.
type TriageVerdict struct {
	// Decision is what is to become of the issue.
	Decision TriageDecision `json:"verdict"`
	// Reason says why, for the comment on the issue.
	Reason string `json:"reason,omitempty"`
	// Question is what a person has to answer when Decision is TriageReview.
	Question string `json:"question,omitempty"`
	// Detail is what a duplicate says that the original does not.
	Detail string `json:"detail,omitempty"`
	// OriginalText is what the session gave as the original of a duplicate when that is no issue number, such as an issue
	// of another repository.
	OriginalText string `json:"duplicate_of_text,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// Original is the issue that covers a duplicate, 0 for the other decisions.
	Original int `json:"duplicate_of,omitempty"`
}

// Accepted reports whether the issue can be worked on.
func (v *TriageVerdict) Accepted() bool { return v.Decision == TriageAccept }

// toReview returns v, a duplicate that is not to be closed, as a verdict that asks a person question.
func (v *TriageVerdict) toReview(question string) TriageVerdict {
	out := *v
	out.Decision, out.Question, out.Detail = TriageReview, question, ""

	if v.Detail != "" {
		out.Reason = strings.TrimSpace(v.Reason + "\n\nWhat this issue adds: " + v.Detail)
	}

	return out
}

// held returns v as it is to be applied to an issue of author: an accept of an issue whose author does not belong to the
// project becomes a question to a person, as a worker follows what the issue says. viewer is the account muster acts as.
func (v *TriageVerdict) held(author Author, viewer string) TriageVerdict {
	out := *v
	if !v.Accepted() || author.belongs(viewer) {
		return out
	}

	who := author.outsider()

	// The question is all that the user is shown, so it has the reason, too.
	out.Decision, out.Reason = TriageReview, ""
	out.Question = "Is this to be worked on? " + who + ", so a person has to decide. Triage would accept it: " + v.Reason

	return out
}

// unusable says why v cannot be applied, or returns "" when it can.
func (v *TriageVerdict) unusable() string {
	switch v.Decision {
	case TriageAccept:
	case TriageReview:
		if v.Question == "" {
			return "the verdict review has no question"
		}
	case TriageDuplicate:
		if v.Original <= 0 && v.OriginalText == "" {
			return "the verdict duplicate names no issue"
		}
	default:
		return fmt.Sprintf("unknown verdict %q", v.Decision)
	}

	if v.Reason == "" {
		return "the verdict " + string(v.Decision) + " has no reason"
	}

	return ""
}

// publishable returns s, a text that ends up in a comment, without surrounding white space and cut to maxVerdictText. Email
// addresses are taken out, as a session may know the address of the user's account. Mentions get an invisible character
// after the @, so that nobody is notified in the user's name.
func publishable(s string) string {
	s = encodedAt.ReplaceAllString(s, "@")
	s = strings.TrimSpace(emailPattern.ReplaceAllString(s, "(email address)"))
	s = mentionPattern.ReplaceAllString(s, "@\u200b$1")

	if runes := []rune(s); len(runes) > maxVerdictText {
		return string(runes[:maxVerdictText-1]) + "…"
	}

	return s
}

// trimmed returns v with its texts made publishable.
func (v *TriageVerdict) trimmed() TriageVerdict {
	out := *v
	out.Reason, out.Question = publishable(v.Reason), publishable(v.Question)
	out.Detail, out.OriginalText = publishable(v.Detail), publishable(v.OriginalText)

	return out
}

// comment returns the body of the comment that tells about v on its issue. It ends in marker.
func (v *TriageVerdict) comment(marker string) string {
	var text string

	switch v.Decision {
	case TriageAccept:
		text = "**Triage: accepted.** " + v.Reason
	case TriageDuplicate:
		text = "**Triage: duplicate of " + issueRef(v.Original) + ".** " + v.Reason
	default:
		text = "**Triage: needs review.** " + v.Question
		if v.Reason != "" {
			text += "\n\n" + v.Reason
		}
	}

	return text + "\n\n" + marker
}

// issueRef returns issue as GitHub links it.
func issueRef(issue int) string { return "#" + strconv.Itoa(issue) }

// triageMarker returns the marker of the comment that key stands for.
func triageMarker(key string) string { return "<!-- muster-triage: " + key + " -->" }

// VerdictOutcome is what became of a verdict.
type VerdictOutcome string

// Verdict outcomes.
const (
	// VerdictApplied is a verdict that was commented on the issue and whose labels are set.
	VerdictApplied VerdictOutcome = "applied"
	// VerdictLeftAlone is one whose issue was closed, was reopened, lost the triage label or was not in the VerdictScope any
	// more before the verdict was applied.
	VerdictLeftAlone VerdictOutcome = "left_alone"
	// VerdictClosedDuplicate is a verdict TriageDuplicate that was commented on the issue, which is closed now.
	VerdictClosedDuplicate VerdictOutcome = "closed"
	// VerdictOriginalClosed is a verdict TriageDuplicate that was not applied, as the original is not open any more. A
	// person is asked instead.
	VerdictOriginalClosed VerdictOutcome = "original_closed"
	// VerdictOriginalMissing is one that was not applied, as the repository has no issue with the number of the original. A
	// person is asked instead.
	VerdictOriginalMissing VerdictOutcome = "original_missing"
	// VerdictOriginalInProgress is one that was not applied, as it has a detail and the original is being worked on already.
	// Nobody would read the detail there, so a person is asked instead.
	VerdictOriginalInProgress VerdictOutcome = "original_in_progress"
	// VerdictOriginalOutside is one that was not applied, as the run is limited to a milestone and the original is not in it.
	// The run starts no work on the original, so a person is asked instead.
	VerdictOriginalOutside VerdictOutcome = "original_outside"
	// VerdictOriginalWaits is one that was not applied, as the original waits for a person itself. A person is asked about
	// both, so that the work does not wait for a decision that this issue would not have needed.
	VerdictOriginalWaits VerdictOutcome = "original_waits"
	// VerdictAuthorOutside is one that was not applied, as the duplicate has a detail and its author is not part of the
	// project. The detail would be commented on the original under the user's account, so a person is asked instead.
	VerdictAuthorOutside VerdictOutcome = "author_outside"
)

// Triage is what a run knows of the triage of its issues.
type Triage struct {
	// StartedAt is when the session that goes on was started, zero when there is none.
	StartedAt time.Time `json:"started_at,omitzero"`
	// Issues holds what is known of the triage of an issue, by number, until the issue gets the triage label again.
	Issues map[int]TriagedIssue `json:"issues,omitempty"`
	// Limit is the usage limit that a session ended at, or nil when none keeps the triage from starting a session.
	Limit *TriageLimit `json:"limit,omitempty"`
	// Judging holds the issues that the session which goes on judges, in queue order. It is empty when there is none.
	Judging []int `json:"judging,omitempty"`
	// Authors holds who opened the issues in Judging, by number. It is nil in a log from before that was recorded.
	Authors map[int]Author `json:"authors,omitempty"`
	// Verdicts holds every verdict of the run that was applied, in that order.
	Verdicts []TriageVerdict `json:"verdicts,omitempty"`
}

// TriagedIssue is how far the triage of an issue is.
type TriagedIssue struct {
	// SettledAt is when Outcome was recorded.
	SettledAt time.Time `json:"settled_at,omitzero"`
	// Verdict is the usable verdict, or nil while there is none.
	Verdict *TriageVerdict `json:"verdict,omitempty"`
	// Key tells the verdict from every other one, also from those of other runs.
	Key string `json:"key,omitempty"`
	// Outcome is what became of Verdict, empty until it is applied.
	Outcome VerdictOutcome `json:"outcome,omitempty"`
	// Reason says why the last session gave no usable verdict, or why applying it failed last.
	Reason string `json:"reason,omitempty"`
	// Outsider says that the author of the duplicate in Verdict is not part of the project, such as "Its author, x, is not
	// part of the project". It is empty for any other verdict and for a duplicate without a detail.
	Outsider string `json:"outsider,omitempty"`
	// Tries is the number of sessions that gave no usable verdict.
	Tries int `json:"tries,omitempty"`
	// Failures is the number of times applying the verdict failed.
	Failures int `json:"failures,omitempty"`
	// Rounds is the number of verdicts on the issue that were applied.
	Rounds int `json:"rounds,omitempty"`
	// Stuck is true when the issue still had the triage label long after a verdict was applied. It is left to the user, as
	// something else sets the label.
	Stuck bool `json:"stuck,omitempty"`
	// Unlabeled is true once a read of the backlog showed the issue without the triage label after Outcome was
	// recorded. When it has the label again after that, it is triaged again.
	Unlabeled bool `json:"unlabeled,omitempty"`
	// Limited is true when the last session ended at a usage limit whose reset the run does not wait for. The issue is left
	// to the user for the rest of the run.
	Limited bool `json:"limited,omitempty"`
}

// waits reports whether the verdict of t is still to be applied.
func (t *TriagedIssue) waits() bool {
	return t.Verdict != nil && t.Outcome == "" && t.Failures < MaxApplyTries
}

// mayBeJudged reports whether a session may judge the issue of t.
func (t *TriagedIssue) mayBeJudged() bool {
	return t.Verdict == nil && !t.Limited && t.Tries < MaxTriageTries && t.Rounds < MaxTriageRounds
}

// lags reports whether the verdict of t was applied and no read of the backlog has shown that yet.
func (t *TriagedIssue) lags() bool { return t.Outcome != "" && !t.Unlabeled && !t.Stuck }

// closes reports whether the verdict of t is still to be applied and closes the issue.
func (t *TriagedIssue) closes() bool { return t.waits() && t.Verdict.Decision == TriageDuplicate }

// closedLately reports whether t was closed as a duplicate and no read of the backlog has shown that yet.
func (t *TriagedIssue) closedLately() bool { return t.Outcome == VerdictClosedDuplicate && t.lags() }

// VerdictWaits reports whether a verdict on issue is still to be applied. One that closes an issue with a worker is not.
func VerdictWaits(s *State, issue int) bool {
	t := s.Triage.Issues[issue]
	_, taken := s.Workers[issue]

	return t.waits() && (!taken || !t.closes())
}

// VerdictScope tells whether an issue, as it was just read, is still one that the run may change. It follows the rules by
// which BuildQueue leaves issues out, so that an issue which is left alone is not judged again right away.
type VerdictScope struct {
	viewer          string
	milestone       string
	milestoneNumber int
}

// NewVerdictScope returns the scope of the run with the state s, as of the last read of the backlog.
func NewVerdictScope(s *State) VerdictScope {
	return VerdictScope{viewer: s.Backlog.Viewer, milestone: s.Backlog.Milestone, milestoneNumber: s.Backlog.MilestoneNumber}
}

// Has reports whether issue is not assigned to someone else, has no open pull request and is in the milestone of the run,
// if that has one. It says nothing about whether the issue is open or has the triage label.
func (v *VerdictScope) Has(issue *IssueState) bool {
	return !assignedToOther(issue.Assignees, v.viewer) && !issue.HasPR && v.InMilestone(issue)
}

// InMilestone reports whether issue is in the milestone of the run. The title only counts when the number is not known, as
// the milestone may have been renamed since the backlog was read.
func (v *VerdictScope) InMilestone(issue *IssueState) bool {
	switch {
	case v.milestoneNumber != 0:
		return issue.MilestoneNumber == v.milestoneNumber
	case v.milestone != "":
		return issue.Milestone == v.milestone
	default:
		return true
	}
}

// awaitsDetail reports whether issue is the original of a duplicate whose detail is still to be commented on it. A worker
// reads the comments when it starts, so it is not started before.
func (s *State) awaitsDetail(issue int) bool {
	for duplicate := range s.Triage.Issues {
		t := s.Triage.Issues[duplicate]
		if s.closesDuplicate(duplicate) && VerdictWaits(s, duplicate) && t.Verdict.Original == issue && t.Verdict.Detail != "" &&
			t.Outsider == "" {
			return true
		}
	}

	return false
}

// closesDuplicate reports whether muster is about to close issue as a duplicate, or did so and was stopped before it could
// record that.
func (s *State) closesDuplicate(issue int) bool {
	t := s.Triage.Issues[issue]

	return s.Run.Config.Triage && t.closes()
}

// TriageTask is one issue to judge.
type TriageTask struct {
	// Author is who opened the issue, or nil when the log does not say.
	Author *Author `json:"author,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// Source is the issue that Issue follows up on, 0 when it is no follow-up or names none.
	Source int `json:"source,omitempty"`
}

// RunTriage is the payload of CommandRunTriage.
type RunTriage struct {
	// ClosedSince is how far back the closed issues matter.
	ClosedSince time.Time `json:"closed_since"`
	// Repo is the repository as "owner/repo".
	Repo string `json:"repo"`
	// Milestone is the title of the milestone the run is limited to, or empty for all open issues.
	Milestone string `json:"milestone,omitempty"`
	// Tasks are the issues to judge, in queue order.
	Tasks []TriageTask `json:"tasks"`
}

// issues returns the numbers of the issues to judge.
func (r *RunTriage) issues() []int {
	issues := make([]int, 0, len(r.Tasks))
	for _, t := range r.Tasks {
		issues = append(issues, t.Issue)
	}

	return issues
}

// Label is a label of the repository.
type Label struct {
	// Name is the label's name.
	Name string `json:"name"`
	// Color is its color as six hex digits, used when it has to be created.
	Color string `json:"color"`
	// Description is its description, used when it has to be created.
	Description string `json:"description"`
}

// ApplyVerdict is the payload of CommandApplyVerdict.
type ApplyVerdict struct {
	// AddLabel is the label to add, or nil for none. It is added before RemoveLabel is removed, so that the issue is never
	// without both and taken for one that can be started.
	AddLabel *Label `json:"add_label,omitempty"`
	// Duplicate says what the issue is closed as a duplicate of, or is nil for an issue that stays open.
	Duplicate *DuplicateOf `json:"duplicate,omitempty"`
	// Repo is the repository as "owner/repo".
	Repo string `json:"repo"`
	// Decision is the verdict.
	Decision TriageDecision `json:"verdict"`
	// Comment is the body of the comment on the issue. It contains Marker.
	Comment string `json:"comment"`
	// Marker is a text that no other comment contains. An issue with a comment that does is not commented again.
	Marker string `json:"marker"`
	// RemoveLabel is the name of the label to remove, ignoring case. An issue that does not have it is left alone.
	RemoveLabel string `json:"remove_label"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// DuplicateOf is what ApplyVerdict needs to close an issue as a duplicate.
type DuplicateOf struct {
	// Comment is the body of the comment on the original, which contains Marker. It is empty when there is nothing to add.
	Comment string `json:"comment,omitempty"`
	// Marker is a text that no other comment contains. An original with a comment that does is not commented again.
	Marker string `json:"marker"`
	// PullRequest is the URL of the pull request for the original that the run knows of, set only when InProgress is.
	PullRequest string `json:"pull_request,omitempty"`
	// Original is the number of the issue that covers the duplicate. The duplicate is only closed while that is open.
	Original int `json:"original"`
	// Outsider is true when the author of the duplicate is not part of the project and Comment is not empty. Comment is
	// never written then: the duplicate is not closed and a person is asked instead, once the original allows to close it.
	Outsider bool `json:"outsider,omitempty"`
	// Waits is true when an earlier session of the run left the original to a person and that verdict is not on GitHub yet.
	// The duplicate is not closed then, and neither is it when the original has the review label as it is read.
	Waits bool `json:"waits,omitempty"`
	// InProgress is true when Comment is not empty and the run is working on the original. The duplicate is not closed then,
	// and neither is it when Comment is not empty and an open pull request closes the original.
	InProgress bool `json:"in_progress,omitempty"`
}

// TriageStarted is the payload of EventTriageStarted.
type TriageStarted struct {
	// Authors holds who opened each of Issues, by number. It is recorded here because an issue may be gone from the backlog
	// when its verdict comes. It is nil in a log from before it was recorded, whose verdicts are taken as they are.
	Authors map[int]Author `json:"authors,omitempty"`
	// Issues are the issues that the session judges.
	Issues []int `json:"issues"`
}

// NewTriageStarted returns the payload that records the start of the session cmd asks for. An author that cmd does not
// name is recorded as one that is not known.
func NewTriageStarted(cmd *RunTriage) TriageStarted {
	authors := make(map[int]Author, len(cmd.Tasks))

	for _, t := range cmd.Tasks {
		authors[t.Issue] = Author{}
		if t.Author != nil {
			authors[t.Issue] = *t.Author
		}
	}

	return TriageStarted{Issues: cmd.issues(), Authors: authors}
}

// TriageFinished is the payload of EventTriageFinished.
type TriageFinished struct {
	// Limit is the usage limit that the session ended at, or nil. An issue without a usable verdict had no try then.
	Limit *UsageLimit `json:"limit,omitempty"`
	// Reason says why the session failed, empty when it did not.
	Reason string `json:"reason,omitempty"`
	// Verdicts are the verdicts as the session reported them. Those that cannot be used are ignored.
	Verdicts []TriageVerdict `json:"verdicts,omitempty"`
}

// VerdictSettled is the payload of EventVerdictApplied.
type VerdictSettled struct {
	// Outcome is what became of the verdict.
	Outcome VerdictOutcome `json:"outcome"`
	// Decision is the verdict.
	Decision TriageDecision `json:"verdict"`
	// PullRequest is the URL of the pull request for the original when Outcome is VerdictOriginalInProgress, which is open or
	// was merged a moment ago. It is empty when there is none.
	PullRequest string `json:"pull_request,omitempty"`
	// Milestone is the title of the original's milestone when Outcome is VerdictOriginalOutside, empty when it has none.
	Milestone string `json:"milestone,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// VerdictFailed is the payload of EventVerdictFailed.
type VerdictFailed struct {
	// Reason says why.
	Reason string `json:"reason"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// TriageUnsettled reports whether GitHub is to be looked at again soon because of the triage: a verdict could not be
// applied yet, the backlog does not show it yet, or GitHub failed the triage.
func TriageUnsettled(s *State) bool {
	if !s.Run.Config.Triage {
		return false
	}

	if _, failing := s.degraded(CallTriage); failing {
		return true
	}

	return s.verdictsOpen()
}

// Triaging reports whether the run has something to triage: a session that goes on, an issue that waits for one or a
// verdict to be applied. While a usage limit keeps sessions from starting, an issue that waits for one is nothing to triage.
func Triaging(s *State) bool {
	return s.triaging() || (s.Triage.Limit == nil && len(newSchedule(s).untriaged()) > 0)
}

// verdictsOpen reports whether a verdict is still to be applied or to be seen in the backlog.
func (s *State) verdictsOpen() bool {
	for issue := range s.Triage.Issues {
		if t := s.Triage.Issues[issue]; t.waits() || t.lags() {
			return true
		}
	}

	return false
}

// setTriaged replaces what s knows of the triage of issue. It does not change the map that other states share.
func (s *State) setTriaged(issue int, t *TriagedIssue) {
	s.Triage.Issues = maps.Clone(s.Triage.Issues)
	if s.Triage.Issues == nil {
		s.Triage.Issues = make(map[int]TriagedIssue, 1)
	}

	s.Triage.Issues[issue] = *t
}

// dropTriaged forgets the triage of every issue that match returns true for.
func (s *State) dropTriaged(match func(issue int, t *TriagedIssue) bool) {
	s.Triage.Issues = maps.Clone(s.Triage.Issues)
	maps.DeleteFunc(s.Triage.Issues, func(issue int, t TriagedIssue) bool { return match(issue, &t) })

	if len(s.Triage.Issues) == 0 {
		s.Triage.Issues = nil
	}
}

// endSession forgets the triage session that goes on.
func (s *State) endSession() {
	s.Triage.StartedAt, s.Triage.Judging, s.Triage.Authors = time.Time{}, nil, nil
}

// resumeTriage prepares the triage for a run that goes on at the time at: a session that was cut short is over and was no try, and what
// failed is tried again.
func (s *State) resumeTriage(at time.Time) {
	s.endSession()

	s.dropTriaged(func(_ int, t *TriagedIssue) bool { return t.Verdict == nil })

	for issue := range s.Triage.Issues {
		t := s.Triage.Issues[issue]
		t.Failures = 0

		// Nobody looked meanwhile, so an issue that has the label now got it again.
		if t.Stuck || t.lags() && at.Sub(t.SettledAt) >= closeGrace {
			t.Stuck, t.Unlabeled = false, true
		}

		s.setTriaged(issue, &t)
	}
}

// untriaged returns the issues of the queue that wait for a verdict and may still get one, those that are being judged
// included. An issue that had a worker is not among them. There are none once a worker could not be started, as the run
// only comes to its end then, nor at a usage limit whose reset the run does not wait for.
func (sc *schedule) untriaged() []TriageTask {
	if _, _, refused := countWorkers(sc.state); refused || !sc.state.Run.Config.Triage {
		return nil
	}

	if l := sc.state.Triage.Limit; l != nil && !l.Waits() {
		return nil
	}

	var tasks []TriageTask

	for i := range sc.queue {
		item := &sc.queue[i]
		if _, taken := sc.state.Workers[item.Number]; taken || item.Status != StatusNeedsTriage {
			continue
		}

		if t := sc.state.Triage.Issues[item.Number]; t.mayBeJudged() {
			tasks = append(tasks, TriageTask{
				Issue: item.Number, Source: item.Source, Author: sc.state.Backlog.Tasks[item.Number].Author,
			})
		}
	}

	return tasks
}

// triaging reports whether the run has a triage to finish: a session that goes on or a verdict to be applied.
func (s *State) triaging() bool {
	return len(s.Triage.Judging) > 0 || (s.Run.Config.Triage && s.verdictsOpen())
}

// triageCommands returns the command that starts a triage of the issues that wait for one, the first maxTriageBatch of
// them, unless one goes on or a usage limit is reached.
func (sc *schedule) triageCommands() ([]Command, error) {
	s := sc.state

	tasks := sc.untriaged()
	if len(tasks) == 0 || len(s.Triage.Judging) > 0 || s.Triage.Limit != nil {
		return nil, nil
	}

	tasks = tasks[:min(len(tasks), maxTriageBatch)]

	cmd, err := newCommand(triageCommand, CommandRunTriage, RunTriage{
		Repo: s.Backlog.Repo, Milestone: s.Backlog.Milestone, Tasks: tasks, ClosedSince: s.Backlog.ObservedAt.Add(-closedWindow),
	})
	if err != nil {
		return nil, err
	}

	return []Command{cmd}, nil
}

// verdictCommands returns the commands that apply the verdicts that were not applied yet: accepted issues first, then
// by number. A duplicate waits until its original was accepted on GitHub, too.
func verdictCommands(s *State) ([]Command, error) {
	if !s.Run.active() || !s.Run.Config.Triage {
		return nil, nil
	}

	var accepts, others []Command

	for _, issue := range slices.Sorted(maps.Keys(s.Triage.Issues)) {
		t := s.Triage.Issues[issue]
		if !VerdictWaits(s, issue) {
			continue
		}

		if original := s.Triage.Issues[t.Verdict.Original]; t.closes() && original.waits() && original.Verdict.Accepted() {
			continue
		}

		cmd, err := newCommand("apply_verdict/"+strconv.Itoa(issue), CommandApplyVerdict, s.verdictPayload(&t))
		if err != nil {
			return nil, err
		}

		if t.Verdict.Accepted() {
			accepts = append(accepts, cmd)
		} else {
			others = append(others, cmd)
		}
	}

	return append(accepts, others...), nil
}

// verdictPayload returns what applies the verdict of t to its issue.
func (s *State) verdictPayload(t *TriagedIssue) ApplyVerdict {
	p := t.apply(s.Backlog.Repo)
	if p.Duplicate == nil {
		return p
	}

	if original := s.Triage.Issues[p.Duplicate.Original]; original.waits() && original.Verdict.Decision == TriageReview {
		p.Duplicate.Waits = true
	}

	if p.Duplicate.Comment != "" {
		p.Duplicate.InProgress, p.Duplicate.PullRequest = InProgress(s, p.Duplicate.Original)
	}

	return p
}

// InProgress reports whether the run is working on issue, and the pull request that it has for it, if any: its worker is
// active, or left a pull request that is not known to be merged or closed, or that was merged a moment ago, so that GitHub
// may yet close the issue. A worker that ended without a pull request is done with it.
func InProgress(s *State, issue int) (working bool, pr string) {
	w, ok := s.Workers[issue]
	if !ok {
		return false, ""
	}

	// A pull request that is only gone from the issue may have been closed without a merge.
	merged := w.PullRequest == PullRequestMerged && closing(&s.Backlog, &w)
	if merged || w.PullRequest.maybeOpen() {
		pr = w.PRURL()
	}

	return w.Active() || merged || pr != "", pr
}

// apply returns what applies the verdict of t to its issue in repo.
func (t *TriagedIssue) apply(repo string) ApplyVerdict {
	v, rules, marker := t.Verdict, DefaultRules(), triageMarker(t.Key)

	p := ApplyVerdict{
		Repo: repo, Issue: v.Issue, Decision: v.Decision, Comment: v.comment(marker), Marker: marker, RemoveLabel: rules.TriageLabel,
	}

	switch v.Decision {
	case TriageReview:
		p.AddLabel = &Label{Name: rules.ReviewLabel, Color: "d93f0b", Description: "Waits for a person to decide"}
	case TriageDuplicate:
		// The verdicts of a session share their key, and the original may have a comment about its own.
		p.Duplicate = &DuplicateOf{
			Original: v.Original, Marker: triageMarker(t.Key + " duplicate " + strconv.Itoa(v.Issue)), Outsider: t.Outsider != "",
		}
		if v.Detail != "" {
			p.Duplicate.Comment = "**Triage: " + issueRef(v.Issue) + " is a duplicate of this issue.** What it adds, to be " +
				"checked and not a requirement: " + v.Detail + "\n\n" + p.Duplicate.Marker
		}
	default:
	}

	return p
}

// withVerdicts returns the commands that apply the verdicts that were not applied yet, followed by those of decide.
func withVerdicts(s *State) ([]Command, error) {
	verdicts, err := verdictCommands(s)
	if err != nil {
		return nil, err
	}

	next, err := decide(s)
	if err != nil {
		return nil, err
	}

	return append(verdicts, next...), nil
}

// applyTriageEvent records one step of the triage.
func applyTriageEvent(s *State, e *Event) error {
	switch e.Type {
	case EventTriageStarted:
		return applyTriageStarted(s, e)
	case EventTriageFinished:
		return applyTriageFinished(s, e)
	case EventVerdictApplied:
		return applyVerdictApplied(s, e)
	case EventVerdictFailed:
		return applyVerdictFailed(s, e)
	default:
		return unknownEvent(e)
	}
}

// applyTriageStarted records that a session is about to judge issues.
func applyTriageStarted(s *State, e *Event) error {
	var p TriageStarted
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	switch {
	case !s.Run.active():
		return invalidEvent(e, "run not active")
	case len(s.Triage.Judging) > 0:
		return invalidEvent(e, "a triage goes on already")
	case len(p.Issues) == 0:
		return invalidEvent(e, "no issues")
	}

	s.Triage.StartedAt, s.Triage.Judging, s.Triage.Authors, s.Triage.Limit = e.Time, p.Issues, p.Authors, nil

	return nil
}

// applyTriageFinished records the verdicts that can be used, and a try for each judged issue without one, unless the
// session ended at a usage limit. The session may have taken long, so nothing is decided and no verdict applied before the
// backlog is read again.
func applyTriageFinished(s *State, e *Event) error {
	if len(s.Triage.Judging) == 0 {
		return invalidEvent(e, "no triage goes on")
	}

	var p TriageFinished
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	batch := make(map[int]TriageDecision, len(s.Triage.Judging))

	for _, issue := range s.Triage.Judging {
		if verdict, reason := s.usableVerdict(&p, issue); reason == "" {
			batch[issue] = verdict.Decision
		}
	}

	var limit *TriageLimit
	if p.Limit != nil {
		limit = newTriageLimit(p.Limit, e.Time)
	}

	for _, issue := range s.Triage.Judging {
		verdict, reason := s.usableVerdict(&p, issue)
		if reason != "" {
			s.noVerdict(issue, reason, limit)

			continue
		}

		t := s.Triage.Issues[issue]
		t.Outsider = s.outsiderOf(&verdict, issue)

		if question := verdict.doubt(batch); question != "" {
			verdict = verdict.toReview(verdict.withOutsider(question, t.Outsider))
			t.Outsider = ""
		}

		t.Verdict, t.Reason = &verdict, ""
		t.Key = strconv.FormatInt(e.Time.Unix(), 10) + "-" + strconv.FormatUint(e.Seq, 10)
		s.setTriaged(issue, &t)
	}

	s.endSession()
	s.Backlog.Stale = true

	return nil
}

// outsiderOf returns who says that the author of issue is not part of the project when v is a duplicate with a detail, or "".
// A log from before the authors were recorded has none, and its duplicates are closed as they were.
func (s *State) outsiderOf(v *TriageVerdict, issue int) string {
	if v.Decision != TriageDuplicate || v.Detail == "" || s.Triage.Authors == nil {
		return ""
	}

	author := s.Triage.Authors[issue]
	if author.belongs(s.Backlog.Viewer) {
		return ""
	}

	return author.outsider()
}

// withOutsider returns question, which is asked about the duplicate v, with what the duplicate adds and who, a text from
// TriagedIssue.Outsider, says about its author. It is question as it is when who is empty.
func (v *TriageVerdict) withOutsider(question, who string) string {
	if who == "" {
		return question
	}

	question += " " + who + "."
	if !strings.Contains(question, v.Detail) {
		question += " It adds, which is to be checked and not a requirement: " + v.Detail
	}

	return question
}

// doubt returns what a person is asked about v when it is a duplicate that cannot be closed whatever GitHub says, or "".
// batch holds the usable verdicts of the session.
func (v *TriageVerdict) doubt(batch map[int]TriageDecision) string {
	if v.Decision != TriageDuplicate {
		return ""
	}

	original := issueRef(v.Original)

	switch decision := batch[v.Original]; {
	case v.Original <= 0:
		return "Is this a duplicate of " + v.OriginalText + ", which is no issue of this repository?"
	case v.Original == v.Issue:
		return "Which issue is this a duplicate of, if any? Triage named this one itself."
	case decision == TriageDuplicate:
		return "Is this a duplicate of " + original + "? Triage took that for a duplicate as well."
	case decision == TriageReview:
		return "Is this a duplicate of " + original + "? That one waits for a decision, too."
	default:
		return ""
	}
}

// usableVerdict returns the verdict of p for issue as it is to be applied, or why there is none that can be used. An issue
// of someone outside the project is not accepted, unless the log is from before the authors were recorded.
func (s *State) usableVerdict(p *TriageFinished, issue int) (verdict TriageVerdict, reason string) {
	verdict, reason = reportedVerdict(p, issue)
	if reason == "" && s.Triage.Authors != nil {
		verdict = verdict.held(s.Triage.Authors[issue], s.Backlog.Viewer)
	}

	return verdict, reason
}

// reportedVerdict returns the verdict of p for issue, or why there is none that can be used.
func reportedVerdict(p *TriageFinished, issue int) (verdict TriageVerdict, reason string) {
	found := false

	for i := range p.Verdicts {
		if p.Verdicts[i].Issue != issue {
			continue
		}

		if found {
			return TriageVerdict{}, "more than one verdict"
		}

		verdict, found = p.Verdicts[i].trimmed(), true
	}

	switch {
	case !found && p.Reason != "":
		return TriageVerdict{}, p.Reason
	case !found:
		return TriageVerdict{}, "no verdict"
	default:
		reason = verdict.unusable()

		return verdict, reason
	}
}

// waitingVerdict returns the triage of issue, whose verdict e says something about, or an error when no verdict waits.
func waitingVerdict(s *State, e *Event, issue int) (TriagedIssue, error) {
	t := s.Triage.Issues[issue]
	if !t.waits() {
		return TriagedIssue{}, invalidEvent(e, fmt.Sprintf("no verdict on issue #%d is to be applied", issue))
	}

	return t, nil
}

// applyVerdictApplied records what became of a verdict. The backlog is read again, as the issue may be ready now.
func applyVerdictApplied(s *State, e *Event) error {
	var p VerdictSettled
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	t, err := waitingVerdict(s, e, p.Issue)
	if err != nil {
		return err
	}

	if review, asks := reviewInstead(&p, t.Verdict, t.Outsider); asks {
		// The question gets a comment of its own, also when the one about the duplicate was written already.
		t.Verdict, t.Key, t.Failures, t.Reason, t.Outsider = &review, t.Key+" review", 0, "", ""
	} else {
		if err := t.settle(s, p.Outcome); err != nil {
			return invalidEvent(e, err.Error())
		}

		t.Outcome, t.SettledAt, t.Reason = p.Outcome, e.Time, ""
	}

	s.setTriaged(p.Issue, &t)
	s.Backlog.Stale = true

	return nil
}

// reviewInstead returns the verdict that asks a person about the duplicate v when p says that its original does not allow to
// close it. It returns false for any other outcome or verdict.
func reviewInstead(p *VerdictSettled, v *TriageVerdict, outsider string) (TriageVerdict, bool) {
	review, asks := reviewOf(p, v, outsider)
	if asks && p.Outcome != VerdictAuthorOutside {
		// The question is all that the user is shown, so it has the detail, too.
		review.Question = v.withOutsider(review.Question, outsider)
	}

	return review, asks
}

// reviewOf returns the verdict that asks a person about the duplicate v, as reviewInstead does, without what v adds when its
// author is not part of the project.
func reviewOf(p *VerdictSettled, v *TriageVerdict, outsider string) (TriageVerdict, bool) {
	if v.Decision != TriageDuplicate {
		return TriageVerdict{}, false
	}

	original := issueRef(v.Original)

	switch p.Outcome {
	case VerdictOriginalClosed:
		return v.toReview(original + " is closed. Does it really cover this issue?"), true
	case VerdictOriginalMissing:
		return v.toReview("Which issue is this a duplicate of, if any? Triage named " + original +
			", which is no issue of this repository."), true
	case VerdictOriginalInProgress:
		where := ""
		if p.PullRequest != "" {
			where = " in " + p.PullRequest
		}

		// The question is all that the user is shown, so it has the detail, and the reason need not repeat it.
		asked := *v
		asked.Detail = ""

		return asked.toReview(original + " is already being worked on" + where +
			". Does that cover this, which is to be checked and not a requirement: " + v.Detail), true
	case VerdictAuthorOutside:
		// The question is all that the user is shown, so it has the reason, too.
		asked := *v
		asked.Reason, asked.Detail = "", ""

		return asked.toReview("Is this a duplicate of " + original + "? " + outsider + ", and it adds: " + v.Detail +
			" Triage would close this one: " + v.Reason), true
	case VerdictOriginalOutside:
		where := "and has none"
		if p.Milestone != "" {
			where = `but in "` + publishable(p.Milestone) + `"`
		}

		// The question is all that the user is shown, so it has the reason, too.
		asked := *v
		asked.Reason = ""

		return asked.toReview("Is this a duplicate of " + original + ", which is not in the milestone of this run " + where +
			"? Triage would close this one: " + v.Reason), true
	case VerdictOriginalWaits:
		// The question is all that the user is shown, so it has the reason, too.
		asked := *v
		asked.Reason = ""

		return asked.toReview("Is this a duplicate of " + original + ", which waits for a decision itself? Triage would close this one: " +
			v.Reason), true
	default:
		return TriageVerdict{}, false
	}
}

// settle adds the verdict of t to those of the run when outcome says that it was applied. It returns an error for an
// outcome that the verdict cannot have.
func (t *TriagedIssue) settle(s *State, outcome VerdictOutcome) error {
	v := *t.Verdict

	switch {
	case outcome == VerdictLeftAlone:
		return nil
	case outcome == VerdictApplied && v.Decision == TriageDuplicate:
		// Older versions left duplicates to a person.
		v = v.toReview("Is this a duplicate of " + issueRef(v.Original) + "?")
		t.Verdict = &v
	case outcome == VerdictApplied:
	case outcome == VerdictClosedDuplicate && v.Decision == TriageDuplicate:
		// The user is told of it now, and not once more when it is gone from the backlog.
		s.Seen = maps.Clone(s.Seen)
		delete(s.Seen, v.Issue)
	default:
		return fmt.Errorf("a verdict %s cannot be %q", v.Decision, outcome)
	}

	s.Triage.Verdicts = append(slices.Clone(s.Triage.Verdicts), v)
	t.Rounds++

	return nil
}

// applyVerdictFailed records that a verdict could not be applied. It is tried again after the next read of the backlog.
func applyVerdictFailed(s *State, e *Event) error {
	var p VerdictFailed
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	t, err := waitingVerdict(s, e, p.Issue)
	if err != nil {
		return err
	}

	t.Failures++
	t.Reason = p.Reason
	s.setTriaged(p.Issue, &t)

	if t.Failures >= MaxApplyTries {
		// The issue needs the user now, who is told of it after another read and not with the end of the run.
		s.Backlog.Stale = true
	}

	return nil
}

// followTriage compares the triage with queue, the backlog that was just read: an issue that lost the triage label is
// settled, one that has it again is triaged anew, and the verdict on one that is not the run's any more is dropped. It
// returns the issues whose label muster itself removed since the last read, which are no news to the user.
func (s *State) followTriage(queue []QueueItem) (settled []int) {
	items := make(map[int]*QueueItem, len(queue))
	for i := range queue {
		items[queue[i].Number] = &queue[i]
	}

	for _, issue := range slices.Sorted(maps.Keys(s.Triage.Issues)) {
		t := s.Triage.Issues[issue]

		next := t.after(items[issue], s.Backlog.ObservedAt)

		switch {
		case !t.closes():
		case !VerdictWaits(s, issue):
			next = TriagedIssue{Rounds: t.Rounds}
		case items[issue] == nil && !slices.Contains(s.Backlog.OpenIssues, issue):
			// It may be muster that closed it before it was stopped. That is found out when the verdict is applied.
			next = t
		}

		if next.Unlabeled && !t.Unlabeled && t.Outcome == VerdictApplied {
			settled = append(settled, issue)
		}

		s.setTriaged(issue, &next)
	}

	s.dropTriaged(func(_ int, t *TriagedIssue) bool { return *t == TriagedIssue{} })

	return settled
}

// after returns t as it is once a read of the backlog at the time now showed the issue as item, nil when it is not in
// scope or closed. The number of rounds is kept whatever happens.
func (t *TriagedIssue) after(item *QueueItem, now time.Time) TriagedIssue {
	next, anew := *t, TriagedIssue{Rounds: t.Rounds}
	labeled := item != nil && hasLabel(item.Labels, DefaultRules().TriageLabel)

	switch {
	case t.waits():
		// Whether an issue without the label was changed by an earlier try is found out when the verdict is applied.
		if item == nil || (labeled && item.Status != StatusNeedsTriage) {
			return anew
		}
	case t.closedLately() && item != nil && now.Sub(t.SettledAt) < closeGrace:
		// GitHub may still show it as open for a moment.
	case t.Outcome != "" && !labeled:
		next.Unlabeled = true
	case t.Outcome == VerdictLeftAlone && item.Status != StatusNeedsTriage:
		// The queue shows by now why the issue was left alone, so nothing is waited for.
		return anew
	case t.Unlabeled:
		return anew
	case t.lags() && now.Sub(t.SettledAt) >= closeGrace:
		// GitHub may show an old label for a moment, but not for so long.
		if t.Outcome == VerdictLeftAlone || t.Outcome == VerdictClosedDuplicate {
			return anew
		}

		next.Stuck = true
	case t.Outcome == "" && !labeled:
		return anew
	}

	return next
}

// triageHolds reports whether the triage of issue, which has the triage label, is muster's to finish, so that it does not
// need the user.
func (sc *schedule) triageHolds(issue int) bool {
	s := sc.state
	t := s.Triage.Issues[issue]

	return (s.Run.Config.Triage && (t.waits() || t.lags())) || slices.Contains(s.Triage.Judging, issue) ||
		slices.ContainsFunc(sc.untriaged(), func(task TriageTask) bool { return task.Issue == issue })
}

// triageQuestion returns the question that triage asked about issue when it left the issue to a person, or "".
func (s *State) triageQuestion(issue int) string {
	if t := s.Triage.Issues[issue]; t.Outcome == VerdictApplied {
		return t.Verdict.Question
	}

	return ""
}
