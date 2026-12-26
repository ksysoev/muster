package cmd

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// Widths at which the cells of the status table are cut.
const (
	titleWidth   = 40
	phaseWidth   = 50
	blockedWidth = 70
)

// mergedText is the merge state of a pull request that was merged, and the phase of its worker.
const mergedText = "merged"

// maxQueueBlocked is how many blocked issues, and how many held ones, the queue line names.
const maxQueueBlocked = 5

// statusRow is one worker of the status table.
type statusRow struct {
	// activeAt is when the worker last did something, zero when unknown.
	activeAt time.Time
	title    string
	session  string
	phase    string
	pr       string
	blocked  string
	issue    int
}

// statusTable is what the status table shows of a run: one row per worker and the queue.
type statusTable struct {
	// queue is the line about the issues of the backlog.
	queue string
	// triage is the line about the triage, empty when there was none.
	triage string
	// watching is the line about the wait for new work, empty when the run does not wait.
	watching string
	rows     []statusRow
}

// buildStatusTable derives the table from s, at the time now. It reads nothing but s, so that the process that runs and
// "muster status" show the same. The commands it names are those of hints.
func buildStatusTable(s *core.State, now time.Time, hints core.Hints) statusTable {
	t := statusTable{queue: queueLine(s), triage: triageLine(s, now)}

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		w := s.Workers[issue]
		t.rows = append(t.rows, statusRow{
			issue: issue, title: workerTitle(s, &w), session: orDash(w.ID), phase: phaseText(&w), activeAt: w.ActiveAt,
			pr: prCell(&w, s), blocked: blockedText(&w, s, now.Location(), hints),
		})
	}

	if core.WaitsForWork(s) && !s.Run.Finished {
		t.watching = fmt.Sprintf("queue empty · watching for new issues (%d min left)", max(minutesLeft(s.Idle, now), 0))
	}

	return t
}

// workerTitle returns the title of the issue of w: the one that was recorded with the worker, else the backlog's.
func workerTitle(s *core.State, w *core.Worker) string {
	if w.Title != "" {
		return w.Title
	}

	if t, ok := s.Backlog.Tasks[w.Issue]; ok && t.Title != "" {
		return t.Title
	}

	return "?"
}

// orDash returns s, or "-" when it is empty.
func orDash(s string) string {
	if s == "" {
		return "-"
	}

	return s
}

// render writes the table to w as a markdown table with the queue line below it, where the activity of the workers is
// told relative to now. Every cell is cleaned: much of the text comes from GitHub and from the workers.
func (t *statusTable) render(w io.Writer, now time.Time) {
	_, _ = fmt.Fprintln(w, "| # | Issue | Session | Phase | Last activity | PR / CI | Blocked on |")
	_, _ = fmt.Fprintln(w, "|---|---|---|---|---|---|---|")

	for i := range t.rows {
		r := &t.rows[i]
		_, _ = fmt.Fprintf(w, "| %d | %s | %s | %s | %s | %s | %s |\n", r.issue, cell(r.title, titleWidth), cell(r.session, 20),
			cell(r.phase, phaseWidth), activityText(r.activeAt, now), cell(r.pr, 60), cell(r.blocked, blockedWidth))
	}

	if len(t.rows) == 0 {
		_, _ = fmt.Fprintln(w, "(no workers yet)")
	}

	_, _ = fmt.Fprintln(w, cleanText(t.queue))

	if t.triage != "" {
		_, _ = fmt.Fprintln(w, cleanText(t.triage))
	}

	if t.watching != "" {
		_, _ = fmt.Fprintln(w, t.watching)
	}
}

// signature returns what of the table counts as a change: everything but the time of the last activity and the minutes
// left of a wait.
func (t *statusTable) signature() string {
	var b strings.Builder

	for i := range t.rows {
		r := &t.rows[i]
		_, _ = fmt.Fprintf(&b, "%d|%s|%s|%s|%s|%s\n", r.issue, r.title, r.session, r.phase, r.pr, r.blocked)
	}

	b.WriteString(t.queue + "\n" + t.triage)

	if t.watching != "" {
		b.WriteString("\nwatching")
	}

	return b.String()
}

// cell cleans s for a cell of a markdown table and cuts it to max characters.
func cell(s string, width int) string {
	s = strings.ReplaceAll(cleanText(s), "|", `\|`)

	if r := []rune(s); len(r) > width {
		return string(r[:width-1]) + "…"
	}

	return s
}

// activityText says when a worker last did something, as "15:04 (3m ago)" in the time zone of now, or "-" when that is
// not known.
func activityText(at, now time.Time) string {
	if at.IsZero() {
		return "-"
	}

	return fmt.Sprintf("%s (%s ago)", at.In(now.Location()).Format("15:04"), ageText(now.Sub(at)))
}

