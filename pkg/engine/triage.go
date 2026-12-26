package engine

import (
	"context"
	"slices"
	"strings"

	"github.com/ksysoev/muster/pkg/core"
)

// runTriage has a session judge issues and records its verdicts. Reading what it needs and the session run beside the
// loop, so that the workers and pull requests are watched meanwhile. When ctx is canceled nothing is recorded, and the
// next run starts a new session.
func (e *Engine) runTriage(ctx context.Context, cmd *core.Command) error {
	var p core.RunTriage
	if err := decode(cmd, &p); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := e.record(ctx, core.EventTriageStarted, core.NewTriageStarted(&p)); err != nil {
		return err
	}

	return e.spawn(ctx, cmd.ID, func(jobCtx context.Context) func(context.Context) error {
		verdicts, err := e.judge(jobCtx, &p)

		return func(ctx context.Context) error {
			if err != nil && ctx.Err() != nil {
				return ctx.Err()
			}

			finished := core.TriageFinished{Verdicts: verdicts}
			if err != nil {
				finished = core.TriageFinished{Reason: core.LastLine(err)}
			}

			return e.record(ctx, core.EventTriageFinished, finished)
		}
	})
}

// judge reads the facts about the issues of p and returns the verdicts of a session.
func (e *Engine) judge(ctx context.Context, p *core.RunTriage) ([]core.TriageVerdict, error) {
	facts, err := e.cfg.TriageTracker.ReadTriageFacts(ctx, *p)
	if err != nil {
		return nil, err
	}

	return e.cfg.Advisor.Triage(ctx, *p, &facts)
}

// applyVerdict applies a verdict to its issue and records what became of it. The issue is read first: one that is closed
// or does not wait for triage any more is left alone. It is safe to repeat after it was cut short: the comment is found
// by its marker, and the label that makes the issue wait is removed last.
func (e *Engine) applyVerdict(ctx context.Context, cmd *core.Command) error {
	var p core.ApplyVerdict
	if err := decode(cmd, &p); err != nil {
		return err
	}

	outcome, err := e.changeIssue(ctx, &p)

	switch {
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return e.record(ctx, core.EventVerdictFailed, core.VerdictFailed{Issue: p.Issue, Reason: core.LastLine(err)})
	default:
		return e.record(ctx, core.EventVerdictApplied, core.VerdictSettled{Issue: p.Issue, Decision: p.Decision, Outcome: outcome})
	}
}

// changeIssue makes the changes of p that were not made yet.
func (e *Engine) changeIssue(ctx context.Context, p *core.ApplyVerdict) (core.VerdictOutcome, error) {
	state, err := e.cfg.TriageTracker.ReadIssue(ctx, p.Repo, p.Issue, p.Marker)
	if err != nil {
		return "", err
	}

	waits := slices.ContainsFunc(state.Labels, func(l string) bool { return strings.EqualFold(l, p.RemoveLabel) })

	switch {
	case !waits && state.Commented:
		// An earlier try got to its end and could not record it.
		return core.VerdictApplied, nil
	case !waits, !state.Open:
		return core.VerdictLeftAlone, nil
	}

	if !state.Commented {
		if err := e.cfg.TriageTracker.CommentIssue(ctx, p.Repo, p.Issue, p.Comment); err != nil {
			return "", err
		}
	}

	if p.AddLabel != nil {
		if err := e.cfg.TriageTracker.AddLabel(ctx, p.Repo, p.Issue, *p.AddLabel); err != nil {
			return "", err
		}
	}

	if err := e.cfg.TriageTracker.RemoveLabel(ctx, p.Repo, p.Issue, p.RemoveLabel); err != nil {
		return "", err
	}

	return core.VerdictApplied, nil
}
