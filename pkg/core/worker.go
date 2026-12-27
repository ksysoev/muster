package core

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// WorkerPhase is where a worker is in its life.
type WorkerPhase string

// Worker phases.
const (
	// PhaseStarting is a worker the runtime was asked to start; whether its session exists is not known yet.
	PhaseStarting WorkerPhase = "starting"
	// PhaseStarted is a worker with a session that was not observed yet.
	PhaseStarted WorkerPhase = "started"
	// PhaseWorking is a worker that is working.
	PhaseWorking WorkerPhase = "working"
	// PhaseIdle is a worker whose turn ended with no question and no result. It may wait for a background job.
	PhaseIdle WorkerPhase = "idle"
	// PhaseBlocked is a worker that waits for the user.
	PhaseBlocked WorkerPhase = "blocked"
	// PhaseEnded is a worker whose session is over without a result.
	PhaseEnded WorkerPhase = "ended"
	// PhaseFinished is a worker that reported a result.
	PhaseFinished WorkerPhase = "finished"
	// PhaseStartFailed is a worker that never got a session.
	PhaseStartFailed WorkerPhase = "start_failed"
)

// WorkerState is the state of a worker as observed by the runtime.
type WorkerState string

// Worker states. See the worker phases of the same name.
const (
	WorkerWorking WorkerState = "working"
	WorkerIdle    WorkerState = "idle"
	WorkerBlocked WorkerState = "blocked"
	WorkerEnded   WorkerState = "ended"
)

// BlockedOn is what a blocked worker waits for.
type BlockedOn string

// What a blocked worker can wait for.
const (
	// BlockedOnPermission is a permission prompt. Only the user answers it.
	BlockedOnPermission BlockedOn = "permission"
	// BlockedOnQuestion is a question in plain text that ended the worker's turn.
	BlockedOnQuestion BlockedOn = "question"
	// BlockedOnDialog is any other dialog in the worker's session.
	BlockedOnDialog BlockedOn = "dialog"
)

// EndState is how a worker's session ended.
type EndState string

// End states.
const (
	// EndStopped is a session that was stopped.
	EndStopped EndState = "stopped"
	// EndFailed is a session that failed.
	EndFailed EndState = "failed"
	// EndGone is a session the runtime does not know any more.
	EndGone EndState = "gone"
)

// ResultStatus is the outcome a worker reported.
type ResultStatus string

// Result statuses.
const (
	// ResultPROpen is a worker that opened a pull request.
	ResultPROpen ResultStatus = "pr_open"
	// ResultStopped is a worker that gave up on purpose, for example because the issue needs a decision.
	ResultStopped ResultStatus = "stopped"
	// ResultFailed is a worker that failed, or whose result cannot be read.
	ResultFailed ResultStatus = "failed"
)

// StartFailure is why a worker got no session.
type StartFailure string

// Start failures.
const (
	// StartFailedWorktreeExists is a worktree left from an earlier run. It concerns this issue only.
	StartFailedWorktreeExists StartFailure = "worktree_exists"
	// StartFailedRefused is any other failure. It would hit the next issue as well, so it ends the run.
	StartFailedRefused StartFailure = "refused"
	// StartFailedNoSession is a start that was cut short and left no session. The worker is forgotten, so that the
	// issue is started again if it is still next once the backlog is read.
	StartFailedNoSession StartFailure = "no_session"
)