// phaseText says where the worker w is in its work.
func phaseText(w *core.Worker) string {
	if w.PullRequest == core.PullRequestMerged || w.Merge.State == core.MergeDone {
		return mergedText
	}

	switch w.Phase {
	case core.PhaseStarting:
		return "starting"
	case core.PhaseStartFailed:
		return "not started: " + w.Reason
	case core.PhaseEnded:
		return "ended (" + string(w.EndState) + ")"
	case core.PhaseFinished:
		switch w.Result.Status {
		case core.ResultPROpen:
			return "PR open"
		default:
			return string(w.Result.Status) + ": " + w.Result.Reason
		}
	default:
		if w.Step != "" {
			return w.Step
		}

		return "agent: " + string(w.Phase)
	}
}

// prCell tells the pull request of w with its CI and what muster does with it, such as "#23 red · sent back 1/2".
func prCell(w *core.Worker, s *core.State) string {
	pr, ci, merge := prParts(w, s)
	if pr == "-" {
		return "-"
	}

	parts := []string{pr}
	if ci != "-" && merge != mergedText {
		parts[0] += " " + ci
	}

	if merge != "-" {
		parts = append(parts, merge)
	}

	return strings.Join(parts, " · ")
}

// prParts returns the pull request of w, its CI and its merge state, each "-" when there is none.
func prParts(w *core.Worker, s *core.State) (pr, ci, merge string) {
	switch {
	case w.Result != nil && w.Result.Status == core.ResultPROpen:
		return prName(w.Result.PRURL), ciText(w), mergeText(w, &s.Run.Config)
	case w.Result == nil && w.Fix.URL != "":
		// The pull request is with its worker for a fix, which cleared what was known of it.
		return prName(w.Fix.URL), ciText(w), mergeText(w, &s.Run.Config)
	default:
		return "-", "-", "-"
	}
}

// prName returns "#n" for the pull request at url, or the whole URL when it does not end in a number.
func prName(url string) string {
	last := url[strings.LastIndex(url, "/")+1:]
	if _, err := strconv.Atoi(last); err != nil {
		return url
	}

	return "#" + last
}

// ciText says what the checks of the pull request of w are, from the merge gate when it looked and else as the worker
// reported them.
func ciText(w *core.Worker) string {
	switch {
	case w.Gate.Kind == core.VerdictPass:
		return "green"
	case w.Gate.Kind == core.VerdictRed:
		return "red"
	case w.Gate.Kind == core.VerdictPending && (w.Gate.Wait == core.WaitChecks || w.Gate.Wait == core.WaitApproval):
		return "pending"
	case w.Result != nil && w.Result.CI != "":
		return w.Result.CI
	case w.Result == nil && w.Fix.Kind == core.VerdictRed:
		return "red"
	default:
		return "-"
	}
}

// mergeText says what is the matter with the merge of the pull request of w.
func mergeText(w *core.Worker, cfg *core.RunConfig) string {
	switch {
	case w.PullRequest == core.PullRequestMerged || w.Merge.State == core.MergeDone:
		return mergedText
	case w.Fix.GaveUp != "":
		return "gave up (" + string(w.Fix.GaveUp) + ")"
	case w.PullRequest == core.PullRequestClosed:
		return "closed"
	case w.PullRequest == core.PullRequestNone:
		return "not the worker's"
	case w.Active() && !w.Fix.StartedAt.IsZero():
		if w.Fix.Kind == core.VerdictBehind {
			return "sent back (behind)"
		}

		return fmt.Sprintf("sent back %d/%d", w.Fix.Attempt, core.MaxFixes)
	case w.Merge.State == core.MergeQueued:
		return "queued"
	case w.Merge.State == core.MergeDropped:
		return "dropped from the merge queue"
	case w.Merge.State == core.MergeFailed:
		return "merge failed"
	case w.Gate.Kind == core.VerdictDraft:
		return "held: draft"
	case w.Gate.Kind == core.VerdictUnknown:
		return "gate unknown"
	}

	return gateMergeText(w, cfg)
}

// gateMergeText says what the merge gate found about the pull request of w, as far as it says what happens next.
func gateMergeText(w *core.Worker, cfg *core.RunConfig) string {
	switch w.Gate.Kind {
	case core.VerdictPending:
		switch w.Gate.Wait {
		case core.WaitChecks:
			return "waiting for CI"
		case core.WaitReview:
			return "waiting for review"
		case core.WaitMergeable:
			return "waiting for GitHub"
		case core.WaitApproval:
			return "waiting for approval"
		case core.WaitBlocked:
			return "blocked by GitHub"
		}
	case core.VerdictPass:
		if cfg.NoMerge {
			return "passed, left to you"
		}

		return "merging"
	case core.VerdictRed, core.VerdictConflict, core.VerdictBehind, core.VerdictChangesRequested:
		return string(w.Gate.Kind)
	default:
	}

	if cfg.NoMerge {
		return leftToYou
	}

	return "waiting"
}

