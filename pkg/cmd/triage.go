package cmd

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/skills"
)

// maxReason is the most characters of the reason of a verdict that a line shows. The comment on the issue has all of it.
const maxReason = 200

// leftToYou says that muster does nothing more about something.
const leftToYou = "left to you"

// triagePorts are what the engine needs to triage. The zero value is for a run that does not.
type triagePorts struct {
	advisor core.Advisor
	tracker core.TriageTracker
	// skill is the name of the installed skill that a triage follows, empty for a file.
	skill string
}

// newTriage returns the ports for the triage of the run of cfg, whose checkout is settled, none when it does not triage.
// The built-in triage skill is written below stateHome when no other is chosen, and what a session reads goes to a
// directory in runDir, the run's own.
func newTriage(cfg *runConfig, tracker core.TriageTracker, stateHome, runDir string) (triagePorts, error) {
	if cfg.NoTriage {
		return triagePorts{}, nil
	}

	skill, err := preparedSkill(keyTriageSkill, cfg.TriageSkill, stateHome, skills.InstallTriage)
	if err != nil {
		return triagePorts{}, err
	}

	advisor, err := newAdvisor(cfg.Agent, cfg.Checkout, skill, filepath.Join(runDir, "triage"))
	if err != nil {
		return triagePorts{}, err
	}

	// A skill that is not installed is left to the other checks before a run, which report all that is missing together.
	if err := advisor.CheckSkill(); err != nil {
		return triagePorts{}, fmt.Errorf("nothing was started: invalid %s: %w", keyTriageSkill, err)
	}

	return triagePorts{advisor: advisor, tracker: tracker, skill: skill.Name}, nil
}

// triage prints the step of the triage that e records, where s is the state after e.
func (r *reporter) triage(e *core.Event, s *core.State) {
	// The payloads of these events have fields of the same names.
	var p struct {
		Limit    *core.UsageLimit     `json:"limit"`
		Outcome  core.VerdictOutcome  `json:"outcome"`
		Verdicts []core.TriageVerdict `json:"verdicts"`
		Issues   []int                `json:"issues"`
		Issue    int                  `json:"issue"`
	}

	if err := json.Unmarshal(e.Payload, &p); err != nil {
		slog.Warn("Event not shown", slog.String("type", string(e.Type)), slog.Any("error", err))

		return
	}

	switch e.Type {
	case core.EventTriageStarted:
		r.judging = p.Issues
		r.line("triaging %s", issueRefs(p.Issues))
	case core.EventTriageFinished:
		if l, limited := core.TriageLimited(s); limited && p.Limit != nil {
			r.stopped(s, &l, e.Time.In(r.clock().Location()))

			return
		}

		r.unjudged(s)
	case core.EventVerdictApplied:
		t := s.Triage.Issues[p.Issue]
		r.settled(p.Issue, p.Outcome, t.Verdict)
	default:
		t := s.Triage.Issues[p.Issue]

		next := "trying again"
		if t.Failures >= core.MaxApplyTries {
			next = leftToYou
		}

		r.line("#%d triage: the verdict %s could not be applied (%s), %s", p.Issue, t.Verdict.Decision, t.Reason, next)
	}
}

// settled prints what became of the verdict on issue, where v is that verdict now.
func (r *reporter) settled(issue int, outcome core.VerdictOutcome, v *core.TriageVerdict) {
	switch outcome {
	case core.VerdictLeftAlone:
		r.line("#%d triage: left alone, it was closed, was reopened, was assigned to someone else, got a pull request, "+
			"left the scope of the run or lost the label needs-triage meanwhile", issue)
	case core.VerdictClosedDuplicate:
		r.line("#%d %s", issue, verdictText(v))
	case core.VerdictOriginalClosed:
		r.line("#%d triage: not closed as a duplicate of #%d, which is not open", issue, v.Original)
	case core.VerdictOriginalMissing:
		r.line("#%d triage: not closed as a duplicate of #%d, which is no issue of this repository", issue, v.Original)
	case core.VerdictOriginalInProgress:
		r.line("#%d triage: not closed as a duplicate of #%d, which is already being worked on", issue, v.Original)
	case core.VerdictOriginalOutside:
		r.line("#%d triage: not closed as a duplicate of #%d, which is not in the milestone of the run", issue, v.Original)
	default:
		r.line("#%d triage: %s", issue, verdictText(v))
	}
}

// stopped prints that the session that ended at the time now stopped at the limit l, and what follows for the issues that
// it gave no usable verdict for, where s is the state after it.
func (r *reporter) stopped(s *core.State, l *core.TriageLimit, now time.Time) {
	issues := slices.DeleteFunc(r.judging, func(issue int) bool { return s.Triage.Issues[issue].Verdict != nil })
	r.judging = nil

	if l.Waits() {
		r.line("triage of %s stopped at %s, waiting until %s to try again", issueRefs(issues), limitText(l, time.Time{}), clockText(l.Until, now))

		return
	}

	r.line("triage of %s stopped at %s, %s", issueRefs(issues), limitText(l, now), leftToYou)
}

