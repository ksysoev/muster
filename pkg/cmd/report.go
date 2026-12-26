package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/engine"
)

// reporter tells the user what happens in a run, one line per event, and notifies them of what needs them.
type reporter struct {
	// now tells the time, time.Now when nil.
	now func() time.Time
	w   io.Writer
	// notifier gets the line of every item that opens. It may be nil.
	notifier *notifier
	// gates holds what the user was last told about the merge gate, by issue.
	gates map[int]string
	// held holds the source of each follow-up that the user was told waits for it, by the number of the follow-up.
	held map[int]int
	// shown is what the last table printed said, without the time of the workers' last activity.
	shown string
	// hints are the commands the user is told to type.
	hints core.Hints
	// jobNotes returns where the notes of a worker are while it is not removed, for the final report.
	jobNotes func(w *core.Worker) string
	// jobsDir is the directory that holds the job directories of all workers, see workerAgent.
	jobsDir string
	// judging are the issues of the triage that goes on.
	judging []int
	// waiting are the pull requests the user was last told about waiting for.
	waiting string
	// state is the state after the last event.
	state core.State
	// printed counts the lines printed, so that a batch that said nothing and changed nothing prints no table.
	printed int
	// tableAt is the value of printed when the last table was printed.
	tableAt int
	// mu guards what the events and the timer both use.
	mu sync.Mutex
}

// event prints e, where s is the state after it. Events that say nothing new to the user print nothing.
func (r *reporter) event(e core.Event, s *core.State) { //nolint:gocritic // hugeParam: the signature is engine.Config's
	r.mu.Lock()
	defer r.mu.Unlock()

	r.state = *s

	switch e.Type {
	case core.EventRunResumed:
		r.resumed(s, e.Time)
	case core.EventRunFinished:
		if s.Run.FinishReason == core.ReasonInterrupted {
			r.line("Interrupted. Workers that still run keep going; run the same command again to resume.")

			return
		}

		r.line("Run finished: %s%s%s", s.Run.FinishReason, waitedText(s), leftText(s))
	case core.EventBacklogObserved:
		r.waits(s)
	case core.EventIssueChanged:
		r.change(&e, s)
	case core.EventIdleStarted:
		r.line("queue empty, watching for new issues (%d min left)", minutesLeft(s.Idle, e.Time))
	case core.EventWorkerStarting, core.EventWorkerStarted, core.EventWorkerStartFailed, core.EventWorkerObserved, core.EventWorkerFinished:
		r.workerEvent(&e, s)
	case core.EventPullRequestObserved, core.EventNotesKept, core.EventWorkerRemoved, core.EventWorkerRemoveFailed:
		if err := r.cleanup(&e, s); err != nil {
			slog.Warn("Event not shown", slog.String("type", string(e.Type)), slog.Any("error", err))
		}
	case core.EventGateObserved, core.EventMergeStarted, core.EventMergeFinished, core.EventBranchDeleteFailed:
		if err := r.merge(&e, s); err != nil {
			slog.Warn("Event not shown", slog.String("type", string(e.Type)), slog.Any("error", err))
		}
	case core.EventAttentionOpened:
		for i := range s.Attention {
			if s.Attention[i].ID == e.Seq {
				text := attentionText(&s.Attention[i], s, r.hints)
				r.line("%s", text)
				r.notifier.notify(text)
			}
		}
	case core.EventAnswerGiven, core.EventAnswerDelivered, core.EventAnswerFailed, core.EventAnswerRefused:
		r.answer(&e, s)
	case core.EventFixStarted, core.EventFixDelivered, core.EventFixFailed, core.EventGaveUp:
		if err := r.fix(&e, s); err != nil {
			slog.Warn("Event not shown", slog.String("type", string(e.Type)), slog.Any("error", err))
		}
	case core.EventProviderDegraded, core.EventProviderRecovered:
		r.provider(&e, s)
	case core.EventTriageStarted, core.EventTriageFinished, core.EventVerdictApplied, core.EventVerdictFailed:
		r.triage(&e, s)
	default:
	}
}

