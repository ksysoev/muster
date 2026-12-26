package cmd

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// finalReport is what a run that stops, or is stopped, tells the user.
type finalReport struct {
	now time.Time
	s   *core.State
	// hints are the commands the report tells the user to type.
	hints core.Hints
	// jobNotes returns where the notes of a worker that is not removed are, while it has no kept notes, or
	// "" when its worktree name is invalid.
	jobNotes func(w *core.Worker) string
	// jobsDir is the directory that holds the job directories of all workers, see workerAgent.
	jobsDir string
}

// print writes the report to w. Sections that have nothing to say are left out.
func (r *finalReport) print(w io.Writer) {
	s := r.s

	_, _ = fmt.Fprintf(w, "Final report for %s, %s: %s\n\n", cleanText(s.Run.Config.Repo), scopeText(currentMilestone(s)), r.status())

	r.issues(w)

	var merged, gaveUp, held []string

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		w := s.Workers[issue]
		pr := w.PRURL()

		switch {
		case w.PullRequest == core.PullRequestMerged || w.Merge.State == core.MergeDone:
			merged = append(merged, issueRef(issue)+" "+pr)
		case w.Fix.GaveUp != "":
			gaveUp = append(gaveUp, fmt.Sprintf("%s %s: %s", issueRef(issue), pr, gaveUpText(&w)))
		case w.Gate.Kind == core.VerdictDraft && w.PullRequest != core.PullRequestClosed:
			held = append(held, issueRef(issue)+" "+pr)
		}
	}

	section(w, "Triaged", r.triaged())
	section(w, "Merged", merged)
	section(w, "Given up on", gaveUp)
	section(w, "Held (draft)", held)
	section(w, "Still waiting", r.waiting())
	section(w, "Waiting for you", r.attention())
	section(w, "Failed or stopped", r.failed())
	section(w, "Left in place after the notes could not be kept", r.notesFailed())
	section(w, "Worktrees left on purpose", r.worktrees())
	section(w, "Watching for new issues", r.watched())
}

// section writes the title and the lines, if there are any, each indented, with a blank line after.
func section(w io.Writer, title string, lines []string) {
	if len(lines) == 0 {
		return
	}

	_, _ = fmt.Fprintf(w, "%s:\n", title)

	for _, line := range lines {
		_, _ = fmt.Fprintf(w, "  %s\n", cleanText(line))
	}

	_, _ = fmt.Fprintln(w)
}

// allOpenIssues is the scope of a run without a milestone.
const allOpenIssues = "all open issues"

// scopeText says what a run with the given milestone works on.
func scopeText(milestone string) string {
	if milestone == "" {
		return allOpenIssues
	}

	return fmt.Sprintf("milestone %q", cleanText(milestone))
}

// status says how the run stands: why it finished, or that it did not.
func (r *finalReport) status() string {
	run := &r.s.Run
	if !run.Finished {
		return "not finished"
	}

	switch run.FinishReason {
	case core.ReasonInterrupted:
		return "interrupted, workers that still run keep going and the same command resumes the run"
	case "":
		return "finished"
	default:
		return "finished (" + run.FinishReason + waitedText(r.s) + ")"
	}
}

// issues writes the table of the issues: one row for every worker and for every issue of the queue that is left.
func (r *finalReport) issues(w io.Writer) {
	s := r.s

	_, _ = fmt.Fprintln(w, "| # | Issue | PR or reason | CI | Merge state |")
	_, _ = fmt.Fprintln(w, "|---|---|---|---|---|")

	rows := 0

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		wk := s.Workers[issue]
		pr, ci, merge := prParts(&wk, s)

		if pr == "-" {
			pr = phaseText(&wk)
			if wk.Result != nil {
				pr = string(wk.Result.Status) + ": " + wk.Result.Reason
			}
		}

		_, _ = fmt.Fprintf(w, "| %s | %s | %s | %s | %s |\n", issueRef(issue), cell(workerTitle(s, &wk), titleWidth), cell(pr, phaseWidth),
			cell(ci, 20), cell(merge, 40))
		rows++
	}

	left := core.Left(s)
	sources := heldSources(s)

	for i := range left {
		item := &left[i]
		if _, ok := s.Workers[item.Number]; ok {
			continue
		}

		reason := leftReason(item)
		if source, held := sources[item.Number]; held {
			reason = heldText(source)
		}

		_, _ = fmt.Fprintf(w, "| %s | %s | %s | - | - |\n",
			issueRef(item.Number), cell(item.Title, titleWidth), cell(reason, phaseWidth))
		rows++
	}

	if rows == 0 {
		_, _ = fmt.Fprintln(w, "(no issues)")
	}

	_, _ = fmt.Fprintln(w)
}

