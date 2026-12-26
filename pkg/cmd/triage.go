package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/skills"
)

// maxReason is the most characters of the reason of a verdict that a line shows. The comment on the issue has all of it.
const maxReason = 200

// leftToYou says that muster does nothing more about something.
const leftToYou = "left to you"

// triages reports whether the run of c triages the issues that wait for it. Kiro has no triage yet.
func (c *runConfig) triages() bool { return !c.NoTriage && recordedAgent(c.Agent) == agentClaude }

// noTriageNotice returns the line that says that the run of cfg does not triage although that was not turned off, or "".
func noTriageNotice(cfg *runConfig) string {
	if cfg.NoTriage || cfg.triages() {
		return ""
	}

	return "Triage is not available with agent " + cfg.Agent + " yet: issues labelled needs-triage are left to you.\n"
}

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
	if !cfg.triages() {
		return triagePorts{}, nil
	}

	skill, err := preparedSkill(keyTriageSkill, cfg.TriageSkill, stateHome, skills.InstallTriage)
	if err != nil {
		return triagePorts{}, err
	}

	configDir, err := claude.ConfigDir()
	if err != nil {
		return triagePorts{}, err
	}

	advisor := claude.NewAdvisor(claude.ExecRunner{}, cfg.Checkout, configDir, skill, filepath.Join(runDir, "triage"))

	// A skill that is not installed is left to the other checks before a run, which report all that is missing together.
	if err := advisor.CheckSkill(); err != nil && !errors.Is(err, claude.ErrNoSkill) {
		return triagePorts{}, fmt.Errorf("nothing was started: invalid %s: %w", keyTriageSkill, err)
	}

	return triagePorts{advisor: advisor, tracker: tracker, skill: skill.Name}, nil
}

// triage prints the step of the triage that e records, where s is the state after e.
func (r *reporter) triage(e *core.Event, s *core.State) {
	// The payloads of these events have fields of the same names.
	var p struct {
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
		r.line("#%d triage: left alone, it was closed, was reopened, got a pull request or lost the label needs-triage meanwhile", issue)
	case core.VerdictClosedDuplicate:
		r.line("#%d %s", issue, verdictText(v))
	case core.VerdictOriginalClosed:
		r.line("#%d triage: not closed as a duplicate of #%d, which is not open", issue, v.Original)
	case core.VerdictOriginalMissing:
		r.line("#%d triage: not closed as a duplicate of #%d, which is no issue of this repository", issue, v.Original)
	default:
		r.line("#%d triage: %s", issue, verdictText(v))
	}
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

// triageLine says which issues of s are being triaged and what the verdicts were, or is empty when there was no triage.
func triageLine(s *core.State) string {
	var parts []string

	if len(s.Triage.Judging) > 0 && !s.Run.Finished {
		parts = append(parts, "judging "+issueRefs(s.Triage.Judging))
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
