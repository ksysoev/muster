package core

import (
	"encoding/json"
	"strings"
	"time"
)

// SchemaVersion is the version of the event format written to the log. A log line with another version is rejected.
const SchemaVersion = 1

// EventType names the kind of an event and decides how its payload is decoded.
type EventType string

// Event types.
const (
	// EventRunStarted starts a run. Its payload is RunStarted.
	EventRunStarted EventType = "run_started"
	// EventRunResumed continues a run in a new muster process. Its payload is RunResumed.
	EventRunResumed EventType = "run_resumed"
	// EventRunFinished ends a run. Its payload is RunFinished.
	EventRunFinished EventType = "run_finished"
	// EventTaskObserved records the facts of one open issue as read from the tracker. Its payload is TaskObserved.
	EventTaskObserved EventType = "task_observed"
	// EventBacklogObserved closes one read of the backlog, after the task_observed events of that read.
	// Its payload is BacklogObserved.
	EventBacklogObserved EventType = "backlog_observed"
	// EventIssueChanged records that an issue appeared in the backlog, has another status or is gone, compared with what
	// the run saw before. Its payload is IssueChanged.
	EventIssueChanged EventType = "issue_changed"
	// EventIdleStarted records that the run has nothing left to do and waits for new work. Its payload is IdleStarted.
	EventIdleStarted EventType = "idle_started"
	// EventIdleExpired records that no new work came up in that time. It has no payload.
	EventIdleExpired EventType = "idle_expired"
	// EventWorkerStarting records that a worker is about to be started, before the runtime is asked to.
	// Its payload is WorkerStarting.
	EventWorkerStarting EventType = "worker_starting"
	// EventWorkerStarted records that the worker's session exists. Its payload is WorkerStarted.
	EventWorkerStarted EventType = "worker_started"
	// EventWorkerStartFailed records that no session was started. Its payload is WorkerStartFailed.
	EventWorkerStartFailed EventType = "worker_start_failed"
	// EventWorkerObserved records a change of a worker's state. Its payload is WorkerObserved.
	EventWorkerObserved EventType = "worker_observed"
	// EventWorkerFinished records the result a worker reported. Its payload is WorkerFinished.
	EventWorkerFinished EventType = "worker_finished"
	// EventPullRequestObserved records a change of the state of a finished worker's pull request. Its payload is
	// PullRequestObserved.
	EventPullRequestObserved EventType = "pull_request_observed"
	// EventGateObserved records the facts about a pull request that muster may merge, when they lead to another verdict of
	// the merge gate or to a request to merge it. Its payload is GateObserved.
	EventGateObserved EventType = "gate_observed"
	// EventMergeStarted records that GitHub is about to be asked to merge a pull request. Its payload is MergeStarted.
	EventMergeStarted EventType = "merge_started"
	// EventMergeFinished records how that went, also when it failed. Its payload is MergeFinished.
	EventMergeFinished EventType = "merge_finished"
	// EventBranchDeleted records that the branch of a pull request that muster merged is gone. Its payload is
	// BranchDeleted.
	EventBranchDeleted EventType = "branch_deleted"
	// EventBranchDeleteFailed records that it could not be deleted. Its payload is BranchDeleteFailed.
	EventBranchDeleteFailed EventType = "branch_delete_failed"
	// EventNotesKept records what became of a finished worker's notes, also when they could not be kept. Its payload
	// is NotesKept.
	EventNotesKept EventType = "notes_kept"
	// EventWorkerRemoved records that a worker's session and worktree are gone. Its payload is WorkerRemoved.
	EventWorkerRemoved EventType = "worker_removed"
	// EventWorkerRemoveFailed records that a worker could not be removed. Its payload is WorkerRemoveFailed.
	EventWorkerRemoveFailed EventType = "worker_remove_failed"
	// EventProviderDegraded records that a call of a provider failed or timed out. What muster knew stays as it was.
	// Its payload is ProviderDegraded.
	EventProviderDegraded EventType = "provider_degraded"
	// EventProviderRecovered records that a call that failed works again. Its payload is ProviderRecovered.
	EventProviderRecovered EventType = "provider_recovered"
	// EventWorkersUnreadable records that the workers' states cannot be read any more. It was recorded by older
	// versions and is reduced as a provider_degraded event of CallAgents. Its payload is WorkersUnreadable.
	EventWorkersUnreadable EventType = "workers_unreadable"
	// EventWorkersReadable records that the workers' states can be read again, or that there is no worker left to read.
	// It was recorded by older versions and is reduced as a provider_recovered event of CallAgents. It has no payload.
	EventWorkersReadable EventType = "workers_readable"
	// EventAttentionOpened records that something needs the user. Its payload is AttentionOpened.
	EventAttentionOpened EventType = "attention_opened"
	// EventAttentionResolved records that something does not need the user any more. Its payload is AttentionResolved.
	EventAttentionResolved EventType = "attention_resolved"
	// EventAnswerGiven records the user's answer to a worker's question, before it is sent. Its payload is AnswerGiven.
	EventAnswerGiven EventType = "answer_given"
	// EventAnswerDelivered records that an answer surely reached the worker. Its payload is AnswerDelivered.
	EventAnswerDelivered EventType = "answer_delivered"
	// EventAnswerFailed records that an answer may not have reached the worker, or surely did not. Its payload is
	// AnswerFailed.
	EventAnswerFailed EventType = "answer_failed"
	// EventAnswerRefused records why an answer handed to a run was not taken. It changes nothing. Its payload is
	// AnswerRefused.
	EventAnswerRefused EventType = "answer_refused"
	// EventFixStarted records that a pull request that failed the merge gate is sent back to its worker, after the details
	// were written to the worker's notes and its result was set aside, before the message is sent. Its payload is
	// FixStarted.
	EventFixStarted EventType = "fix_started"
	// EventFixDelivered records that the message of a fix surely reached the worker. Its payload is FixDelivered.
	EventFixDelivered EventType = "fix_delivered"
	// EventFixFailed records that the message of a fix may not have reached the worker, or that the fix could not be
	// prepared. Its payload is FixFailed.
	EventFixFailed EventType = "fix_failed"
	// EventGaveUp records that muster gave up on a pull request and left it to the user. Its payload is GaveUp.
	EventGaveUp EventType = "gave_up"
	// EventTriageStarted records that a session is about to judge issues that wait for triage. Its payload is
	// TriageStarted.
	EventTriageStarted EventType = "triage_started"
	// EventTriageFinished records the verdicts of the session, or why it failed, before anything is applied. Its payload
	// is TriageFinished.
	EventTriageFinished EventType = "triage_finished"
	// EventVerdictApplied records that a verdict was applied to its issue, or that the issue was left alone. Its payload
	// is VerdictSettled.
	EventVerdictApplied EventType = "verdict_applied"
	// EventVerdictFailed records that a verdict could not be applied, or only in part. Its payload is VerdictFailed.
	EventVerdictFailed EventType = "verdict_failed"
)

