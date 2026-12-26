package core

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// MaxFixes is how often muster sends a pull request that fails the merge gate back to its worker before it gives up on
// it. A pull request that is only behind its base branch uses no attempt.
const MaxFixes = 2

// Kinds of a give-up that are no verdict of the merge gate: the worker that was to fix the pull request did not.
const (
	// GaveUpEnded is a worker whose session ended while it was to fix its pull request, or was gone when it was to be
	// sent it.
	GaveUpEnded VerdictKind = "ended"
	// GaveUpStopped is a worker that reported ResultStopped instead of its fixed pull request.
	GaveUpStopped VerdictKind = "stopped"
	// GaveUpFailed is a worker that reported ResultFailed instead of its fixed pull request.
	GaveUpFailed VerdictKind = "failed"
)

// Fix is how far muster is with sending the pull request of a worker back to it, as the merge gate asks. The counts
// outlive each fix, so that a pull request is never sent back more than MaxFixes times.
type Fix struct {
	// StartedAt is when the last fix was started, zero before the first one. A result written before is not the fix's.
	StartedAt time.Time `json:"started_at,omitzero"`
	// DeliveredAt is when the message of the last fix surely reached the worker, zero before or when it did not.
	DeliveredAt time.Time `json:"delivered_at,omitzero"`
	// GaveUpAt is when muster gave up on the pull request, zero before.
	GaveUpAt time.Time `json:"gave_up_at,omitzero"`
	// FailedAt is when the last fix could not be prepared, zero when it could.
	FailedAt time.Time `json:"failed_at,omitzero"`
	// Kind is the verdict that the last fix was for.
	Kind VerdictKind `json:"kind,omitempty"`
	// Detail is the detail of that verdict: the checks that failed or the base branch.
	Detail string `json:"detail,omitempty"`
	// URL is the pull request.
	URL string `json:"url,omitempty"`
	// File is the absolute path of the file with the details of the last fix, in the worker's notes.
	File string `json:"file,omitempty"`
	// Text is the message of the last fix, which the user pastes when it did not reach the worker.
	Text string `json:"text,omitempty"`
	// Failure says why the last fix did not reach the worker, or, while the worker is finished, why it could not be
	// prepared. It is empty when it did, when that is not known yet and once the worker goes on, or, when NotSent,
	// reports a new result.
	Failure string `json:"failure,omitempty"`
	// GaveUp is the verdict that muster gave up on the pull request for, empty while it did not.
	GaveUp VerdictKind `json:"gave_up,omitempty"`
	// GaveUpDetail is the detail of that verdict.
	GaveUpDetail string `json:"gave_up_detail,omitempty"`
	// Attempts is the number of fixes that were started for a pull request that failed, conflicted or got changes
	// requested, at most MaxFixes.
	Attempts int `json:"attempts,omitempty"`
	// Behind is the number of fixes that were started for a pull request that was behind its base branch.
	Behind int `json:"behind,omitempty"`
	// Attempt is the attempt of the last fix: of a pull request that was behind, the attempts used so far.
	Attempt int `json:"attempt,omitempty"`
	// Wanted is true from the moment the gate asks for a fix until it is started or could not be prepared.
	Wanted bool `json:"wanted,omitempty"`
	// GiveUp is true from the moment muster is to give up on the pull request until that is recorded.
	GiveUp bool `json:"give_up,omitempty"`
	// Sending is true while the message of the last fix is on its way, from fix_started until its outcome.
	Sending bool `json:"sending,omitempty"`
	// NotSent is true when the message of the last fix surely did not reach the worker. Its Failure stays then until the
	// worker reports a new result: that the worker does something does not say that the user pasted it.
	NotSent bool `json:"not_sent,omitempty"`
	// Gone is true when the fix could not be prepared because the worker's session is gone, so that muster gives up.
	Gone bool `json:"gone,omitempty"`
}