// limitText names the usage limit l. Unless now is zero it also says when l resets, as far as that is known, in the time
// zone of now.
func limitText(l *core.TriageLimit, now time.Time) string {
	const unnamed = "usage limit"

	var parts []string

	if l.Name != "" && l.Name != unnamed {
		parts = append(parts, l.Name)
	}

	if !now.IsZero() && !l.ResetsAt.IsZero() {
		parts = append(parts, "resets "+dayText(l.ResetsAt, now))
	}

	return "a " + unnamed + within(strings.Join(parts, ", "))
}

// dayText returns at with its day, in the time zone of now.
func dayText(at, now time.Time) string { return at.In(now.Location()).Format("Mon 2 Jan 15:04") }

// clockText returns the time of day of at in the time zone of now, with the day when that is another one than today.
func clockText(at, now time.Time) string {
	at = at.In(now.Location())
	if at.YearDay() == now.YearDay() && at.Year() == now.Year() {
		return at.Format(time.TimeOnly)
	}

	return dayText(at, now)
}

// unjudged prints which issues the session that ended gave no usable verdict for, where s is the state after it. Issues
// with the same reason share a line.
func (r *reporter) unjudged(s *core.State) {
	groups := make(map[string][]int)

	var reasons []string

	for _, issue := range r.judging {
		t := s.Triage.Issues[issue]
		if t.Verdict != nil {
			continue
		}

		next := "trying once more"
		if t.Tries >= core.MaxTriageTries {
			next = leftToYou
		}

		reason := t.Reason + ", " + next
		if !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
		}

		groups[reason] = append(groups[reason], issue)
	}

	for _, reason := range reasons {
		r.line("triage gave no usable verdict for %s: %s", issueRefs(groups[reason]), reason)
	}

	r.judging = nil
}

// verdictText says what verdict v, which was applied, means. The question of an issue that is left to a person is told
// with the item that asks the user for it.
func verdictText(v *core.TriageVerdict) string {
	switch v.Decision {
	case core.TriageAccept:
		return "accepted: " + shorten(v.Reason, maxReason)
	case core.TriageDuplicate:
		return "duplicate of " + issueRef(v.Original) + ", closed"
	default:
		return "needs review"
	}
}

// shorten returns s, cut to limit characters when it is longer.
func shorten(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-1]) + "…"
	}

	return s
}

// issueRefs returns issues as "#1, #2".
func issueRefs(issues []int) string {
	refs := make([]string, 0, len(issues))
	for _, issue := range issues {
		refs = append(refs, issueRef(issue))
	}

	return strings.Join(refs, ", ")
}

// limitLine says until when the usage limit l keeps the triage from starting sessions, at the time now.
func limitLine(l *core.TriageLimit, now time.Time) string {
	switch {
	case l.Waits():
		return "waiting until " + clockText(l.Until, now) + " for " + limitText(l, time.Time{}) + " to reset"
	case l.ResetsAt.IsZero():
		return "no sessions in this run, stopped at " + limitText(l, time.Time{})
	default:
		return "no sessions until " + dayText(l.ResetsAt, now) + ", stopped at " + limitText(l, time.Time{})
	}
}

// triageLine says which issues of s are being triaged, whether a usage limit keeps others from it at the time now, and
// what the verdicts were, or is empty when there was no triage.
func triageLine(s *core.State, now time.Time) string {
	var parts []string

	if len(s.Triage.Judging) > 0 && !s.Run.Finished {
		parts = append(parts, "judging "+issueRefs(s.Triage.Judging))
	}

	if l, limited := core.TriageLimited(s); limited && !s.Run.Finished {
		parts = append(parts, limitLine(&l, now))
	}

	var accepted, closed, review []int

	for i := range s.Triage.Verdicts {
		switch v := &s.Triage.Verdicts[i]; v.Decision {
		case core.TriageAccept:
			accepted = append(accepted, v.Issue)
		case core.TriageDuplicate:
			closed = append(closed, v.Issue)
		default:
			review = append(review, v.Issue)
		}
	}

	if len(accepted) > 0 {
		parts = append(parts, "accepted "+issueRefs(accepted))
	}

	if len(closed) > 0 {
		parts = append(parts, "closed as duplicates "+issueRefs(closed))
	}

	if len(review) > 0 {
		parts = append(parts, "to review "+issueRefs(review))
	}

	if len(parts) == 0 {
		return ""
	}

	return "triage: " + strings.Join(parts, " · ")
}

// triaged returns the verdicts of the run that were applied, and what was left open.
func (r *finalReport) triaged() []string {
	s := r.s

	lines := make([]string, 0, len(s.Triage.Verdicts))

	for i := range s.Triage.Verdicts {
		v := &s.Triage.Verdicts[i]

		text := verdictText(v)

		switch v.Decision {
		case core.TriageAccept:
			if _, started := s.Workers[v.Issue]; !started {
				text = "accepted, not started: " + shorten(v.Reason, maxReason)
			}
		case core.TriageReview:
			text += ": " + v.Question
		default:
		}

		lines = append(lines, issueRef(v.Issue)+" "+text)
	}

	for _, issue := range s.Triage.Judging {
		lines = append(lines, issueRef(issue)+" was being judged, the next run judges it again")
	}

	return lines
}