// Event is one entry of a run's event log.
type Event struct {
	// Time is when the event was recorded, taken from the store's clock.
	Time time.Time `json:"time"`
	// Type names the kind of event.
	Type EventType `json:"type"`
	// Payload holds the event's data as JSON; its shape depends on Type.
	Payload json.RawMessage `json:"payload"`
	// Seq is the position of the event in the log: 1 for the first event, then 2, 3 and so on without gaps.
	Seq uint64 `json:"seq"`
	// Version is the schema version of the event, SchemaVersion when written by this build.
	Version int `json:"v"`
}

// RunConfig is the configuration a run was started with. The notify command is left out on purpose:
// it may carry a token or a webhook URL, and the log is not a place for secrets.
type RunConfig struct {
	// Rounds is the number of review rounds per issue, or nil when the worker chooses.
	Rounds *int `json:"rounds,omitempty"`
	// KiroTrustTools are the tools that Kiro workers may use. It has three states: nil when the setting is not set,
	// which trusts every tool, and is left out of the JSON; a pointer to an empty list, written as [], which trusts
	// none; a pointer to a list of tools. Logs written before it was recorded have none, which trusts every tool. It
	// is recorded for a run of another agent too, which does not use it.
	KiroTrustTools *[]string `json:"kiro_trust_tools,omitempty"`
	// Repo is the repository as "owner/repo".
	Repo string `json:"repo"`
	// Milestone is the milestone title or number the run is limited to, or empty for all open issues.
	Milestone string `json:"milestone,omitempty"`
	// RepoID is the repository's GitHub ID, which a rename or transfer keeps. It is empty when it could not be read
	// and in logs written before it was recorded.
	RepoID string `json:"repo_id,omitempty"`
	// PermissionMode is the permission mode of the workers.
	PermissionMode string `json:"permission_mode"`
	// Checkout is the main checkout of the repository that the run belongs to, as an absolute path. It is empty in logs
	// written before it was recorded.
	Checkout string `json:"checkout,omitempty"`
	// Agent is the program that runs the workers, such as "claude". It is empty in logs written before it was
	// recorded, which means claude.
	Agent string `json:"agent,omitempty"`
	// ImplementSkill is the skill that the workers follow: the name of an installed skill, or the absolute path of a
	// file, which contains a path separator. It is empty for the skill that muster brings, also in logs written before it
	// was recorded.
	ImplementSkill string `json:"implement_skill,omitempty"`
	// TriageSkill is the skill that a triage follows, in the form of ImplementSkill. It is recorded for a run that does
	// not triage too, which does not use it.
	TriageSkill string `json:"triage_skill,omitempty"`
	// MilestoneNumber is the number of the milestone the run is limited to, which a rename keeps, or 0 for none or
	// when it could not be read.
	MilestoneNumber int `json:"milestone_number,omitempty"`
	// Parallel is the number of workers running at once.
	Parallel int `json:"parallel"`
	// UpdateEvery is the number of minutes between progress updates.
	UpdateEvery int `json:"update_every"`
	// IdleExit is the number of minutes to wait for new work once the queue is empty.
	IdleExit int `json:"idle_exit"`
	// NoMerge is true when passing pull requests are not merged.
	NoMerge bool `json:"no_merge"`
	// Triage is true when muster triages the issues that wait for it. Logs written before it could have none.
	Triage bool `json:"triage,omitempty"`
}