// leftReason says why the issue of item was not started.
func leftReason(item *core.QueueItem) string {
	switch item.Status {
	case core.StatusReady:
		return "not started"
	case core.StatusBlocked:
		return "blocked by " + strings.Join(item.Blockers, ", ")
	default:
		return string(item.Status)
	}
}

// waiting returns what the run still waits for: the pull requests that are neither merged nor closed, and the issues
// that wait for merges, for their source, or for a usage limit to reset.
func (r *finalReport) waiting() []string {
	s := r.s

	var lines []string

	for _, pr := range core.WaitingPRs(s) {
		who := "for muster to merge it"
		if pr.ByUser {
			who = "for you to merge or close it"
		}

		lines = append(lines, fmt.Sprintf("%s %s waits %s", issueRef(pr.Issue), pr.PullRequest, who))
	}

	for _, h := range core.HeldFollowUps(s) {
		lines = append(lines, issueRef(h.Issue)+" "+heldText(h.Source))
	}

	if issues := core.WaitingForLimit(s); len(issues) > 0 {
		lines = append(lines, issueRefs(issues)+": triage waits for "+limitText(s.Triage.Limit, r.now))
	}

	left := core.Left(s)

	for i := range left {
		item := &left[i]
		if _, ok := s.Workers[item.Number]; ok || item.Status != core.StatusBlocked {
			continue
		}

		lines = append(lines, fmt.Sprintf("%s waits for %s", issueRef(item.Number), strings.Join(item.Blockers, ", ")))
	}

	return lines
}

// attention returns what needs the user.
func (r *finalReport) attention() []string {
	lines := make([]string, 0, len(r.s.Attention))

	for i := range r.s.Attention {
		lines = append(lines, attentionText(&r.s.Attention[i], r.s, r.hints))
	}

	return lines
}

// failed returns the workers that did not report a pull request, with how to look at them and where their notes are.
func (r *finalReport) failed() []string {
	s := r.s

	var lines []string

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		w := s.Workers[issue]
		ref := issueRef(issue)
		attach := r.hints.Attach(w.ID, w.Worktree)

		switch {
		case w.Phase == core.PhaseStartFailed:
			lines = append(lines, fmt.Sprintf("%s not started: %s", ref, w.Reason))
		case w.Phase == core.PhaseEnded:
			lines = append(lines, fmt.Sprintf("%s ended (%s) with no result: %s; notes: %s", ref, w.EndState, attach, r.notesAt(&w)))
		case w.Phase == core.PhaseFinished && w.Result.Status != core.ResultPROpen:
			lines = append(lines, fmt.Sprintf("%s %s: %s — %s; notes: %s", ref, w.Result.Status, w.Result.Reason, attach, r.notesAt(&w)))
		}
	}

	return lines
}

// notesAt says where the notes of w are: the place they were kept in, or the directory of its job while it exists. For
// a worker with an invalid worktree name it says so, and names no path made from that name.
func (r *finalReport) notesAt(w *core.Worker) string {
	if w.NotesDir != "" {
		return w.NotesDir
	}

	if notes := r.jobNotes(w); notes != "" {
		return notes
	}

	return invalidWorktree(w) + ", left in its job directory under " + r.jobsDir
}

// invalidWorktree says that the worktree name of w is invalid.
func invalidWorktree(w *core.Worker) string {
	return fmt.Sprintf("invalid worktree name %q", w.Worktree)
}

// worktreeAt returns where the worktree of w is, as hints names it, or says that its name is invalid when they name no
// place for it.
func worktreeAt(w *core.Worker, hints core.Hints) string {
	if at := hints.Worktree(w.Worktree); at != "" {
		return at
	}

	return invalidWorktree(w)
}