// workerEvent prints the step in the life of a worker that e records, where s is the state after e.
func (r *reporter) workerEvent(e *core.Event, s *core.State) {
	var p struct {
		Kind   core.StartFailure `json:"kind"`
		Reason string            `json:"reason"`
		Issue  int               `json:"issue"`
	}

	if err := json.Unmarshal(e.Payload, &p); err != nil {
		slog.Warn("Event not shown", slog.String("type", string(e.Type)), slog.Any("error", err))

		return
	}

	// The state has no worker any more then.
	if p.Kind == core.StartFailedNoSession {
		r.line("#%d not started by the earlier run: %s", p.Issue, p.Reason)

		return
	}

	w := s.Workers[p.Issue]

	// An event that only tells how far the worker is does not move the time it was seen so.
	if e.Type == core.EventWorkerObserved && w.Since != e.Time {
		return
	}

	r.worker(&w)
}

// provider prints that a call of a provider began to fail, or works again, where s is the state after e. A failure in
// a streak that was told of already prints nothing.
func (r *reporter) provider(e *core.Event, s *core.State) {
	// The payloads of these events have fields of the same names.
	var p core.ProviderDegraded
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		slog.Warn("Event not shown", slog.String("type", string(e.Type)), slog.Any("error", err))

		return
	}

	if e.Type == core.EventProviderRecovered {
		r.line("%s works again", callName(p.Call, r.hints))

		return
	}

	if d, ok := s.Degraded[p.Call]; !ok || d.Failures != 1 {
		return
	}

	retry := "retrying"
	if p.RateLimited && !p.RetryAt.IsZero() {
		retry = "GitHub's rate limit is hit, retrying after " + p.RetryAt.Local().Format(time.TimeOnly)
	}

	r.line("%s failed: %s; %s", callName(p.Call, r.hints), p.Error, retry)
}

// answer prints how the user's answer to a worker went, where s is the state after e.
func (r *reporter) answer(e *core.Event, s *core.State) {
	// The payloads of these events have fields of the same names.
	var p core.AnswerFailed
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		slog.Warn("Event not shown", slog.String("type", string(e.Type)), slog.Any("error", err))

		return
	}

	switch e.Type {
	case core.EventAnswerGiven:
		r.line("#%d: sending your answer to worker %s", p.Issue, p.ID)
	case core.EventAnswerDelivered:
		r.line("#%d: your answer reached worker %s", p.Issue, p.ID)
	case core.EventAnswerFailed:
		if p.NotSent {
			r.line("#%d: %s. Once that is fixed: %s", p.Issue, p.Reason, answerCommand(p.Issue, s))

			return
		}

		worktree := s.Workers[p.Issue].Worktree
		r.line("#%d: your answer was not delivered (%s), paste it yourself: %s, or give the worker up: %s",
			p.Issue, p.Reason, r.hints.Attach(p.ID, worktree), r.hints.Remove(p.ID, worktree))
	default:
		r.line("#%d: answer refused: %s", p.Issue, p.Reason)
	}
}

// fix prints how sending a pull request back to its worker went, or that muster gave up on it, where s is the state
// after e.
func (r *reporter) fix(e *core.Event, s *core.State) error {
	// The payloads of these events have fields of the same names.
	var p core.FixFailed
	if err := decodeEvent(e, &p); err != nil {
		return err
	}

	w := s.Workers[p.Issue]
	f := &w.Fix

	switch e.Type {
	case core.EventFixStarted:
		if f.Kind == core.VerdictBehind {
			r.line("#%d: pull request is behind %s, sent back to worker %s to bring it up to date, no attempt used (%s)",
				p.Issue, f.Detail, p.ID, f.URL)

			return nil
		}

		r.line("#%d: pull request sent back to worker %s: %s, attempt %d/%d (%s)", p.Issue, p.ID, f.Kind, f.Attempt, core.MaxFixes, f.URL)
	case core.EventFixDelivered:
		r.line("#%d: worker %s got the fix, details in %s", p.Issue, p.ID, f.File)
	case core.EventFixFailed:
		if w.FixNotStarted() || w.Fix.Gone {
			r.line("#%d: the fix could not be prepared (%s), nothing was sent to worker %s", p.Issue, p.Reason, p.ID)

			return nil
		}

		r.line("#%d: the fix may not have reached worker %s (%s), paste it yourself: %s",
			p.Issue, p.ID, p.Reason, r.hints.Attach(p.ID, w.Worktree))
	default:
		var g core.GaveUp
		if err := decodeEvent(e, &g); err != nil {
			return err
		}

		if g.Kind == core.GaveUpEnded {
			r.line("#%d: gave up on %s (%s), worktree kept: %s", g.Issue, g.URL, gaveUpText(&w), worktreeAt(&w, r.hints))

			return nil
		}

		r.line("#%d: gave up on %s (%s), worker %s kept: %s", g.Issue, g.URL, gaveUpText(&w), w.ID, r.hints.Attach(w.ID, w.Worktree))
	}

	return nil
}