// FixStarted is the payload of EventFixStarted.
type FixStarted struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Kind is the verdict the fix is for.
	Kind VerdictKind `json:"kind"`
	// Detail is the detail of that verdict.
	Detail string `json:"detail,omitempty"`
	// URL is the pull request.
	URL string `json:"url"`
	// File is the absolute path of the file with the details, in the worker's notes.
	File string `json:"file"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// Attempt is the attempt k of MaxFixes, of a pull request that is behind the attempts used so far.
	Attempt int `json:"attempt"`
}

// FixDelivered is the payload of EventFixDelivered.
type FixDelivered struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// FixFailed is the payload of EventFixFailed.
type FixFailed struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Reason is the runtime's message.
	Reason string `json:"reason"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// NotSent says that nothing was sent at all.
	NotSent bool `json:"not_sent,omitempty"`
	// Gone says that the fix could not be prepared because the worker's session is gone: none ever reaches it.
	Gone bool `json:"gone,omitempty"`
}

// GaveUp is the payload of EventGaveUp and of CommandGiveUp.
type GaveUp struct {
	// Kind is the verdict muster gives up for: red, conflict or changes-requested after MaxFixes fixes, or closed, or
	// GaveUpEnded, GaveUpStopped or GaveUpFailed.
	Kind VerdictKind `json:"kind"`
	// Detail is the detail of that verdict.
	Detail string `json:"detail,omitempty"`
	// URL is the pull request.
	URL string `json:"url"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// SendFix is the payload of CommandSendFix.
type SendFix struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Worktree is the name of the worker's git worktree, not its path.
	Worktree string `json:"worktree"`
	// Repo is the repository as "owner/repo".
	Repo string `json:"repo"`
	// URL is the pull request.
	URL string `json:"url"`
	// Kind is the verdict of the merge gate.
	Kind VerdictKind `json:"kind"`
	// Detail is the detail of that verdict: the checks that failed or the base branch.
	Detail string `json:"detail,omitempty"`
	// File is the name of the file with the details in the worker's notes, without a directory.
	File string `json:"file"`
	// Aside is the name that the worker's result.md is given in its notes, without a directory.
	Aside string `json:"aside"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// Attempt is the attempt k of Max, of a pull request that is behind the attempts used so far.
	Attempt int `json:"attempt"`
	// Max is MaxFixes.
	Max int `json:"max"`
}

// PrepareFix is what Runtime.PrepareFix needs.
type PrepareFix struct {
	// ID is the short id of the worker's session.
	ID string
	// Worktree is the name of the worker's git worktree, not its path.
	Worktree string
	// File is the name of the file with the details, without a directory.
	File string
	// Aside is the name that result.md is given, without a directory.
	Aside string
	// Details is the content of the file.
	Details string
	// Issue is the issue number.
	Issue int
}

// DeliverFix is what Runtime.SendFix needs.
type DeliverFix struct {
	// ID is the short id of the worker's session.
	ID string
	// Worktree is the name of the worker's git worktree, not its path.
	Worktree string
	// Text is the message.
	Text string
	// Issue is the issue number.
	Issue int
}

// FixMessage returns the message that sends the pull request at url back to its worker for the verdict kind with its
// detail, as attempt k of MaxFixes, with the details in the file at path. A pull request that is behind its base
// branch, the detail, uses no attempt: attempt is the count so far. It never begins with "-" or "/", so that it is not
// taken for a flag or a command.
func FixMessage(url string, kind VerdictKind, detail string, attempt int, path string) string {
	const last = "push (no force-push), wait for CI, then write result.md again as your last step."

	if kind == VerdictBehind {
		return fmt.Sprintf("PR %s is behind %s: no fix attempt used (%d of %d so far). Details: %s. "+
			"Bring it up to date, %s", url, baseOf(detail), attempt, MaxFixes, path, last)
	}

	return fmt.Sprintf("PR %s failed the merge gate (%s, attempt %d/%d). Details: %s. Fix it, %s",
		url, kind, attempt, MaxFixes, path, last)
}

// Limits of what the details file of a fix holds of the logs and reviews of a pull request.
const (
	// FixLogJobs is the number of failed jobs whose logs a red fix holds.
	FixLogJobs = 3
	// FixLogLines is the number of lines of the end of each failed log.
	FixLogLines = 40
	// FixLogLineChars is the number of characters of each line of a failed log.
	FixLogLineChars = 300
	// FixReviewChars is the number of characters of the body of a review.
	FixReviewChars = 2000
	// FixCommentChars is the number of characters of the body of a review comment.
	FixCommentChars = 1000
	// FixComments is the number of the newest review comments that the reader keeps when none is of the head commit.
	FixComments = 20
)