// notesFailed returns the workers that were left in place because their notes could not be kept.
func (r *finalReport) notesFailed() []string {
	s := r.s

	var lines []string

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		if w := s.Workers[issue]; w.NotesFailed != "" && w.Cleanup != core.CleanupDone {
			lines = append(lines, fmt.Sprintf("%s worker %s: %s", issueRef(issue), w.ID, r.notesLeft(&w)))
		}
	}

	return lines
}

// notesLeft says why the notes of w could not be kept and where they still are. For a worker with an invalid worktree
// name it says so, once, as that is mostly the reason too.
func (r *finalReport) notesLeft(w *core.Worker) string {
	if w.NotesDir != "" || r.jobNotes(w) != "" {
		return w.NotesFailed + "; its notes are still in " + r.notesAt(w)
	}

	why := w.NotesFailed
	if invalid := invalidWorktree(w); !strings.Contains(why, invalid) {
		why += "; " + invalid
	}

	return why + "; its notes are left in its job directory under " + r.jobsDir
}

// worktrees returns the worktrees of workers that were not removed, with why.
func (r *finalReport) worktrees() []string {
	s := r.s

	var lines []string

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		w := s.Workers[issue]
		if w.Cleanup == core.CleanupDone || w.Active() {
			continue
		}

		// The agent has a place for any name, so an empty one tells of no worktree.
		if w.Worktree == "" && r.hints.Worktree("") != "" {
			continue
		}

		// Its cleanup was cut short, and the next run goes on with it. A worker that muster gave up on, or that left its
		// pull request unfixed in a run that does not merge, is never cleaned up.
		merged := w.PullRequest == core.PullRequestMerged || w.Merge.State == core.MergeDone
		if merged && w.NotesFailed == "" && w.Fix.GaveUp == "" && w.Cleanup != "" {
			continue
		}

		lines = append(lines, fmt.Sprintf("%s %s: %s", issueRef(issue), worktreeAt(&w, r.hints), worktreeReason(&w)))
	}

	return lines
}

// worktreeReason says why the worktree of w is still there.
func worktreeReason(w *core.Worker) string {
	switch {
	case w.Phase == core.PhaseStartFailed && w.StartFailure == core.StartFailedWorktreeExists:
		return "left from an earlier run, muster leaves it alone"
	case w.Phase == core.PhaseStartFailed:
		return "the worker was not started"
	case w.NotesFailed != "":
		return "its notes could not be kept"
	case w.Fix.GaveUp != "" && w.PullRequest == core.PullRequestMerged:
		return "muster gave up on its pull request before it was merged, remove it when you no longer need it"
	case w.Fix.GaveUp != "":
		return "muster gave up on its pull request, it is yours now"
	case w.PullRequest == core.PullRequestMerged:
		return "the worker ended before its pull request was merged, remove it when you no longer need it"
	case w.Phase == core.PhaseFinished && w.Result.Status != core.ResultPROpen, w.Phase == core.PhaseEnded:
		return "the worker did not report a pull request, look at it before you remove it"
	case w.Cleanup == core.CleanupSkipped || w.Cleanup == core.CleanupFailed:
		return "the worker was left in place"
	case w.PullRequest == core.PullRequestClosed:
		return "its pull request was closed"
	default:
		return "its pull request is not merged yet"
	}
}

// watched says how long the run watched for new work and what started meanwhile, or returns nothing when it did not.
func (r *finalReport) watched() []string {
	s := r.s
	if s.Run.Config.IdleExit <= 0 {
		return nil
	}

	watched := core.Watched(s, r.now)
	if watched <= 0 && len(s.Watch.Started) == 0 {
		return nil
	}

	lines := []string{fmt.Sprintf("watched for %d min", int(watched.Round(time.Minute).Minutes()))}

	if len(s.Watch.Started) == 0 {
		return append(lines, "no new work came up")
	}

	return append(lines, "started meanwhile: "+issueRefs(s.Watch.Started))
}

// currentMilestone returns the title the run's milestone has on GitHub as of the last backlog read, which differs from
// the configured one after a rename, and else the configured title.
func currentMilestone(s *core.State) string {
	if s.Run.Config.Milestone != "" && s.Backlog.Observed && s.Backlog.Milestone != "" {
		return s.Backlog.Milestone
	}

	return s.Run.Config.Milestone
}
