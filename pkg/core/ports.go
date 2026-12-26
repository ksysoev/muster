package core

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Store is the event log of one run.
//
// The store assigns sequence numbers: the first event gets 1 and every later one the previous number plus one,
// without gaps. It also stamps each event with SchemaVersion and the time from its clock.
// Implementations must be safe for use by several goroutines.
type Store interface {
	// Append records an event of type typ with the given JSON payload and returns it as stored.
	// It returns only once the event is durable; on error nothing is recorded.
	Append(ctx context.Context, typ EventType, payload json.RawMessage) (Event, error)
	// ReadFrom returns, in order, every event whose sequence number is at least seq.
	// A seq of 0 or 1 returns the whole log; a seq past the end returns no events.
	ReadFrom(ctx context.Context, seq uint64) ([]Event, error)
}

// Clock tells the time. It is a port so that time can be fixed in tests and is never read inside Reduce.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
}

// Tracker reads a repository's backlog. It reports facts and never statuses: BuildQueue derives those.
// A tracker that fails returns an error and never an empty backlog.
type Tracker interface {
	// ReadBacklog returns the open issues of repo ("owner/repo") in scope: those of milestone, given as its title or
	// number, or every open issue when milestone is empty. When no milestone has that title, number, if it is not 0, is
	// the number of the milestone to read: it is the number a run recorded, so that a milestone renamed on GitHub is
	// still read. The read is complete or it fails.
	ReadBacklog(ctx context.Context, repo, milestone string, number int) (BacklogRead, error)
}

// TriageTracker is what the triage needs of a tracker: to read what issues are judged by, and to change an issue as its
// verdict says. A run that triages nothing does without it.
type TriageTracker interface {
	// ReadTriageFacts reads everything that is needed to judge the issues of cmd. Issues that are not there are left out.
	ReadTriageFacts(ctx context.Context, cmd RunTriage) (TriageFacts, error)
	// ReadIssue returns what applying a verdict needs to know about an issue now, where marker is as in ApplyVerdict. For an
	// issue that is not there, or is in another repository by now, it returns the zero value.
	ReadIssue(ctx context.Context, repo string, issue int, marker string) (IssueState, error)
	// CommentIssue adds a comment to an issue.
	CommentIssue(ctx context.Context, repo string, issue int, body string) error
	// AddLabel adds label to an issue, and creates it in the repository first when that has none of its name.
	AddLabel(ctx context.Context, repo string, issue int, label Label) error
	// RemoveLabel removes the label called name from an issue. It returns nil when the issue does not have it.
	RemoveLabel(ctx context.Context, repo string, issue int, name string) error
	// CloseDuplicate closes an issue as a duplicate of original, an issue of the same repository.
	CloseDuplicate(ctx context.Context, repo string, issue, original int) error
}

// Advisor asks a model for advice. It reports what the model said; what follows from that is decided by Reduce.
type Advisor interface {
	// Triage has one session judge the issues of cmd from facts and returns its verdicts as they are, also ones that make
	// no sense. The session can read facts and the checkout, and can neither change anything nor reach the network. It
	// returns an error when the session fails, takes too long or its answer cannot be read, and a *UsageLimitError, to be
	// found with errors.As, when it failed because a usage limit of the agent was reached. Canceling ctx ends the session.
	Triage(ctx context.Context, cmd RunTriage, facts *TriageFacts) ([]TriageVerdict, error)
}

// IssueState is what applying a verdict needs to know about an issue.
type IssueState struct {
	// PRURL is the URL of an open pull request that closes the issue, or empty.
	PRURL string
	// Milestone is the title of its milestone, empty for none.
	Milestone string
	// Labels are the issue's label names.
	Labels []string
	// Assignees are the logins of the people the issue is assigned to.
	Assignees []string
	// MilestoneNumber is the number of its milestone, which a rename keeps, or 0 for none.
	MilestoneNumber int
	// Exists is true when the repository has the issue.
	Exists bool
	// Open is true while the issue is open.
	Open bool
	// HasPR is true while an open pull request closes the issue.
	HasPR bool
	// Commented is true when a comment that muster's user wrote contains the marker of the verdict.
	Commented bool
	// Reopened is true when the issue was reopened after that comment.
	Reopened bool
}

// TriageFacts is what a triage session gets to read. None of it is recorded.
type TriageFacts struct {
	// Issues holds the issues to judge and the issues they follow up on, with their comments, by number.
	Issues map[int]IssueFacts
	// Milestones holds the milestones of the issues to judge.
	Milestones []MilestoneFacts
	// Open holds the open issues of the repository, without comments.
	Open []IssueFacts
	// Closed holds the recently closed ones, the last one first, without comments.
	Closed []IssueFacts
}