// FixContext is what the details file of a fix holds besides the facts of the merge gate. It is read when the fix is
// sent and written only into the file: it is not recorded in the event log.
type FixContext struct {
	// JobsErr says why the failed job logs could not be read, or is empty.
	JobsErr string
	// ReviewsErr says why the reviews and review comments could not be read, or is empty.
	ReviewsErr string
	// Jobs are the failed jobs that have a log, in the order they were found.
	Jobs []FailedJob
	// Reviews are the latest review of each reviewer that requests changes, oldest first.
	Reviews []ChangesReview
	// Comments are the inline review comments, oldest first: those made on the head commit, or else the newest ones.
	Comments []ReviewComment
}

// FailedJob is the log of a failed job.
type FailedJob struct {
	// Name is the name of the job.
	Name string
	// Log is the end of what the job failed with, as lines.
	Log string
}

// ChangesReview is a review that requests changes.
type ChangesReview struct {
	// At is when the review was submitted.
	At time.Time
	// Author is the reviewer's login.
	Author string
	// Body is the text of the review, which may be empty.
	Body string
}

// ReviewComment is an inline comment of a review.
type ReviewComment struct {
	// Author is the login of the commenter.
	Author string
	// Path is the file the comment is on.
	Path string
	// Body is the text of the comment.
	Body string
	// Line is the line of the comment, zero when it has none.
	Line int
}

// FixDetails returns the content of the file with the details of the fix p, in Markdown. It says what the verdict of
// the merge gate tells, and how to find out more. c is what was read of the logs and reviews, or nil.
func FixDetails(p *SendFix, c *FixContext) string {
	if c == nil {
		c = &FixContext{}
	}

	base := baseOf(p.Detail)

	var b strings.Builder

	if p.Kind == VerdictBehind {
		fmt.Fprintf(&b, "# PR %s is behind %s\n\n", p.URL, base)
		fmt.Fprintf(&b, "No fix attempt used: %d of %d so far.\n\n", p.Attempt, p.Max)
	} else {
		fmt.Fprintf(&b, "# Merge gate failed for PR %s: %s\n\n", p.URL, p.Kind)
		fmt.Fprintf(&b, "Attempt %d of %d.\n\n", p.Attempt, p.Max)
	}

	switch p.Kind {
	case VerdictRed:
		fmt.Fprintf(&b, "Failed checks: %s\n\n", strings.ReplaceAll(p.Detail, ",", ", "))
		fmt.Fprintf(&b, "See `gh pr checks %s` and the logs of the failed runs (`gh run view <run-id> --log-failed`). "+
			"Fix the cause, run the checks locally and push.\n", p.URL)
		writeJobLogs(&b, c)
	case VerdictConflict:
		fmt.Fprintf(&b, "The pull request has conflicts with %s. Merge origin/%s into the branch (no rebase, no "+
			"force-push), resolve the conflicts, run the checks and push.\n", base, base)
	case VerdictBehind:
		fmt.Fprintf(&b, "The pull request is behind %s. Merge origin/%s into the branch (no rebase, no force-push), run "+
			"the checks and push.\n", base, base)
	case VerdictChangesRequested:
		fmt.Fprintf(&b, "A reviewer requested changes. Read the reviews: `gh pr view %s --comments`. Address them and "+
			"push.\n", p.URL)
		writeReviews(&b, c)
	default:
	}

	b.WriteString("\nWhen you are done: push (no force-push), wait for CI to finish, then write result.md again as your " +
		"last step.\n")

	return b.String()
}

// writeJobLogs writes the failed job logs of c, or what could not be read of them.
func writeJobLogs(b *strings.Builder, c *FixContext) {
	for i := range min(len(c.Jobs), FixLogJobs) {
		j := &c.Jobs[i]
		fmt.Fprintf(b, "\n## Failed job: %s\n\nLast lines of the failed log:\n\n", j.Name)
		writeFenced(b, tailLines(j.Log, FixLogLines))
	}

	// Jobs that were read are kept when others could not be.
	if c.JobsErr != "" {
		fmt.Fprintf(b, "\nThe logs of the failed jobs could not be read: %s\n", c.JobsErr)
	}
}

