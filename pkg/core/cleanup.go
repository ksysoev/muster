package core

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
)

// CleanupPhase is how far muster is with putting away a worker whose pull request is open, or merged when the run merges
// pull requests: check the pull request, keep the worker's notes, remove the worker. Each step is taken only when the
// one before it went well.
type CleanupPhase string

// Cleanup phases. A worker that is not to be cleaned up has the empty phase.
const (
	// CleanupCheckPR is a worker whose pull request is to be checked.
	CleanupCheckPR CleanupPhase = "check_pr"
	// CleanupKeepNotes is a worker whose notes are to be kept.
	CleanupKeepNotes CleanupPhase = "keep_notes"
	// CleanupRemove is a worker that is to be removed. Its notes are safe.
	CleanupRemove CleanupPhase = "remove"
	// CleanupDone is a worker that was removed.
	CleanupDone CleanupPhase = "done"
	// CleanupFailed is a worker left in place because a step failed. The cleanup starts again when the run is resumed and
	// when the pull request is merged.
	CleanupFailed CleanupPhase = "failed"
	// CleanupSkipped is a worker left in place for good because its pull request was not open any more when the cleanup
	// was to begin.
	CleanupSkipped CleanupPhase = "skipped"
)

// pending reports whether the cleanup has a step to take.
func (p CleanupPhase) pending() bool {
	return p == CleanupCheckPR || p == CleanupKeepNotes || p == CleanupRemove
}

// unfinished reports whether the cleanup was begun and neither came to its end nor was given up.
func (p CleanupPhase) unfinished() bool { return p.pending() || p == CleanupFailed }

// PullRequestState is the state of a pull request.
type PullRequestState string

// Pull request states.
const (
	PullRequestOpen   PullRequestState = "open"
	PullRequestClosed PullRequestState = "closed"
	PullRequestMerged PullRequestState = "merged"
	// PullRequestUnknown is a pull request that cannot be read.
	PullRequestUnknown PullRequestState = "unknown"
	// PullRequestNone is a pull request that the run's repository does not have or that is not the worker's, so what the
	// worker reported is wrong.
	PullRequestNone PullRequestState = "none"
)

// maybeOpen reports whether a pull request last seen in state p, empty when it was not looked at, is neither merged nor
// closed as far as muster knows.
func (p PullRequestState) maybeOpen() bool {
	return p == "" || p == PullRequestOpen || p == PullRequestUnknown
}