// gaveUpText says why muster gave up on the pull request of w.
func gaveUpText(w *core.Worker) string {
	switch w.Fix.GaveUp {
	case core.VerdictClosed:
		return "closed without merging"
	case core.GaveUpEnded:
		return "its worker ended before it fixed it"
	case core.GaveUpStopped:
		return "its worker stopped instead of fixing it"
	case core.GaveUpFailed:
		return "its worker failed to fix it"
	default:
	}

	verdict := core.Verdict{Kind: w.Fix.GaveUp, Detail: strings.ReplaceAll(w.Fix.GaveUpDetail, ",", ", ")}

	return fmt.Sprintf("%s after %d fixes", verdict.String(), core.MaxFixes)
}

// change prints how an issue of the backlog changed, as recorded by e, where s is the state after e.
func (r *reporter) change(e *core.Event, s *core.State) {
	var p core.IssueChanged
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		slog.Warn("Event not shown", slog.String("type", string(e.Type)), slog.Any("error", err))

		return
	}

	switch {
	case p.Kind != core.ChangeGone:
		detail := p.Detail
		if detail != "" && p.Status == core.StatusBlocked {
			detail = "by " + strings.ReplaceAll(detail, ",", ", ")
		}

		r.line("%s #%d %s%s", p.Kind, p.Issue, p.Status, within(detail))
	case p.Worker != "":
		r.line("gone #%d %s: closed or not in scope any more, its worker keeps running: %s",
			p.Issue, p.Worker, r.hints.Attach(p.Worker, s.Workers[p.Issue].Worktree))
	default:
		r.line("gone #%d: closed or not in scope any more", p.Issue)
	}
}

// minutesLeft returns how many minutes of the wait idle are left at the time now, rounded up.
func minutesLeft(idle *core.Idle, now time.Time) int {
	return int(math.Ceil(idle.Until.Sub(now).Minutes()))
}

// waitedText says that a run ended because no new work came up in the time it waited for some, or is empty.
func waitedText(s *core.State) string {
	if s.Idle == nil || !s.Idle.Expired {
		return ""
	}

	return fmt.Sprintf(", no new work for %d min", s.Run.Config.IdleExit)
}

// waits prints which pull requests the run waits for when nothing else keeps it going, once for the same ones.
func (r *reporter) waits(s *core.State) {
	if core.Remaining(s) != core.ActivityPullRequest {
		return
	}

	var byUser, byMuster []string

	for _, pr := range core.WaitingPRs(s) {
		text := issueRef(pr.Issue) + " → " + pr.PullRequest

		if pr.ByUser {
			byUser = append(byUser, text)
		} else {
			byMuster = append(byMuster, text)
		}
	}

	var parts []string

	if len(byUser) > 0 {
		parts = append(parts, "for you to merge or close "+strings.Join(byUser, ", "))
	}

	if len(byMuster) > 0 {
		parts = append(parts, "for "+strings.Join(byMuster, ", ")+" to be merged")
	}

	waiting := strings.Join(parts, " and ")
	if waiting == r.waiting {
		return
	}

	r.waiting = waiting
	r.line("Waiting %s (Ctrl-C ends the wait, the same command resumes it)", waiting)
}

// merge prints what the merge gate says about a pull request when that is something else than before, and how a merge
// went.
func (r *reporter) merge(e *core.Event, s *core.State) error {
	// The payloads of these events have fields of the same names.
	var p core.MergeFinished
	if err := decodeEvent(e, &p); err != nil {
		return err
	}

	w := s.Workers[p.Issue]

	if w.PullRequest == core.PullRequestMerged && e.Type != core.EventBranchDeleteFailed {
		r.line("#%d merged → %s", p.Issue, unblocksText(core.Unblocks(s, p.Issue)))

		return nil
	}

	if w.PullRequest == core.PullRequestNone {
		left := ""
		if w.Cleanup != core.CleanupDone {
			left = ", worker " + w.ID + " left in place"
		}

		r.line("#%d: %s is not the worker's pull request (%s), muster leaves it to you%s", p.Issue, w.Result.PRURL, w.Gate.Detail, left)

		return nil
	}

	switch e.Type {
	case core.EventGateObserved:
		text := gateText(&w)
		if text != "" && text != r.gates[p.Issue] {
			r.line("#%d: pull request %s", p.Issue, text)
		}

		if r.gates == nil {
			r.gates = make(map[int]string)
		}

		r.gates[p.Issue] = text
	case core.EventMergeStarted:
		r.line("#%d: pull request passed, merging it", p.Issue)
	case core.EventMergeFinished:
		if p.State == core.MergeQueued {
			r.line("#%d: merge queued, GitHub merges the pull request when it is its turn", p.Issue)

			return nil
		}

		r.line("#%d: merge failed (%s), trying again in 10 minutes if the pull request still passes", p.Issue, p.Reason)
	default:
		r.line("#%d: branch not deleted on GitHub (%s)", p.Issue, p.Reason)
	}

	return nil
}