// blockedText says what the worker w waits for, or "-" when it waits for nothing.
func blockedText(w *core.Worker, s *core.State, loc *time.Location, hints core.Hints) string {
	attach := hints.Attach(w.ID, w.Worktree)

	switch w.Phase {
	case core.PhaseFinished:
		if w.Result.Status != core.ResultPROpen {
			return "see result.md" + notesIn(w)
		}

		return "-"
	case core.PhaseEnded:
		return "ended (" + string(w.EndState) + ") with no result: " + attach
	case core.PhaseBlocked:
		return blockedOn(w, s, attach)
	case core.PhaseIdle:
		return idleText(w, s, loc, attach)
	default:
		return answeredText(w, loc)
	}
}

// notesIn says where the notes of w are, as " (notes: dir)", or is empty when they are not known.
func notesIn(w *core.Worker) string {
	if w.NotesDir == "" {
		return ""
	}

	return " (notes: " + w.NotesDir + ")"
}

// blockedOn says what the blocked worker w waits for, where attach is the command that opens its session.
func blockedOn(w *core.Worker, s *core.State, attach string) string {
	for i := range s.Attention {
		if a := &s.Attention[i]; a.Issue == w.Issue && a.Kind == core.AttentionStillBlocked {
			return "still blocked after your answer: " + attach
		}
	}

	switch w.BlockedOn {
	case core.BlockedOnPermission:
		return "permission prompt: " + attach
	case core.BlockedOnQuestion:
		if w.Answer.Undelivered() {
			return "question: your answer may not have arrived: " + attach
		}

		return "question: answer it with muster answer " + strconv.Itoa(w.Issue)
	default:
		return "needs you: " + attach
	}
}

// idleText says what is the matter with the idle worker w, where attach is the command that opens its session.
func idleText(w *core.Worker, s *core.State, loc *time.Location, attach string) string {
	for i := range s.Attention {
		a := &s.Attention[i]
		if a.Issue != w.Issue {
			continue
		}

		switch a.Kind {
		case core.AttentionStalled:
			return "stalled: idle with no result"
		case core.AttentionNoResult:
			return "done without result.md, PR open: " + attach
		case core.AttentionFixUndelivered:
			return "fix may not have arrived: " + attach
		default:
		}
	}

	return answeredText(w, loc)
}

// answeredText says that the user answered the worker w, when that was the last thing that happened to it.
func answeredText(w *core.Worker, loc *time.Location) string {
	if w.Answer == nil || w.Answer.DeliveredAt.IsZero() {
		return "-"
	}

	return "answered by you " + w.Answer.DeliveredAt.In(loc).Format("15:04")
}

// queueLine tells what the backlog of s holds: the issues that are ready, blocked, wait for a merge, need triage or
// review, and how many appeared during the run. Follow-ups that wait for their source are named only when there are some.
func queueLine(s *core.State) string {
	if !s.Backlog.Observed {
		return "queue: not read yet"
	}

	rules := core.DefaultRules()

	var ready, triage, review int

	var blocked, held, waiting []string

	sources := heldSources(s)
	queue := core.BuildQueue(&s.Backlog, &rules)

	for i := range queue {
		item := &queue[i]
		_, taken := s.Workers[item.Number]
		source, holds := sources[item.Number]

		switch {
		case item.Status == core.StatusHasPR:
			waiting = append(waiting, issueRef(item.Number))
		case taken:
		case holds:
			held = append(held, issueRef(item.Number)+" ← "+issueRef(source))
		case item.Status == core.StatusReady:
			ready++
		case item.Status == core.StatusBlocked:
			blocked = append(blocked, issueRef(item.Number)+" ← "+strings.Join(item.Blockers, ", "))
		case item.Status == core.StatusNeedsTriage:
			triage++
		case item.Status == core.StatusNeedsReview:
			review++
		default:
		}
	}

	heldPart := ""
	if len(held) > 0 {
		heldPart = fmt.Sprintf(" · %d held%s", len(held), listText(held, maxQueueBlocked))
	}

	return fmt.Sprintf("queue: %d ready · %d blocked%s%s · %d waiting for merge%s · %d needs triage · %d needs review · %d added this run",
		ready, len(blocked), listText(blocked, maxQueueBlocked), heldPart, len(waiting), listText(waiting, len(waiting)), triage, review,
		len(s.Added))
}

// heldSources returns the source of each follow-up that waits for it, by the number of the follow-up.
func heldSources(s *core.State) map[int]int {
	sources := make(map[int]int)
	for _, h := range core.HeldFollowUps(s) {
		sources[h.Issue] = h.Source
	}

	return sources
}

// listText returns at most limit of items in parentheses after a space, with "…" when more were left out, or "" when
// there are none.
func listText(items []string, limit int) string {
	if len(items) == 0 {
		return ""
	}

	text := strings.Join(items[:min(limit, len(items))], ", ")
	if len(items) > limit {
		text += ", …"
	}

	return " (" + text + ")"
}