// RunStarted is the payload of EventRunStarted.
type RunStarted struct {
	// Config is the configuration of the run.
	Config RunConfig `json:"config"`
}

// RunResumed is the payload of EventRunResumed.
type RunResumed struct {
	// Config is the configuration the run goes on with. It replaces the earlier one.
	Config RunConfig `json:"config"`
}

// RunFinished is the payload of EventRunFinished.
type RunFinished struct {
	// Reason says why the run ended, for example "done" or "interrupted". It may be empty.
	Reason string `json:"reason,omitempty"`
}

// TaskObserved is the payload of EventTaskObserved: the raw facts of one open issue. It holds no status; the
// status is derived from the facts by BuildQueue.
type TaskObserved struct {
	// Milestone is the issue's milestone, or nil when it has none.
	Milestone *Milestone `json:"milestone,omitempty"`
	// Author is who opened the issue, or nil in a log from before it was recorded.
	Author *Author `json:"author,omitempty"`
	// Title is the issue's title.
	Title string `json:"title"`
	// Body is the issue's body, the source of text blockers and of a follow-up's source issue.
	Body string `json:"body,omitempty"`
	// Labels are the issue's label names, in the order the tracker reported them.
	Labels []string `json:"labels,omitempty"`
	// Assignees are the logins of the people the issue is assigned to.
	Assignees []string `json:"assignees,omitempty"`
	// BlockedBy are the issue's native dependencies as reported by the tracker, open and closed.
	BlockedBy []IssueRef `json:"blocked_by,omitempty"`
	// ClosingPRs are the pull requests that close the issue when merged.
	ClosingPRs []PullRef `json:"closing_prs,omitempty"`
	// Number is the issue number.
	Number int `json:"number"`
	// OpenSubIssues is the number of the issue's sub-issues that are not completed.
	OpenSubIssues int `json:"open_sub_issues,omitempty"`
}

// AuthorRelation is what the tracker says the author of an issue is to the repository. An adapter may report others than
// the constants, which mean that the author does not belong to the project.
type AuthorRelation string

// The relations of those who belong to the project.
const (
	// AuthorOwner is the owner of the repository.
	AuthorOwner AuthorRelation = "owner"
	// AuthorMember is a member of the organization that owns the repository.
	AuthorMember AuthorRelation = "member"
	// AuthorCollaborator is someone who was invited to the repository.
	AuthorCollaborator AuthorRelation = "collaborator"
)