// unblocksText says which issues a merge unblocks.
func unblocksText(issues []int) string {
	if len(issues) == 0 {
		return "unblocks nothing"
	}

	return "unblocks " + issueRefs(issues)
}

// gateText says what the merge gate found about the pull request of w, or is empty when that is not worth a line.
func gateText(w *core.Worker) string {
	left := " — muster leaves that to you and merges it once it passes"

	// muster does not ask for the merge of such a one again.
	queued := w.Merge.State == core.MergeQueued || w.Merge.State == core.MergeDropped

	switch {
	case queued:
		left = ""
	case w.Fix.Wanted:
		left = " — muster sends it back to its worker"
	case w.Fix.GiveUp:
		left = " — muster gives up on it"
	}

	names := strings.ReplaceAll(w.Gate.Detail, ",", ", ")

	switch w.Gate.Kind {
	case core.VerdictPending:
		return pendingText(w.Gate.Wait, names, queued)
	case core.VerdictRed:
		return "failed its checks" + detail(names) + left
	case core.VerdictConflict:
		return "has conflicts with " + w.Gate.Detail + left
	case core.VerdictBehind:
		return "is behind " + w.Gate.Detail + " and must be brought up to date" + left
	case core.VerdictChangesRequested:
		return "has changes requested" + left
	case core.VerdictDraft:
		return "is a draft, it is merged once it is ready for review and passes"
	case core.VerdictClosed:
		if w.Cleanup == core.CleanupDone {
			return "is closed"
		}

		return "is closed, worker " + w.ID + " left in place"
	case core.VerdictUnknown:
		return "not checked (" + w.Gate.Detail + "), trying again"
	default:
		if !w.Merge.Wanted && !queued {
			return "passed, GitHub merges it by itself"
		}

		return ""
	}
}

// pendingText says what a pull request waits for, or is empty when that is not worth a line: names are its checks and
// queued tells whether GitHub was asked to merge it.
func pendingText(wait core.Wait, names string, queued bool) string {
	switch {
	case queued:
		return ""
	case wait == core.WaitChecks:
		return "waits for its checks" + detail(names)
	case wait == core.WaitApproval:
		return "waits for a person to approve its checks" + detail(names)
	case wait == core.WaitReview:
		return "waits for a review"
	case wait == core.WaitBlocked:
		return "is blocked by a rule of the repository"
	default:
		// GitHub knows in a moment.
		return ""
	}
}

// leftText says which issues of the queue a run that is out of work leaves behind and why, grouped by status.
func leftText(s *core.State) string {
	if s.Run.FinishReason != core.ReasonNothingReady {
		return ""
	}

	groups := make(map[core.Status][]string)

	left := core.Left(s)
	for i := range left {
		text := issueRef(left[i].Number)

		switch w, ok := s.Workers[left[i].Number]; {
		case ok:
			text += " (" + w.Reason + ")"
		case left[i].Status == core.StatusBlocked:
			text += " (by " + strings.Join(left[i].Blockers, ", ") + ")"
		}

		groups[left[i].Status] = append(groups[left[i].Status], text)
	}

	var parts []string

	for _, status := range core.Statuses() {
		if issues := groups[status]; len(issues) > 0 {
			name := string(status)
			if status == core.StatusReady {
				name = "not started"
			}

			parts = append(parts, name+" "+strings.Join(issues, ", "))
		}
	}

	if len(parts) == 0 {
		return ""
	}

	return ". Left: " + strings.Join(parts, "; ")
}