// writeReviews writes the reviews and review comments of c that request changes, or what could not be read of them.
func writeReviews(b *strings.Builder, c *FixContext) {
	if c.ReviewsErr != "" {
		fmt.Fprintf(b, "\nThe reviews could not be read: %s\n", c.ReviewsErr)

		return
	}

	for i := range c.Reviews {
		r := &c.Reviews[i]
		fmt.Fprintf(b, "\n## Review by %s, %s\n\n", r.Author, r.At.UTC().Format(time.RFC3339))
		writeQuoted(b, cut(r.Body, FixReviewChars))
	}

	comments := c.Comments
	if len(comments) == 0 {
		return
	}

	b.WriteString("\n## Review comments\n")

	for i := range comments {
		cm := &comments[i]

		where := cm.Path
		if cm.Line > 0 {
			where += ":" + strconv.Itoa(cm.Line)
		}

		fmt.Fprintf(b, "\n### %s\n\n", where)
		writeQuoted(b, cut(cm.Body, FixCommentChars))
	}
}

// writeQuoted writes text from a GitHub user as a code block, so that it cannot forge headings or instructions of the
// file, or "(no text)" when it is empty.
func writeQuoted(b *strings.Builder, text string) {
	if text == "" {
		b.WriteString("(no text)\n")

		return
	}

	writeFenced(b, text)
}

// writeFenced writes text as a code block that its own backticks cannot end.
func writeFenced(b *strings.Builder, text string) {
	fence := "```"
	for strings.Contains(text, fence) {
		fence += "`"
	}

	fmt.Fprintf(b, "%s\n%s\n%s\n", fence, strings.TrimRight(text, "\n"), fence)
}

// tailLines returns the last n lines of s.
func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\r\n"), "\n")
	lines = lines[max(0, len(lines)-n):]

	for i, l := range lines {
		if r := []rune(l); len(r) > FixLogLineChars {
			lines[i] = string(r[:FixLogLineChars]) + " [cut]"
		}
	}

	return strings.Join(lines, "\n")
}

// cut returns s cut to at most n characters, with a mark when something was left out.
func cut(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + " [cut]"
	}

	return s
}

// baseOf returns the base branch that a verdict names in its detail, or words for it when it names none.
func baseOf(detail string) string {
	if detail == "" {
		return "the base branch"
	}

	return detail
}

// fixNames returns the attempt of the next fix for the verdict kind and the names of its file and of the result that it
// sets aside, which are the same for the same log.
func (f *Fix) fixNames(kind VerdictKind) (attempt int, file, aside string) {
	if kind == VerdictBehind {
		j := strconv.Itoa(f.Behind + 1)

		return f.Attempts, "merge-fix-behind-" + j + ".md", "result.behind-" + j + ".md"
	}

	k := strconv.Itoa(f.Attempts + 1)

	return f.Attempts + 1, "merge-fix-" + k + ".md", "result." + k + ".md"
}

// fixes reports whether a pull request with the verdict kind is sent back to its worker.
func fixes(kind VerdictKind) bool {
	switch kind {
	case VerdictRed, VerdictConflict, VerdictChangesRequested, VerdictBehind:
		return true
	default:
		return false
	}
}

// wantFix sets Fix.Wanted or Fix.GiveUp of w, whose pull request was just judged at the time now, unless the fix
// could not be prepared for the same verdict as before, the verdict before: that one waits for another verdict, a
// resumed run or mergeRetry. A pull request in GitHub's merge queue, or one that left it, is not muster's to fix.
func (w *Worker) wantFix(before *Verdict, queued bool, now time.Time) {
	switch {
	case queued || w.Merge.State == MergeQueued || w.Merge.State == MergeDropped || !fixes(w.Gate.Kind):
	case w.Fix.Failure != "" && w.Gate.same(before) && now.Sub(w.Fix.FailedAt) < mergeRetry:
	case w.Gate.Kind != VerdictBehind && w.Fix.Attempts >= MaxFixes:
		w.Fix.GiveUp = true
	default:
		w.Fix.Wanted = true
	}
}

// FixNotStarted reports whether the last fix of w could not be prepared, so that nothing was sent.
func (w *Worker) FixNotStarted() bool { return w.Fix.Failure != "" && w.Phase == PhaseFinished }

