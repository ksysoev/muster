package cmd

import (
	"fmt"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// attentionText says in one line what item is about and what the user can do, where s is the state it is open in. It
// is what muster run prints, what the notify command gets and what muster status lists. The commands it names are those
// of hints.
func attentionText(item *core.Attention, s *core.State, hints core.Hints) string {
	ref := issueRef(item.Issue)
	attach := hints.Attach(item.Worker, s.Workers[item.Issue].Worktree)

	// Nobody starts it, with a worker of this run on it already, whatever becomes of the label.
	notBefore := "; it is not started before"
	if _, ok := s.Workers[item.Issue]; ok {
		notBefore = ""
	}

	var what, action string

	switch item.Kind {
	case core.AttentionPermission:
		what, action = ref+" needs permission"+detail(item.Text)+within(item.Why), attach
	case core.AttentionQuestion:
		what, action = questionText(item, s, hints)
	case core.AttentionDialog:
		what, action = ref+" waits in a dialog"+detail(item.Text), attach
	case core.AttentionStillBlocked:
		what = fmt.Sprintf("%s still stuck on %q %s after your answer", ref, cleanText(item.Text), minutes(core.AnswerWait))
		action = attach
	case core.AttentionStalled:
		what, action = ref+" idle for "+minutes(core.StallAfter)+" with no result", attach
	case core.AttentionNoResult:
		what, action = ref+" idle without result.md while its pull request is open ("+item.Text+")", attach
	case core.AttentionNeedsTriage:
		what = ref + " needs triage" + detail(item.Text)
		action = "triage it, with /review-issues or by hand, and remove the label needs-triage" + notBefore
	case core.AttentionNeedsReview:
		what = ref + " needs review" + detail(item.Text) + within(item.Why)
		action = "review it, with /review-issues " + ref[1:] + " or by hand, and remove the label needs-review" + notBefore
	case core.AttentionNotClosed:
		what = ref + " is still open although its pull request was merged (" + item.Text + ")"
		action = "close it if it is done; what it blocks stays blocked until then"
	case core.AttentionMergeDropped:
		what = ref + ": GitHub took the pull request off its merge queue and did not merge it (" + item.Text + ")"
		action = "merge or close it yourself, muster does not ask again"
	case core.AttentionCINeedsUser:
		what = ref + ": the checks of its pull request wait for a person (" + item.Text + ")"
		action = "approve the workflow runs or run the checks again; muster does not re-run CI and merges once they pass"
	case core.AttentionUnreadable:
		what = "cannot read the workers' states for " + minutes(core.UnreadableAfter) + detail(item.Text)
		action = "check " + hints.InspectSessions()
	case core.AttentionGitHubUnreadable:
		what = "muster can't reach GitHub for " + minutes(core.UnreadableAfter) + detail(item.Text)
		action = "check gh auth status and gh api rate_limit"
	case core.AttentionFixUndelivered:
		what, action = fixText(item, s, hints)
	case core.AttentionGaveUp:
		what, action = gaveUpItemText(item, s, hints)
	default:
		what, action = ref+" needs you ("+string(item.Kind)+")", hints.Sessions()
	}

	return cleanText(what + " — " + action)
}

// questionText returns what attentionText says about item, of the kind core.AttentionQuestion, where s is the state it
// is open in, naming the commands of hints.
func questionText(item *core.Attention, s *core.State, hints core.Hints) (what, action string) {
	what = issueRef(item.Issue) + " asks" + detail(item.Text)
	w := s.Workers[item.Issue]
	attach := hints.Attach(item.Worker, w.Worktree)

	if w.Answer.Undelivered() {
		return what, attach + " and paste your answer, or " + hints.Remove(item.Worker, w.Worktree) +
			" to give the worker up. Your answer: " + w.Answer.Text
	}

	return what, answerCommand(item.Issue, s) + ", or " + attach
}

// gaveUpItemText returns what attentionText says about item, of the kind core.AttentionGaveUp, where s is the state it
// is open in, naming the commands of hints.
func gaveUpItemText(item *core.Attention, s *core.State, hints core.Hints) (what, action string) {
	w := s.Workers[item.Issue]
	what = issueRef(item.Issue) + ": muster gave up on its pull request " + item.Text + " (" + gaveUpText(&w) + ")"

	if w.Fix.GaveUp == core.GaveUpEnded {
		return what, "it is yours now, its worktree is kept: " + worktreeAt(&w, hints)
	}

	return what, "it is yours now, the worker is kept: " + hints.Attach(item.Worker, w.Worktree)
}

// fixText returns what attentionText says about item, of the kind core.AttentionFixUndelivered, where s is the state it
// is open in, naming the commands of hints.
func fixText(item *core.Attention, s *core.State, hints core.Hints) (what, action string) {
	ref := issueRef(item.Issue)
	w := s.Workers[item.Issue]
	attach := hints.Attach(item.Worker, w.Worktree)

	if w.FixNotStarted() {
		return ref + ": the fix of its pull request could not be prepared (" + item.Text + ")",
			"fix that, and muster tries again in 10 minutes, when the merge gate says something else or when the run is resumed"
	}

	return ref + ": the fix of its pull request may not have reached the worker (" + item.Text + ")",
		attach + " and paste: " + w.Fix.Text
}

// callName returns how the user is told of call: the agent's own command for CallAgents, as hints names it, and the
// name of the call for the others.
func callName(call string, hints core.Hints) string {
	if call == core.CallAgents {
		return hints.Sessions()
	}

	return call
}

// sendingText is attentionText for the question of a worker whose answer a process is sending right now.
func sendingText(item *core.Attention) string {
	return cleanText(issueRef(item.Issue) + " asks" + detail(item.Text) + " — your answer is being sent")
}

// answerCommand returns the command that answers the question of the worker of issue in the run of s. It names the
// repository, as a notification is read anywhere.
func answerCommand(issue int, s *core.State) string {
	milestone := ""
	if s.Run.Config.Milestone != "" {
		milestone = " --milestone " + shellQuote(s.Run.Config.Milestone)
	}

	return fmt.Sprintf(`muster answer %d --repo %s%s "<your answer>"`, issue, s.Run.Config.Repo, milestone)
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// detail returns s after a colon, or "" when s is empty.
func detail(s string) string {
	if s == "" {
		return ""
	}

	return ": " + s
}

// within returns s in parentheses after a space, or "" when s is empty.
func within(s string) string {
	if s == "" {
		return ""
	}

	return " (" + s + ")"
}

// minutes formats d, which is a whole number of minutes.
func minutes(d time.Duration) string { return fmt.Sprintf("%d minutes", int(d.Minutes())) }

// ageText formats how long ago something was, to the minute for the first day and to the hour after it.
func ageText(d time.Duration) string {
	const day = 24 * time.Hour

	d = max(d, 0)

	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < day:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd%dh", int(d/day), int(d%day/time.Hour))
	}
}