// IssueFacts is an issue as a triage session reads it.
type IssueFacts struct {
	// CreatedAt is when it was opened.
	CreatedAt time.Time
	// ClosedAt is when it was closed, zero while it is open.
	ClosedAt time.Time
	// Title is its title.
	Title string
	// Body is its body.
	Body string
	// Author is the login of who opened it.
	Author string
	// Milestone is the title of its milestone, empty for none.
	Milestone string
	// Labels are its label names.
	Labels []string
	// Comments are its last comments, oldest first.
	Comments []CommentFacts
	// PullRequests are the pull requests that close it, merged and closed ones too.
	PullRequests []PullRequestFacts
	// Number is the issue number.
	Number int
	// Open is true while it is open.
	Open bool
}

// CommentFacts is a comment on an issue.
type CommentFacts struct {
	// At is when it was written.
	At time.Time
	// Author is the login of who wrote it.
	Author string
	// Body is its text.
	Body string
}

// PullRequestFacts is a pull request as a triage session reads it.
type PullRequestFacts struct {
	// Title is its title.
	Title string
	// Body is its body.
	Body string
	// State is its state, such as "MERGED".
	State string
	// URL is its address.
	URL string
}

// MilestoneFacts is a milestone as a triage session reads it.
type MilestoneFacts struct {
	// Title is its title.
	Title string
	// Description is its description.
	Description string
}

// Runtime starts and observes workers. It reports facts; what follows from them is decided by Reduce.
type Runtime interface {
	// StartWorker starts a worker and returns its session. It returns a *WorktreeExistsError, possibly wrapped, when
	// the worktree is there already; it never touches that worktree. It returns an error wrapping ErrStartUnknown when
	// it cannot tell whether a session was started. The worker then stays in PhaseStarting in the log, and the next
	// process looks for it with FindWorker. Any other error means no session exists.
	StartWorker(ctx context.Context, cmd StartWorker) (WorkerRef, error)
	// FindWorker looks for the session that a StartWorker which was cut short may have started, at or after
	// cmd.RequestedAt. While that start may still be going on it waits for the session. It returns false when there is
	// none and none will come, and an error when that is not known. It never starts anything.
	FindWorker(ctx context.Context, cmd FindWorker) (WorkerRef, bool, error)
	// ObserveWorkers reports on each worker. Workers whose state cannot be read are left out, and then an error is
	// returned next to the observations that could be made. The error wraps ErrWorkersUnreadable when no worker's state
	// could be read, and not only that of some.
	ObserveWorkers(ctx context.Context, workers []Worker) ([]Observation, error)
	// ReadResults reports the result of each worker that wrote one, without listing the sessions, so that a result is
	// not held back while the list cannot be read. Workers whose result cannot be read are left out, and then an error
	// is returned next to the results that could be read.
	ReadResults(ctx context.Context, workers []Worker) ([]WorkerFinished, error)
	// KeepNotes copies the notes of a finished worker to a place that outlives the worker and reports what became of
	// them. It returns an error when the notes are not safe there, also because the worker still works and may write
	// more; the worker must not be removed then. Canceling ctx ends the wait for the worker. It is safe to repeat, also
	// once the worker is gone, and never deletes notes of an earlier worker for the same issue.
	KeepNotes(ctx context.Context, cmd KeepNotes) (NotesKept, error)
	// RemoveWorker removes the session and the worktree of a finished worker. It returns nil when both are gone, also
	// when they were before, and an error when either is left. It never discards work that exists only in the worktree.
	// The commits that cmd.MergedHead holds are merged, so they are not such work, also when they are on no remote.
	RemoveWorker(ctx context.Context, cmd RemoveWorker) error
	// SendMessage sends the user's answer to a worker that ended its turn with a question. It returns nil only when the
	// worker surely got it. Otherwise it returns an error, and the answer may or may not have arrived, unless the error
	// wraps ErrNotSent. A worker that does anything else, above all one that waits for a permission or in a dialog, is
	// sent nothing and is left as it is.
	SendMessage(ctx context.Context, cmd SendMessage) error
	// PrepareFix writes cmd.Details to the file cmd.File in the notes of a finished worker and renames its result to
	// cmd.Aside, so that the worker counts as working again, and returns the absolute path of the file. It waits until
	// the worker's turn has ended first, and does nothing when it does not end; canceling ctx ends the wait. It is safe
	// to repeat: a result that was set aside already is fine. Its errors wrap ErrNotSent, and also ErrWorkerGone when the
	// worker's session or its job directory is gone.
	PrepareFix(ctx context.Context, cmd PrepareFix) (string, error)
	// SendFix sends the message of a fix to a worker whose turn ended, in the way SendMessage does. It returns nil only
	// when the worker surely got it. Otherwise it returns an error, and the message may or may not have arrived, unless
	// the error wraps ErrNotSent. A worker that does anything is sent nothing and is left as it is.
	SendFix(ctx context.Context, cmd DeliverFix) error
}

// AnswerBox holds the answers that "muster answer" hands to a run in another process.
type AnswerBox interface {
	// Take returns the requests that wait, oldest first, and removes them, so that each is returned once.
	Take(ctx context.Context) ([]AnswerRequest, error)
}