// Author is who opened an issue. The zero Author is one that is not known, for example because the account was deleted.
type Author struct {
	// Login is the login of the account, empty when it is not known.
	Login string `json:"login,omitempty"`
	// Relation is what the account is to the repository, empty when it is not known.
	Relation AuthorRelation `json:"relation,omitempty"`
}

// outsider returns the sentence that says that a is not part of the project.
func (a *Author) outsider() string {
	if a.Login == "" {
		return "Its author is not known"
	}

	return "Its author, " + a.Login + ", is not part of the project"
}

// belongs reports whether a belongs to the project, as its relation says or because it is viewer, the account that muster
// acts as.
func (a *Author) belongs(viewer string) bool {
	if a.Login == "" {
		return false
	}

	switch a.Relation {
	case AuthorOwner, AuthorMember, AuthorCollaborator:
		return true
	default:
		return strings.EqualFold(a.Login, viewer)
	}
}

// Milestone is the milestone of an issue.
type Milestone struct {
	// DueOn is the milestone's due date, or nil when it has none.
	DueOn *time.Time `json:"due_on,omitempty"`
	// Title is the milestone's title.
	Title string `json:"title"`
}

// IssueRef names an issue that may live in another repository.
type IssueRef struct {
	// Repo is the issue's repository as "owner/repo".
	Repo string `json:"repo"`
	// Number is the issue number.
	Number int `json:"number"`
	// Open is true while the issue is open.
	Open bool `json:"open"`
}

// PullRef names a pull request, which may live in another repository.
type PullRef struct {
	// Repo is the pull request's repository as "owner/repo"; empty means the issue's own repository.
	Repo string `json:"repo,omitempty"`
	// Number is the pull request number.
	Number int `json:"number"`
	// Open is true while the pull request is open.
	Open bool `json:"open"`
}

// ClosedDuplicate is an issue that was closed as a duplicate of another one.
type ClosedDuplicate struct {
	// Repo is the duplicate's repository as "owner/repo".
	Repo string `json:"repo"`
	// Original is the issue that it duplicates, which may be closed as a duplicate itself.
	Original IssueRef `json:"original"`
	// Number is the duplicate's issue number.
	Number int `json:"number"`
}

// BacklogObserved is the payload of EventBacklogObserved. It closes one read of the backlog: every issue in Tasks
// was recorded by a task_observed event of the same read or is in Unchanged, and an issue observed before but missing from Tasks is
// no longer open or no longer in scope.
type BacklogObserved struct {
	// Repo is the repository as "owner/repo".
	Repo string `json:"repo"`
	// Milestone is the title of the milestone the read was limited to, or empty for all open issues.
	Milestone string `json:"milestone,omitempty"`
	// Viewer is the login of the user muster acts as.
	Viewer string `json:"viewer"`
	// OpenIssues are the numbers of every open issue of the repository, in any milestone. A text blocker counts
	// only while it is one of them.
	OpenIssues []int `json:"open_issues"`
	// Tasks are the numbers of the issues in scope.
	Tasks []int `json:"tasks"`
	// Unchanged are those of Tasks whose facts are the same as in the read before, so they are not recorded again.
	Unchanged []int `json:"unchanged,omitempty"`
	// Duplicates are the blockers of the issues in scope, native ones and those named in a body, that were closed as a
	// duplicate of an issue the tracker knows, and those of the originals that were closed as one, too.
	Duplicates []ClosedDuplicate `json:"duplicates,omitempty"`
	// Unread are issues of the repository that a body names as blockers and that are not open, but of which it was not read
	// what they were closed as. They block, as nobody knows that they are done.
	Unread []int `json:"unread,omitempty"`
	// MilestoneNumber is the number of Milestone, which a rename keeps. It is 0 without a milestone and in a log from before
	// it was recorded.
	MilestoneNumber int `json:"milestone_number,omitempty"`
}

// BacklogRead is one complete read of a backlog by a Tracker: the facts of every issue in scope and the event that
// closes the read.
type BacklogRead struct {
	// Tasks holds the facts of every issue in scope.
	Tasks []TaskObserved
	// Backlog closes the read.
	Backlog BacklogObserved
}