// resumed prints that an earlier run goes on at the time now, which workers it still has, what still needs the user and
// whether it still waits for a usage limit to reset or for new work. Nobody is notified again.
func (r *reporter) resumed(s *core.State, now time.Time) {
	r.line("Resuming the run started at %s", formatTime(s.Run.StartedAt))

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		w := s.Workers[issue]
		if w.Phase == core.PhaseStarting {
			r.line("#%d was being started, looking for its session (up to 2 minutes)", w.Issue)
		}

		if w.Active() && w.ID != "" {
			r.line("#%d already has session %s (%s), look in with: %s", w.Issue, w.Name, w.ID, r.hints.Attach(w.ID, w.Worktree))

			// Only changes are events, so a worker that is idle already would not be mentioned again.
			if w.Phase == core.PhaseIdle {
				r.worker(&w)
			}
		}
	}

	for i := range s.Attention {
		r.line("%s", attentionText(&s.Attention[i], s, r.hints))
	}

	if l, limited := core.TriageLimited(s); limited {
		r.line("Triage: %s", limitLine(&l, now.In(r.clock().Location())))
	}

	if core.WaitsForWork(s) && !core.IdleOver(s, now) {
		r.line("Still watching for new issues (%d min left)", minutesLeft(s.Idle, now))
	}
}

// worker prints where w is now. What a blocked worker needs is an attention item, with a line of its own.
func (r *reporter) worker(w *core.Worker) {
	switch w.Phase {
	case core.PhaseStarting:
		r.line("#%d starting, this can take a minute", w.Issue)
	case core.PhaseStarted:
		r.line("#%d started: session %s (%s) in %s, look in with: %s",
			w.Issue, w.Name, w.ID, worktreeAt(w, r.hints), r.hints.Attach(w.ID, w.Worktree))
	case core.PhaseStartFailed:
		if w.StartFailure == core.StartFailedWorktreeExists {
			r.line("#%d not started: %s, left from an earlier run? muster leaves it alone", w.Issue, w.Reason)

			return
		}

		r.line("#%d not started: %s", w.Issue, w.Reason)
	case core.PhaseWorking:
		r.line("#%d working", w.Issue)
	case core.PhaseIdle:
		r.line("#%d idle with no result yet, it may wait for a background job or for you: %s", w.Issue, r.hints.Attach(w.ID, w.Worktree))
	case core.PhaseEnded:
		if w.EndState == core.EndGone {
			r.line("#%d ended without a result (%s)", w.Issue, w.EndState)

			return
		}

		r.line("#%d ended without a result (%s): %s", w.Issue, w.EndState, r.hints.Attach(w.ID, w.Worktree))
	case core.PhaseFinished:
		r.result(w)
	default:
	}
}

// result prints the result w reported.
func (r *reporter) result(w *core.Worker) {
	if w.Result.Status != core.ResultPROpen {
		r.line("#%d %s: %s — %s", w.Issue, w.Result.Status, w.Result.Reason, r.hints.Attach(w.ID, w.Worktree))

		return
	}

	ci := ""
	if w.Result.CI != "" {
		ci = " (ci=" + w.Result.CI + ")"
	}

	r.line("#%d → %s%s", w.Issue, w.Result.PRURL, ci)
}

// cleanup prints how e went: a step of the cleanup of a finished worker, or a change of its pull request after that.
// An open pull request is not mentioned again, nor the head of a merged one that was read.
func (r *reporter) cleanup(e *core.Event, s *core.State) error {
	switch e.Type {
	case core.EventPullRequestObserved:
		var p core.PullRequestObserved
		if err := decodeEvent(e, &p); err != nil {
			return err
		}

		w := s.Workers[p.Issue]
		id := w.ID

		switch {
		case w.HeadRead && p.Reason != "":
			// The head of the merged pull request was read for the removal of the worker, which goes on without it.
			r.line("#%d: head of the merged pull request not read (%s)", p.Issue, p.Reason)

			return nil
		case w.HeadRead:
			return nil
		default:
		}

		switch p.State {
		case core.PullRequestOpen:
		case core.PullRequestNone:
			r.line("#%d: %s, worker %s left in place", p.Issue, p.Reason, id)
		case core.PullRequestMerged, core.PullRequestClosed:
			// A worker without a cleanup is one that ended before it fixed its pull request.
			if w.Cleanup != core.CleanupSkipped && w.Cleanup != "" {
				r.line("#%d: pull request is %s", p.Issue, p.State)

				return nil
			}

			r.line("#%d: pull request is %s, worker %s left in place", p.Issue, p.State, id)
		case core.PullRequestUnknown:
			r.line("#%d: pull request not checked (%s), worker %s left in place", p.Issue, p.Reason, id)
		default:
		}
	case core.EventNotesKept:
		var p core.NotesKept
		if err := decodeEvent(e, &p); err != nil {
			return err
		}

		switch p.Outcome {
		case core.NotesFailed:
			r.line("#%d: notes not kept (%s), worker %s left in place", p.Issue, p.Reason, p.ID)
		case core.NotesNone:
			r.line("#%d: the worker left no notes", p.Issue)
		default:
			r.line("#%d: notes kept in %s", p.Issue, p.Dir)
		}
	case core.EventWorkerRemoved:
		var p core.WorkerRemoved
		if err := decodeEvent(e, &p); err != nil {
			return err
		}

		r.line("#%d: worker %s removed", p.Issue, p.ID)
	default:
		var p core.WorkerRemoveFailed
		if err := decodeEvent(e, &p); err != nil {
			return err
		}

		r.line("#%d: worker %s not removed (%s)", p.Issue, p.ID, p.Reason)
	}

	return nil
}