// WorkerStarting is the payload of EventWorkerStarting.
type WorkerStarting struct {
	// Name is the name of the worker's session.
	Name string `json:"name"`
	// Worktree is the name of the worker's git worktree, not its path.
	Worktree string `json:"worktree"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// WorkerStarted is the payload of EventWorkerStarted.
type WorkerStarted struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// SessionID is the full session id, or empty when it is not known.
	SessionID string `json:"session_id,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// WorkerStartFailed is the payload of EventWorkerStartFailed.
type WorkerStartFailed struct {
	// Kind decides whether the run goes on with the next issue.
	Kind StartFailure `json:"kind"`
	// Reason is the runtime's message.
	Reason string `json:"reason"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// WorkerObserved is the payload of EventWorkerObserved.
type WorkerObserved struct {
	// AskedAt is when a blocked worker wrote its last message, zero when unknown. It tells one question from the next.
	AskedAt time.Time `json:"asked_at,omitzero"`
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Ask is what a blocked worker asks, empty when unknown. Like AskedAt it tells one prompt from the next: those of
	// subagents all have the same AskedAt.
	Ask string `json:"ask,omitempty"`
	// Why says what a worker that waits for a permission is doing, from its notes. It may be empty.
	Why string `json:"why,omitempty"`
	// Step is where the worker is in its work, as its notes tell, such as "reviewing (round 2)". It may be empty.
	Step string `json:"step,omitempty"`
	// ActiveAt is when the worker last did something, as its transcript and notes tell, zero when unknown.
	ActiveAt time.Time `json:"active_at,omitzero"`
	// State is the worker's state.
	State WorkerState `json:"state"`
	// BlockedOn is set if and only if State is WorkerBlocked.
	BlockedOn BlockedOn `json:"blocked_on,omitempty"`
	// EndState is set if and only if State is WorkerEnded.
	EndState EndState `json:"end_state,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// WorkerFinished is the payload of EventWorkerFinished.
type WorkerFinished struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Status is the outcome.
	Status ResultStatus `json:"status"`
	// PRURL is the pull request, set when Status is ResultPROpen.
	PRURL string `json:"pr_url,omitempty"`
	// CI is the state of the pull request's checks as the worker reported it, such as "green". It may be empty.
	CI string `json:"ci,omitempty"`
	// Reason is the worker's reason when it stopped or failed.
	Reason string `json:"reason,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// Worker is one worker of a run as far as the log tells.
type Worker struct {
	// RequestedAt is the time of the worker_starting event.
	RequestedAt time.Time `json:"requested_at,omitzero"`
	// StartedAt is the time of the worker_started event, zero before it.
	StartedAt time.Time `json:"started_at,omitzero"`
	// AskedAt is when a blocked worker wrote its last message, zero when unknown or not blocked.
	AskedAt time.Time `json:"asked_at,omitzero"`
	// MergedAt is when the pull request was seen merged, or when the open pull request of a worker that did not report
	// one was seen gone, zero before.
	MergedAt time.Time `json:"merged_at,omitzero"`
	// Since is when the worker was seen to be as it is now, zero until it was observed.
	Since time.Time `json:"since,omitzero"`
	// ActiveAt is when the worker was last seen to do something, as of the last event that said so. It is zero when
	// unknown.
	ActiveAt time.Time `json:"active_at,omitzero"`
	// Gate is what the merge gate said about the reported pull request last. It is forgotten when the run is resumed,
	// except for a pull request that is being given up on or already was.
	Gate Verdict `json:"gate,omitzero"`
	// Result is the reported result, or nil.
	Result *WorkerFinished `json:"result,omitempty"`
	// Answer is the user's answer to the last question the worker asked, or nil.
	Answer *Answer `json:"answer,omitempty"`
	// NotSent says why the last answer to the question that the worker asks now was not sent, empty when none failed so.
	// The session may be stopped then, for the answer and not by the user.
	NotSent string `json:"not_sent,omitempty"`
	// ID is the short id of the worker's session, empty until it is known.
	ID string `json:"id,omitempty"`
	// Name is the name of the worker's session.
	Name string `json:"name"`
	// Title is the title of the worker's issue when the worker was asked for, empty when it was not known.
	Title string `json:"title,omitempty"`
	// Step is where the worker is in its work, as its notes told when it was last observed. It may be empty.
	Step string `json:"step,omitempty"`
	// NotesDir is where the notes of the worker were kept, empty before or when there are none.
	NotesDir string `json:"notes_dir,omitempty"`
	// NotesFailed is the reason the notes of the worker could not be kept, empty when they could.
	NotesFailed string `json:"notes_failed,omitempty"`
	// Worktree is the name of the worker's git worktree, not its path.
	Worktree string `json:"worktree"`
	// MergedHead is the head commit of the pull request when it was merged, empty when it is not merged or when the
	// commit is not known.
	MergedHead string `json:"merged_head,omitempty"`
	// Phase is where the worker is in its life.
	Phase WorkerPhase `json:"phase"`
	// BlockedOn is set while Phase is PhaseBlocked.
	BlockedOn BlockedOn `json:"blocked_on,omitempty"`
	// Ask is what a blocked worker asks, empty when unknown or not blocked.
	Ask string `json:"ask,omitempty"`
	// Why says what a worker that waits for a permission is doing, from its notes. It may be empty.
	Why string `json:"why,omitempty"`
	// EndState is set when Phase is PhaseEnded.
	EndState EndState `json:"end_state,omitempty"`
	// PullRequest is the state of the reported pull request as last observed, empty before.
	PullRequest PullRequestState `json:"pull_request,omitempty"`
	// Cleanup is how far the cleanup of a worker with an open pull request is, empty when there is none.
	Cleanup CleanupPhase `json:"cleanup,omitempty"`
	// StartFailure is set when Phase is PhaseStartFailed.
	StartFailure StartFailure `json:"start_failure,omitempty"`
	// Reason says why the worker did not start.
	Reason string `json:"reason,omitempty"`
	// Merge is how far muster is with merging the pull request.
	Merge Merge `json:"merge,omitzero"`
	// Fix is how far muster is with sending the pull request back to the worker.
	Fix Fix `json:"fix,omitzero"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// HeadRead is true once the head of the merged pull request was read for the removal of the worker in this process.
	// The head may still be unknown when the read failed. It is false again when the run is resumed, so that a resumed
	// run reads it again.
	HeadRead bool `json:"head_read,omitempty"`
}

// Active reports whether the worker takes up a slot: it is being started or has not reached its end.
func (w *Worker) Active() bool {
	switch w.Phase {
	case PhaseStarting, PhaseStarted, PhaseWorking, PhaseIdle, PhaseBlocked:
		return true
	default:
		return false
	}
}

// WaitsForMerge reports whether the worker reported a pull request that is neither merged nor closed, and that muster
// did not give up on. Such a worker takes up no slot. A pull request that cannot be read counts as waiting.
func (w *Worker) WaitsForMerge() bool {
	if w.Phase != PhaseFinished || w.Result == nil || w.Result.Status != ResultPROpen || w.Fix.GaveUp != "" {
		return false
	}

	return w.PullRequest.maybeOpen()
}

// LeftOpen reports whether the worker reached its end and left a pull request that muster does not take care of, and that
// nobody saw merged or closed since: muster gave up on it or, without merging, its worker ended or stopped instead of
// fixing it. One that cannot be read counts as open.
func (w *Worker) LeftOpen() bool {
	return !w.Active() && !w.WaitsForMerge() && w.PRURL() != "" && w.PullRequest.maybeOpen()
}

// needsMergedHead reports whether the worker is to be removed now and the head of its merged pull request is to be read
// first: the head is not known, and it was not read in this process yet.
func (w *Worker) needsMergedHead() bool {
	return w.Cleanup == CleanupRemove && w.PullRequest == PullRequestMerged && w.MergedHead == "" && !w.HeadRead
}

// Changed reports whether o tells something new about the worker, so that it is worth an event. Another question, or
// another prompt of the same kind, is new as well.
func (w *Worker) Changed(o *WorkerObserved) bool {
	if phaseOf(o.State) != w.Phase || o.BlockedOn != w.BlockedOn {
		return true
	}

	if o.State != WorkerBlocked {
		return false
	}

	return w.asksAnew(o)
}

// ProgressEvery is how far the time of the last activity of a worker must move to be worth an event of its own.
const ProgressEvery = 5 * time.Minute

// Progressed reports whether o, which says nothing else that is new, tells where the worker is or that it did something
// since the last event. The time of the activity is recorded only when it moved by ProgressEvery, so that a worker that
// works does not fill the log.
func (w *Worker) Progressed(o *WorkerObserved) bool {
	if o.State == WorkerEnded || (o.Step == "" && o.ActiveAt.IsZero()) {
		return false
	}

	return (o.Step != "" && o.Step != w.Step) || o.ActiveAt.Sub(w.ActiveAt) >= ProgressEvery
}

// setProgress takes over what o says of where the worker is and when it last did something. What o does not know leaves
// what was known.
func (w *Worker) setProgress(o *WorkerObserved) {
	if o.Step != "" {
		w.Step = o.Step
	}

	if !o.ActiveAt.IsZero() {
		w.ActiveAt = o.ActiveAt
	}
}

// asksAnew reports whether o, which is blocked on the same kind of thing as w, asks something else than w. A time or a
// content that is not known says nothing.
//
// A prompt is told by its content alone when that is known: the session may go on writing while a subagent waits, which
// moves the time. So the same command asked for again between two looks is not noticed. A question is the last thing a
// session writes, so its time counts as well.
func (w *Worker) asksAnew(o *WorkerObserved) bool {
	if o.Ask != "" && o.Ask != w.Ask {
		return true
	}

	sameText := o.Ask != "" && o.Ask == w.Ask
	if sameText && (o.BlockedOn != BlockedOnQuestion || w.AskedAt.IsZero()) {
		return false
	}

	return !o.AskedAt.IsZero() && !o.AskedAt.Equal(w.AskedAt)
}

// phaseOf returns the phase of a worker observed in state s, or "" when s is not a known state.
func phaseOf(s WorkerState) WorkerPhase {
	switch s {
	case WorkerWorking:
		return PhaseWorking
	case WorkerIdle:
		return PhaseIdle
	case WorkerBlocked:
		return PhaseBlocked
	case WorkerEnded:
		return PhaseEnded
	default:
		return ""
	}
}

// setWorker stores w in a copy of the map, so that states made earlier keep theirs.
func (s *State) setWorker(w *Worker) {
	workers := maps.Clone(s.Workers)
	if workers == nil {
		workers = make(map[int]Worker)
	}

	workers[w.Issue] = *w
	s.Workers = workers
}

// applyWorkerStarting records that a worker for an issue is about to be started.
func applyWorkerStarting(s *State, e *Event) error {
	if !s.Run.active() {
		return invalidEvent(e, "run not active")
	}

	var p WorkerStarting
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	if p.Issue <= 0 {
		return invalidEvent(e, fmt.Sprintf("invalid issue number %d", p.Issue))
	}

	if _, ok := s.Workers[p.Issue]; ok {
		return invalidEvent(e, fmt.Sprintf("issue #%d already has a worker", p.Issue))
	}

	s.setWorker(&Worker{
		Issue: p.Issue, Name: p.Name, Worktree: p.Worktree, Phase: PhaseStarting, RequestedAt: e.Time,
		Title: s.Backlog.Tasks[p.Issue].Title,
	})

	return nil
}

// applyWorkerStarted records the session of a worker that was being started. The run has work again, so it does not wait
// for any.
func applyWorkerStarted(s *State, e *Event) error {
	var p WorkerStarted
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, err := startingWorker(s, e, p.Issue)
	if err != nil {
		return err
	}

	if p.ID == "" {
		return invalidEvent(e, "empty worker id")
	}

	w.ID = p.ID
	w.Phase = PhaseStarted
	w.StartedAt = e.Time
	s.setWorker(&w)

	if WaitsForWork(s) && !slices.Contains(s.Watch.Started, p.Issue) {
		s.Watch.Started = append(slices.Clone(s.Watch.Started), p.Issue)
	}

	s.stopWatching(e.Time)

	return nil
}

// applyWorkerStartFailed records that a worker that was being started got no session.
func applyWorkerStartFailed(s *State, e *Event) error {
	var p WorkerStartFailed
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, err := startingWorker(s, e, p.Issue)
	if err != nil {
		return err
	}

	switch p.Kind {
	case StartFailedNoSession:
		s.Workers = maps.Clone(s.Workers)
		delete(s.Workers, p.Issue)

		return nil
	case StartFailedWorktreeExists, StartFailedRefused:
	default:
		return invalidEvent(e, fmt.Sprintf("unknown kind %q", p.Kind))
	}

	w.Phase = PhaseStartFailed
	w.StartFailure = p.Kind
	w.Reason = p.Reason
	s.setWorker(&w)

	return nil
}

// applyWorkerObserved records the observed state of a worker.
func applyWorkerObserved(s *State, e *Event) error {
	var p WorkerObserved
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, err := activeWorker(s, e, p.Issue, p.ID)
	if err != nil {
		return err
	}

	if reason := invalidObservation(&p); reason != "" {
		return invalidEvent(e, reason)
	}

	// An observation that only tells how far the worker is leaves everything else as it was, the time it was seen so
	// as well: an idle worker is not new for it.
	if (p.Step != "" || !p.ActiveAt.IsZero()) && !w.Changed(&p) {
		w.setProgress(&p)
		s.setWorker(&w)

		return nil
	}

	if p.BlockedOn != BlockedOnQuestion || !p.AskedAt.Equal(w.AskedAt) || p.Ask != w.Ask {
		w.NotSent = ""
	}

	// A worker that does something got the fix that may not have reached it, or the user pasted it. One that surely
	// did not reach it may be what the worker still did before.
	if (p.State == WorkerWorking || p.State == WorkerBlocked) && !w.Fix.NotSent {
		w.Fix.Failure = ""
	}

	w.Phase = phaseOf(p.State)
	w.BlockedOn = p.BlockedOn
	w.AskedAt = p.AskedAt
	w.Ask, w.Why = p.Ask, p.Why
	w.EndState = p.EndState
	w.Since = e.Time
	w.setProgress(&p)
	w.endFix(&s.Run.Config)

	// The answer is kept while the worker goes on, so that the same question cannot be answered again if it comes back.
	if p.State == WorkerBlocked && !w.answered() {
		w.Answer = nil
	}

	s.setWorker(&w)
	s.nameAttention(&w)

	if p.State == WorkerEnded {
		s.Backlog.Stale = true
	}

	return nil
}

// invalidObservation says what is wrong with p, or returns "" when its fields fit together.
func invalidObservation(p *WorkerObserved) string {
	if phaseOf(p.State) == "" {
		return fmt.Sprintf("unknown state %q", p.State)
	}

	switch p.BlockedOn {
	case "", BlockedOnPermission, BlockedOnQuestion, BlockedOnDialog:
	default:
		return fmt.Sprintf("unknown blocked_on %q", p.BlockedOn)
	}

	switch p.EndState {
	case "", EndStopped, EndFailed, EndGone:
	default:
		return fmt.Sprintf("unknown end_state %q", p.EndState)
	}

	if (p.BlockedOn != "") != (p.State == WorkerBlocked) {
		return fmt.Sprintf("state %q with blocked_on %q", p.State, p.BlockedOn)
	}

	if (p.EndState != "") != (p.State == WorkerEnded) {
		return fmt.Sprintf("state %q with end_state %q", p.State, p.EndState)
	}

	return ""
}

// applyWorkerFinished records the result of a worker. Of a worker that was sent back, the fix is over then.
func applyWorkerFinished(s *State, e *Event) error {
	var p WorkerFinished
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, err := activeWorker(s, e, p.Issue, p.ID)
	if err != nil {
		return err
	}

	switch p.Status {
	case ResultPROpen:
		if p.PRURL == "" {
			return invalidEvent(e, "no pull request URL")
		}
	case ResultStopped, ResultFailed:
	default:
		return invalidEvent(e, fmt.Sprintf("unknown status %q", p.Status))
	}

	w.Phase = PhaseFinished
	w.BlockedOn = ""
	w.AskedAt = time.Time{}
	w.Ask, w.Why, w.Answer, w.NotSent = "", "", nil, ""
	w.Fix.Failure, w.Fix.NotSent = "", false
	w.Result = &p
	w.endFix(&s.Run.Config)
	w.startCleanup(&s.Run.Config)
	s.setWorker(&w)
	s.Backlog.Stale = true

	return nil
}

// startingWorker returns the worker of issue, which must be waiting for its session.
func startingWorker(s *State, e *Event, issue int) (Worker, error) {
	w, ok := s.Workers[issue]
	if !ok || w.Phase != PhaseStarting {
		return Worker{}, invalidEvent(e, fmt.Sprintf("no worker is being started for issue #%d", issue))
	}

	return w, nil
}

// activeWorker returns the worker of issue, which must have the session id and not have reached its end.
func activeWorker(s *State, e *Event, issue int, id string) (Worker, error) {
	w, ok := s.Workers[issue]
	if !ok || id == "" || w.ID != id || !w.Active() {
		return Worker{}, invalidEvent(e, fmt.Sprintf("no active worker %q for issue #%d", id, issue))
	}

	return w, nil
}