// PullRequestObserved is the payload of EventPullRequestObserved.
type PullRequestObserved struct {
	// URL is the pull request.
	URL string `json:"url"`
	// State is the state of the pull request.
	State PullRequestState `json:"state"`
	// Reason says why State is PullRequestUnknown or PullRequestNone, or why the head of a merged pull request could not
	// be read.
	Reason string `json:"reason,omitempty"`
	// Head is the commit at the head of a merged pull request, read when its worker was to be removed and the head was
	// not known. It is empty otherwise.
	Head string `json:"head,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// NotesOutcome is what became of a worker's notes.
type NotesOutcome string

// Notes outcomes.
const (
	// NotesAlreadyKept is notes that were in their final place already. Nothing was copied.
	NotesAlreadyKept NotesOutcome = "kept"
	// NotesCopied is notes that were copied to their final place.
	NotesCopied NotesOutcome = "copied"
	// NotesNone is a worker that left no notes.
	NotesNone NotesOutcome = "none"
	// NotesFailed is notes that are not safe. The worker must not be removed.
	NotesFailed NotesOutcome = "failed"
)

// NotesKept is the payload of EventNotesKept.
type NotesKept struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Outcome is what became of the notes.
	Outcome NotesOutcome `json:"outcome"`
	// Dir is where the notes are, set when Outcome is NotesAlreadyKept or NotesCopied.
	Dir string `json:"dir,omitempty"`
	// From is where the notes were copied from, set when Outcome is NotesCopied.
	From string `json:"from,omitempty"`
	// Reason says why Outcome is NotesFailed.
	Reason string `json:"reason,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// WorkerRemoved is the payload of EventWorkerRemoved.
type WorkerRemoved struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// WorkerRemoveFailed is the payload of EventWorkerRemoveFailed.
type WorkerRemoveFailed struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Reason is the runtime's message.
	Reason string `json:"reason"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// startCleanup makes the pull request check the next step of w when w is to be cleaned up under cfg. While pull
// requests are merged, a worker may still be needed to fix its own, so it is only cleaned up once that is merged.
// A cleanup that came to its end is left alone.
func (w *Worker) startCleanup(cfg *RunConfig) {
	// The head of a merged pull request that could not be read is read again.
	w.HeadRead = false

	switch {
	case w.Cleanup == CleanupDone || w.Cleanup == CleanupSkipped:
	case cfg.NoMerge && w.WaitsForMerge():
		w.Cleanup = CleanupCheckPR
	case w.Cleanup.unfinished() && w.PullRequest == PullRequestMerged:
		w.Cleanup = CleanupKeepNotes
	default:
		w.Cleanup = ""
	}
}

// applyPullRequestObserved records the state of the pull request of a worker that waits for it to be merged, or that muster
// gave up on, and takes the cleanup of the worker further when it waited to know that state. It also records the head of a
// merged pull request that was read for the removal of its worker.
func applyPullRequestObserved(s *State, e *Event) error {
	var p PullRequestObserved
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, ok := s.Workers[p.Issue]
	if ok && w.needsMergedHead() {
		if p.State != PullRequestMerged {
			return invalidEvent(e, fmt.Sprintf("the pull request of issue #%d was merged, not %q", p.Issue, p.State))
		}

		// The head is empty when it could not be read. The worker is removed without it then.
		w.MergedHead, w.HeadRead = p.Head, true
		s.setWorker(&w)

		return nil
	}

	if !ok || (!w.WaitsForMerge() && !w.LeftOpen()) {
		return invalidEvent(e, fmt.Sprintf("the worker of issue #%d waits for no pull request", p.Issue))
	}

	switch p.State {
	case PullRequestOpen, PullRequestUnknown:
	case PullRequestMerged:
		// A head that is known is kept when this check does not tell one.
		if p.Head != "" {
			w.MergedHead = p.Head
		}

		w.MergedAt = e.Time
		s.Backlog.Stale = true
	case PullRequestClosed, PullRequestNone:
		s.Backlog.Stale = true
	default:
		return invalidEvent(e, fmt.Sprintf("unknown state %q", p.State))
	}

	w.Cleanup = w.cleanupAfter(p.State)
	w.PullRequest = p.State
	s.setWorker(&w)

	return nil
}

// cleanupAfter returns the next step of the cleanup of w once its pull request was seen in state, where w still has
// the state it was seen in before.
func (w *Worker) cleanupAfter(state PullRequestState) CleanupPhase {
	checking := w.Cleanup == CleanupCheckPR

	switch state {
	case PullRequestOpen:
		if checking || (w.Cleanup == CleanupFailed && w.PullRequest == PullRequestUnknown) {
			return CleanupKeepNotes
		}
	case PullRequestMerged:
		if checking && w.PullRequest == "" {
			return CleanupSkipped
		}

		// The cleanup had begun before and failed or was cut short, also in an earlier process.
		if w.Cleanup.unfinished() {
			return CleanupKeepNotes
		}
	case PullRequestClosed, PullRequestNone:
		if w.Cleanup.unfinished() {
			return CleanupSkipped
		}
	case PullRequestUnknown:
		if checking {
			return CleanupFailed
		}
	default:
	}

	return w.Cleanup
}

// applyNotesKept records what became of the notes of a worker.
func applyNotesKept(s *State, e *Event) error {
	var p NotesKept
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, err := cleaningWorker(s, e, p.Issue, CleanupKeepNotes)
	if err != nil {
		return err
	}

	if w.ID != p.ID {
		return invalidEvent(e, fmt.Sprintf("the worker of issue #%d is not %q", p.Issue, p.ID))
	}

	switch p.Outcome {
	case NotesAlreadyKept, NotesCopied, NotesNone:
		w.Cleanup = CleanupRemove
		w.NotesDir, w.NotesFailed = p.Dir, ""
	case NotesFailed:
		w.Cleanup = CleanupFailed
		w.NotesFailed = p.Reason
	default:
		return invalidEvent(e, fmt.Sprintf("unknown outcome %q", p.Outcome))
	}

	s.setWorker(&w)

	return nil
}

// applyWorkerRemoval records that a worker was removed, or that it could not be, and sets its cleanup to phase.
func applyWorkerRemoval(s *State, e *Event, phase CleanupPhase) error {
	// Both payloads have these fields.
	var p WorkerRemoved
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, err := cleaningWorker(s, e, p.Issue, CleanupRemove)
	if err != nil {
		return err
	}

	if w.ID != p.ID {
		return invalidEvent(e, fmt.Sprintf("the worker of issue #%d is not %q", p.Issue, p.ID))
	}

	w.Cleanup = phase
	s.setWorker(&w)

	return nil
}

// cleaningWorker returns the worker of issue, whose cleanup must be in phase.
func cleaningWorker(s *State, e *Event, issue int, phase CleanupPhase) (Worker, error) {
	w, ok := s.Workers[issue]
	if !ok || w.Cleanup != phase {
		return Worker{}, invalidEvent(e, fmt.Sprintf("the cleanup of issue #%d is not in phase %q", issue, phase))
	}

	return w, nil
}

// cleanUpAll returns the next cleanup step of every worker that has one.
func cleanUpAll(s *State) ([]Command, error) {
	var cmds []Command

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		next, err := cleanUp(s, issue)
		if err != nil {
			return nil, err
		}

		cmds = append(cmds, next...)
	}

	return cmds, nil
}

// cleanUpNext returns the next cleanup step of the worker that event e is about, or what the run does next when that
// worker has none. Only its own step is returned: those of other workers were asked for already.
func cleanUpNext(s *State, e *Event) ([]Command, error) {
	issue, err := issueOf(e)
	if err != nil {
		return nil, err
	}

	if cmds, err := cleanUp(s, issue); err != nil || len(cmds) > 0 {
		return cmds, err
	}

	return decide(s)
}

// issueOf returns the issue that e is about.
func issueOf(e *Event) (int, error) {
	var p struct {
		Issue int `json:"issue"`
	}

	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return 0, fmt.Errorf("failed to decode %s: %w", e.Type, err)
	}

	return p.Issue, nil
}

// cleanUp returns the next cleanup step of the worker of issue, if it has one.
func cleanUp(s *State, issue int) ([]Command, error) {
	w := s.Workers[issue]
	if !s.Run.active() || !w.Cleanup.pending() {
		return nil, nil
	}

	var (
		payload any
		typ     CommandType
	)

	switch {
	case w.Cleanup == CleanupCheckPR:
		typ, payload = CommandCheckPullRequest, CheckPullRequest{Issue: issue, Repo: s.Run.Config.Repo, URL: w.Result.PRURL}
	case w.Cleanup == CleanupKeepNotes:
		typ, payload = CommandKeepNotes, KeepNotes{Issue: issue, ID: w.ID, Worktree: w.Worktree, RequestedAt: w.RequestedAt}
	case w.needsMergedHead():
		// The commits of a merged pull request are not lost when the worker is removed, but only its head tells which.
		typ = CommandCheckPullRequest
		payload = CheckPullRequest{Issue: issue, Repo: s.Run.Config.Repo, URL: w.Result.PRURL, Merged: true}
	default:
		typ, payload = CommandRemoveWorker, RemoveWorker{Issue: issue, ID: w.ID, Worktree: w.Worktree, MergedHead: w.MergedHead}
	}

	cmd, err := newCommand(string(typ)+"/"+strconv.Itoa(issue), typ, payload)
	if err != nil {
		return nil, err
	}

	return []Command{cmd}, nil
}