// decodeEvent decodes the payload of e into v.
func decodeEvent(e *core.Event, v any) error {
	if err := json.Unmarshal(e.Payload, v); err != nil {
		return fmt.Errorf("failed to decode %s (seq %d): %w", e.Type, e.Seq, err)
	}

	return nil
}

// line prints one line. Much of it comes from the workers, so it is cleaned.
func (r *reporter) line(format string, args ...any) {
	r.printed++

	_, _ = fmt.Fprintln(r.w, cleanText(fmt.Sprintf(format, args...)))
}

// clock returns the time now.
func (r *reporter) clock() time.Time {
	if r.now != nil {
		return r.now()
	}

	return time.Now()
}

// batch prints the status table after a batch of events, whose lines were printed already, where s is the state after
// them. A run that is over prints its final report instead.
func (r *reporter) batch(s *core.State) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.state = *s

	if s.Run.Finished {
		return
	}

	r.holds()

	// A batch that only moved the last activity of workers has nothing to add to what the user saw.
	if t := buildStatusTable(&r.state, r.clock(), r.hints); r.printed == r.tableAt && t.signature() == r.shown {
		return
	}

	r.table()
}

// holds prints which follow-ups wait for their source, once for each.
func (r *reporter) holds() {
	for _, h := range core.HeldFollowUps(&r.state) {
		if r.held[h.Issue] == h.Source {
			continue
		}

		if r.held == nil {
			r.held = make(map[int]int)
		}

		r.held[h.Issue] = h.Source
		r.line("%s %s", issueRef(h.Issue), heldText(h.Source))
	}
}

// heldText says that a follow-up waits for source.
func heldText(source int) string { return fmt.Sprintf("waits for %s, its source", issueRef(source)) }

// table prints the status table of the state of r and remembers what it said.
func (r *reporter) table() {
	now := r.clock()
	t := buildStatusTable(&r.state, now, r.hints)

	t.render(r.w, now)

	r.shown = t.signature()
	r.tableAt = r.printed
}

// tick prints the status table when something but the time of the workers' last activity changed since the last one.
func (r *reporter) tick() {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.state.Run.Started || r.state.Run.Finished {
		return
	}

	t := buildStatusTable(&r.state, r.clock(), r.hints)
	if t.signature() == r.shown {
		return
	}

	r.table()
}

// follow runs eng with cfg and prints the progress of the run every cfg.UpdateEvery minutes and the final report at its
// end. It returns the error of the run.
func (r *reporter) follow(ctx context.Context, cfg *runConfig, eng *engine.Engine) error {
	stopTimer := r.every(ctx, time.Duration(cfg.UpdateEvery)*time.Minute)

	err := eng.Run(ctx, cfg.core())

	stopTimer()
	r.final()

	return err
}

// every calls tick every d until ctx is canceled or the returned function is called, which waits for the last call.
func (r *reporter) every(ctx context.Context, d time.Duration) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	go func() {
		defer close(done)

		ticker := time.NewTicker(d)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.tick()
			}
		}
	}()

	return func() {
		cancel()
		<-done
	}
}

// final prints the final report of the run, once the run has stopped, finished or not.
func (r *reporter) final() {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.state.Run.Started {
		return
	}

	_, _ = fmt.Fprintln(r.w)

	report := finalReport{s: &r.state, hints: r.hints, jobNotes: r.jobNotes, jobsDir: r.jobsDir, now: r.clock()}
	report.print(r.w)
}