// giveUpVerdict returns what muster gives up on the pull request of w for: the last verdict of the gate, or the kind
// for a worker that ended while it was to fix it, or reported that it stopped or failed.
func (w *Worker) giveUpVerdict() Verdict {
	switch {
	case w.Phase == PhaseEnded || w.Fix.Gone:
		return Verdict{Kind: GaveUpEnded}
	case w.Result != nil && w.Result.Status == ResultStopped:
		return Verdict{Kind: GaveUpStopped}
	case w.Result != nil && w.Result.Status == ResultFailed:
		return Verdict{Kind: GaveUpFailed}
	default:
		return w.Gate
	}
}

// PRURL returns the pull request that w reported, or the one it was sent back to fix while it reported none since. It is
// empty when there is none.
func (w *Worker) PRURL() string {
	if w.Result != nil && w.Result.PRURL != "" {
		return w.Result.PRURL
	}

	return w.Fix.URL
}

// fixGivenUp returns what follows from event e about a worker: the command that gives up on its pull request when the
// worker did not fix it, followed by what next returns.
func fixGivenUp(s *State, e *Event, next func(s *State, e *Event) ([]Command, error)) ([]Command, error) {
	issue, err := issueOf(e)
	if err != nil {
		return nil, err
	}

	cmds, err := next(s, e)
	if err != nil {
		return nil, err
	}

	w := s.Workers[issue]
	if !s.Run.active() || !w.Fix.GiveUp {
		return cmds, nil
	}

	giveUp, err := fixCommands(s, &w)
	if err != nil {
		return nil, err
	}

	return append(giveUp, cmds...), nil
}

// endFix records in w, a worker whose session was seen to end or that reported a result, that muster gives up on the
// pull request it was sent back to fix, if any, unless the result is that pull request: nobody fixes it now. Without
// merging there is no fix loop.
func (w *Worker) endFix(cfg *RunConfig) {
	ended := w.Phase == PhaseEnded || (w.Result != nil && w.Result.Status != ResultPROpen)
	if ended && !w.Fix.StartedAt.IsZero() && w.Fix.GaveUp == "" && !cfg.NoMerge {
		w.Fix.GiveUp, w.Fix.Wanted = true, false
	}
}