// Forge reads pull requests and merges them. It reports facts; what follows from them is decided by Reduce.
type Forge interface {
	// PullRequestState returns the state of the pull request at url, which is open, closed or merged. It returns an
	// error wrapping ErrNoPullRequest when repo ("owner/repo") surely has no such pull request, and another one when the
	// state cannot be read.
	PullRequestState(ctx context.Context, repo, url string) (PullRequestState, error)
	// ReadGate returns what the merge gate needs to know about the pull request at url, all as of one moment; URL and
	// Issue are left empty. It returns errors like PullRequestState.
	ReadGate(ctx context.Context, repo, url string) (GateObserved, error)
	// MergePullRequest merges a pull request at exactly the commit cmd.Head, with the best method that the repository
	// allows, or puts it into the repository's merge queue. It looks at the pull request first, so it is safe to repeat
	// once it is merged. The result has State, which is MergeDone or MergeQueued, and Method; an error means that GitHub
	// did not take the request, as far as that can be told.
	MergePullRequest(ctx context.Context, cmd MergePullRequest) (MergeFinished, error)
	// DeleteBranch deletes the branch of a merged pull request on GitHub. It returns nil when the branch is gone, also
	// when it was before. It returns an error, and leaves the branch, when that belongs to a fork or has commits that the
	// pull request does not.
	DeleteBranch(ctx context.Context, cmd DeleteBranch) error
	// ReadFixContext reads what the details file of a fix for the verdict kind of the pull request at url holds besides
	// the facts of the merge gate: the failed job logs for VerdictRed, the reviews and review comments that request
	// changes for VerdictChangesRequested, and nothing for other kinds. What cannot be read is told by the Err fields of
	// the result, so that a fix is sent without it. Nothing it returns is recorded.
	ReadFixContext(ctx context.Context, repo, url string, kind VerdictKind) FixContext
}

// ErrStartUnknown is wrapped by the error of Runtime.StartWorker when a session may or may not have been started.
var ErrStartUnknown = errors.New("cannot tell whether the worker was started")

// ErrNotSent is wrapped by the error of Runtime.SendMessage when nothing was sent, so that the answer can be given again,
// and by those of Runtime.PrepareFix and Runtime.SendFix when nothing was sent. The worker's session may be stopped.
var ErrNotSent = errors.New("nothing was sent to the worker")

// ErrWorkerGone is wrapped by the error of Runtime.PrepareFix, besides ErrNotSent, when the worker's session or its job
// directory is gone, so that no fix can ever reach it.
var ErrWorkerGone = errors.New("the worker's session is gone")

// ErrWorkersUnreadable is wrapped by the error of Runtime.ObserveWorkers when the state of no worker can be read.
var ErrWorkersUnreadable = errors.New("cannot read the workers' states")

// ErrNoPullRequest is wrapped by the error of Forge.PullRequestState when there is no pull request to ask about. Trying
// again does not help.
var ErrNoPullRequest = errors.New("no such pull request")

// WorkerRef names a worker's session.
type WorkerRef struct {
	// ID is the short id, the one the runtime's commands take.
	ID string
	// SessionID is the full session id, or empty when it is not known.
	SessionID string
}

// Observation is what a Runtime sees of one worker: its result, or its state while there is none.
type Observation struct {
	// Finished is the worker's result, or nil. When it is set, Observed is not used.
	Finished *WorkerFinished
	// Observed is the worker's state.
	Observed WorkerObserved
}

// WorktreeExistsError is returned by Runtime.StartWorker when the worker's worktree is left from an earlier run.
type WorktreeExistsError struct {
	// Path is the worktree's directory.
	Path string
}

// NewWorktreeExistsError returns a *WorktreeExistsError for the worktree at path.
func NewWorktreeExistsError(path string) *WorktreeExistsError {
	return &WorktreeExistsError{Path: path}
}

// Error returns the message, naming the worktree.
func (e *WorktreeExistsError) Error() string {
	return "worktree " + e.Path + " already exists"
}

// Hints are the commands of the worker agent's own program that muster tells the user to type, and where the agent
// keeps a worker's worktree. They are text for people; muster never runs them.
type Hints interface {
	// Attach returns the command that opens the session of worker id. worktree is the name of the worker's git worktree as
	// the log records it, "" when it is not known.
	Attach(id, worktree string) string
	// Remove returns the command that gives worker id up: it removes its session and worktree. worktree is as for Attach.
	Remove(id, worktree string) string
	// Sessions returns the command that lists the agent's sessions, which is also how muster names that read.
	Sessions() string
	// InspectSessions returns the command that shows the sessions with the details muster reads.
	InspectSessions() string
	// Worktree returns the location of the worktree named name, relative to the main checkout. It may return "" for a
	// name that the agent never gives a worktree.
	Worktree(name string) string
}

// Billing is what the worker agent says about who pays for the workers, as text for the user.
type Billing struct {
	// Reminder is printed when a new run starts. It is empty when there is nothing to remind of.
	Reminder string
	// Warnings are printed, in order, before any worker starts. They do not start with "Warning: ".
	Warnings []string
	// Metered is true when the workers would bill metered usage: the user must agree to that first.
	Metered bool
}