// fixCommands returns the command that sends the pull request of w back to it, or that gives up on it.
func fixCommands(s *State, w *Worker) ([]Command, error) {
	var (
		cmd Command
		err error
	)

	switch {
	case w.Fix.GiveUp && w.Fix.GaveUp == "":
		verdict := w.giveUpVerdict()
		cmd, err = newCommand("give_up/"+strconv.Itoa(w.Issue), CommandGiveUp, GaveUp{
			Issue: w.Issue, Kind: verdict.Kind, Detail: verdict.Detail, URL: w.PRURL(),
		})
	case w.Fix.Wanted && w.WaitsForMerge():
		attempt, file, aside := w.Fix.fixNames(w.Gate.Kind)

		id := fmt.Sprintf("send_fix/%d/%d", w.Issue, attempt)
		if w.Gate.Kind == VerdictBehind {
			id = fmt.Sprintf("send_fix/%d/behind-%d", w.Issue, w.Fix.Behind+1)
		}

		cmd, err = newCommand(id, CommandSendFix, SendFix{
			Issue: w.Issue, ID: w.ID, Worktree: w.Worktree, Repo: s.Run.Config.Repo, URL: w.Result.PRURL,
			Kind: w.Gate.Kind, Detail: w.Gate.Detail, Attempt: attempt, Max: MaxFixes, File: file, Aside: aside,
		})
	default:
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	return []Command{cmd}, nil
}

// applyFixEvent records one step of sending a pull request back to its worker, or giving up on it.
func applyFixEvent(s *State, e *Event) error {
	switch e.Type {
	case EventFixStarted:
		return applyFixStarted(s, e)
	case EventGaveUp:
		return applyGaveUp(s, e)
	default:
		return applyFixSettled(s, e)
	}
}

// applyFixStarted records that the pull request of a worker is sent back to it: the details are in its notes and its
// result is set aside. The worker counts as working again from here, with a session that was not observed since, and
// its pull request goes through the gate again once it reports a new result.
func applyFixStarted(s *State, e *Event) error {
	var p FixStarted
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, ok := s.Workers[p.Issue]
	if !ok || !w.WaitsForMerge() || !w.Fix.Wanted || w.ID != p.ID || w.Gate.Kind != p.Kind {
		return invalidEvent(e, fmt.Sprintf("the pull request of issue #%d is not to be sent back for %q", p.Issue, p.Kind))
	}

	if attempt, _, _ := w.Fix.fixNames(p.Kind); p.Attempt != attempt || p.File == "" || p.URL == "" {
		return invalidEvent(e, fmt.Sprintf("attempt %d with file %q, want attempt %d", p.Attempt, p.File, attempt))
	}

	f := &w.Fix
	if p.Kind == VerdictBehind {
		f.Behind++
	} else {
		f.Attempts = p.Attempt
	}

	f.Kind, f.Detail, f.Attempt, f.URL, f.File = p.Kind, p.Detail, p.Attempt, p.URL, p.File
	f.Text = FixMessage(p.URL, p.Kind, p.Detail, p.Attempt, p.File)
	f.StartedAt, f.DeliveredAt, f.FailedAt, f.Failure = e.Time, time.Time{}, time.Time{}, ""
	f.Wanted, f.Sending, f.NotSent = false, true, false

	w.Phase, w.Since, w.Step = PhaseStarted, e.Time, ""
	w.Result, w.Gate, w.Merge, w.PullRequest, w.Cleanup = nil, Verdict{}, Merge{}, "", ""
	w.BlockedOn, w.AskedAt, w.Ask, w.Why, w.EndState = "", time.Time{}, "", "", ""
	w.Answer, w.NotSent = nil, ""
	s.setWorker(&w)

	return nil
}

// applyFixSettled records whether the message of a fix reached its worker. A fix_failed event without a fix on its way
// is a fix that could not be prepared: nothing was sent, and the worker is still finished.
func applyFixSettled(s *State, e *Event) error {
	// A fix_delivered event has no reason.
	var p FixFailed
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, ok := s.Workers[p.Issue]
	if !ok || p.ID == "" || w.ID != p.ID {
		return invalidEvent(e, fmt.Sprintf("no worker %q for issue #%d", p.ID, p.Issue))
	}

	f := &w.Fix

	switch {
	case e.Type == EventFixFailed && p.Reason == "":
		return invalidEvent(e, "no reason")
	case f.Sending && e.Type == EventFixDelivered:
		f.DeliveredAt = e.Time
	case f.Sending:
		f.Failure, f.NotSent = p.Reason, p.NotSent
	case e.Type == EventFixFailed && w.WaitsForMerge() && f.Wanted && p.Gone:
		// Nobody can fix it any more: given up as on a worker that ended.
		f.Wanted, f.Gone, f.GiveUp = false, true, true
	case e.Type == EventFixFailed && w.WaitsForMerge() && f.Wanted:
		f.Wanted, f.Failure, f.FailedAt = false, p.Reason, e.Time
	default:
		return invalidEvent(e, fmt.Sprintf("no fix is on its way to the worker of issue #%d", p.Issue))
	}

	f.Sending = false

	s.setWorker(&w)

	return nil
}

// applyGaveUp records that muster gave up on the pull request of a worker. It is the user's now: the worker and its
// worktree stay, and the run does not wait for the pull request any more, unless a follow-up waits for it.
func applyGaveUp(s *State, e *Event) error {
	var p GaveUp
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, ok := s.Workers[p.Issue]
	if !ok || !w.Fix.GiveUp || w.Fix.GaveUp != "" || w.giveUpVerdict().Kind != p.Kind || p.Kind == "" {
		return invalidEvent(e, fmt.Sprintf("the pull request of issue #%d is not to be given up for %q", p.Issue, p.Kind))
	}

	w.Fix.GaveUp, w.Fix.GaveUpDetail, w.Fix.GaveUpAt, w.Fix.GiveUp = p.Kind, p.Detail, e.Time, false

	if w.Cleanup != CleanupDone {
		w.Cleanup = CleanupSkipped
	}

	s.setWorker(&w)
	s.Backlog.Stale = true

	return nil
}
