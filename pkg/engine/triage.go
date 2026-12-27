package engine

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// verdictJob is the ID of the job that applies a verdict. There is one at a time.
const verdictJob = "apply_verdict"

// maxFactsFailures is the number of failed reads in a row after which the triage goes on as if a session had failed, so that
// what never works does not keep the run going for ever. A read that GitHub's rate limit refused is not such a failure.
const maxFactsFailures = 5

// runTriage has a session judge issues and records its verdicts. Reading what it needs and the session run beside the
// loop, so that the workers and pull requests are watched meanwhile. The session counts as started once what it needs was
// read: a read that fails is a failure of core.CallTriage, and core asks again after the next read of the backlog. When
// ctx is canceled nothing is recorded, and the next run starts a new session.
func (e *Engine) runTriage(ctx context.Context, cmd *core.Command) error {
	var p core.RunTriage
	if err := decode(cmd, &p); err != nil {
		return err
	}

	started := e.cfg.Clock.Now()
	if ctx.Err() != nil || !e.due(core.CallTriage, started) {
		return ctx.Err()
	}

	return e.spawn(ctx, string(core.CommandRunTriage), func(jobCtx context.Context) func(context.Context) error {
		facts, err := e.cfg.TriageTracker.ReadTriageFacts(jobCtx, p)

		return func(ctx context.Context) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}

			if err != nil {
				return e.factsFailed(ctx, &p, started, err)
			}

			e.factsFailures = 0

			if err := e.recovered(ctx, core.CallTriage); err != nil {
				return err
			}

			if err := e.record(ctx, core.EventTriageStarted, core.NewTriageStarted(&p)); err != nil {
				return err
			}

			return e.judge(ctx, &p, &facts)
		}
	})
}

// triageAgain reports whether the triage failed on GitHub and is to be tried again at the time now, for which core needs a
// fresh backlog.
func (e *Engine) triageAgain(now time.Time) bool {
	_, failing := e.state.Degraded[core.CallTriage]

	return failing && !e.inflight[string(core.CommandRunTriage)] && e.due(core.CallTriage, now)
}

// factsFailed records that the read, begun at the time started, of what the triage p needs failed with err.
func (e *Engine) factsFailed(ctx context.Context, p *core.RunTriage, started time.Time, err error) error {
	if degradedErr := e.degraded(ctx, core.ProviderGitHub, core.CallTriage, started, err); degradedErr != nil {
		return degradedErr
	}

	if _, limited := errors.AsType[*core.RateLimitError](err); !limited {
		e.factsFailures++
	}

	if e.factsFailures < maxFactsFailures {
		return nil
	}

	// The next session gets as many reads.
	e.factsFailures = 0

	if err := e.record(ctx, core.EventTriageStarted, core.NewTriageStarted(p)); err != nil {
		return err
	}

	return e.record(ctx, core.EventTriageFinished, core.TriageFinished{Reason: core.LastLine(err)})
}

// judge has a session judge the issues of p by facts beside the loop and records its verdicts, or why there are none. A
// usage limit is no failure of core.CallTriage, as the reads of GitHub go on.
func (e *Engine) judge(ctx context.Context, p *core.RunTriage, facts *core.TriageFacts) error {
	return e.spawn(ctx, string(core.CommandRunTriage), func(jobCtx context.Context) func(context.Context) error {
		verdicts, err := e.cfg.Advisor.Triage(jobCtx, *p, facts)

		return func(ctx context.Context) error {
			if err != nil && ctx.Err() != nil {
				return ctx.Err()
			}

			finished := core.TriageFinished{Verdicts: verdicts}
			if err != nil {
				finished = core.TriageFinished{Reason: core.LastLine(err)}
			}

			if limited, ok := errors.AsType[*core.UsageLimitError](err); ok {
				finished.Limit = &limited.Limit
			}

			return e.record(ctx, core.EventTriageFinished, finished)
		}
	})
}

// applyVerdict has a verdict applied to its issue, after those that wait already.
func (e *Engine) applyVerdict(ctx context.Context, cmd *core.Command) error {
	var p core.ApplyVerdict
	if err := decode(cmd, &p); err != nil {
		return err
	}

	e.verdicts = append(e.verdicts, p)

	return e.nextVerdict(ctx)
}

// nextVerdict applies the first of the verdicts that wait beside the loop, unless one is being applied, records what
// became of it and goes on with the next. While GitHub's rate limit is hit or the triage waits after a failure, all of
// them are left for core to ask again after the next read of the backlog.
//
// A verdict is safe to apply again after it was cut short: the issue is read first, the comment is found by its marker,
// and the label that makes the issue wait is removed last.
func (e *Engine) nextVerdict(ctx context.Context) error {
	if e.inflight[verdictJob] {
		return nil
	}

	// One that was asked for twice, or whose issue is not the run's any more, is done with.
	e.verdicts = slices.DeleteFunc(e.verdicts, func(p core.ApplyVerdict) bool { return !core.VerdictWaits(&e.state, p.Issue) })

	started := e.cfg.Clock.Now()
	if len(e.verdicts) == 0 || !e.due(core.CallTriage, started) {
		e.verdicts = nil

		return nil
	}

	p := e.verdicts[0]
	e.verdicts = slices.DeleteFunc(e.verdicts, func(o core.ApplyVerdict) bool { return o.Issue == p.Issue })

	// The worker of the original may have reached its end while the verdict waited for those before it.
	if p.Duplicate != nil && p.Duplicate.Comment != "" {
		p.Duplicate.InProgress, p.Duplicate.PullRequest = core.InProgress(&e.state, p.Duplicate.Original)
	}

	scope := core.NewVerdictScope(&e.state)

	return e.spawn(ctx, verdictJob, func(jobCtx context.Context) func(context.Context) error {
		settled, err := e.changeIssue(jobCtx, &p, &scope)

		return func(ctx context.Context) error {
			if err := e.verdictApplied(ctx, &settled, p.Issue, started, err); err != nil {
				return err
			}

			return e.nextVerdict(ctx)
		}
	})
}

// verdictApplied records what became of the verdict on issue, which was begun at the time started: settled, or that it
// failed with err. When GitHub's rate limit was hit, that is a failure of core.CallTriage and none of the verdict.
func (e *Engine) verdictApplied(
	ctx context.Context, settled *core.VerdictSettled, issue int, started time.Time, err error,
) error {
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}

	if _, limited := errors.AsType[*core.RateLimitError](err); limited {
		return e.degraded(ctx, core.ProviderGitHub, core.CallTriage, started, err)
	}

	// The backlog may have been read meanwhile and show that the issue is not the run's any more.
	if !core.VerdictWaits(&e.state, issue) {
		return nil
	}

	if err != nil {
		return e.record(ctx, core.EventVerdictFailed, core.VerdictFailed{Issue: issue, Reason: core.LastLine(err)})
	}

	if err := e.recovered(ctx, core.CallTriage); err != nil {
		return err
	}

	return e.record(ctx, core.EventVerdictApplied, *settled)
}

// settledAs returns what is recorded when outcome is what became of p.
func settledAs(p *core.ApplyVerdict, outcome core.VerdictOutcome) core.VerdictSettled {
	return core.VerdictSettled{Issue: p.Issue, Decision: p.Decision, Outcome: outcome}
}

// closeDuplicate closes the issue of p as a duplicate, where state is that issue as it was just read, and waits is true
// while it has the label that makes it wait. An issue that is not to be closed any more, or that is not in scope, is left
// alone. One that an earlier try closed still loses the label, whatever happened to it since.
func (e *Engine) closeDuplicate(
	ctx context.Context, p *core.ApplyVerdict, scope *core.VerdictScope, state *core.IssueState, waits bool,
) (core.VerdictSettled, error) {
	switch {
	case !state.Open && state.Commented:
		// An earlier try got that far and could not record it.
		if !waits {
			return settledAs(p, core.VerdictClosedDuplicate), nil
		}

		if err := e.cfg.TriageTracker.RemoveLabel(ctx, p.Repo, p.Issue, p.RemoveLabel); err != nil {
			return core.VerdictSettled{}, err
		}

		return settledAs(p, core.VerdictClosedDuplicate), nil
	case !state.Open, !waits, !scope.Has(state):
		return settledAs(p, core.VerdictLeftAlone), nil
	case state.Reopened:
		// Whoever reopened it after an earlier try had closed it does not take it for a duplicate. The label is what that
		// try left over, and would have the issue judged and closed again.
		if err := e.cfg.TriageTracker.RemoveLabel(ctx, p.Repo, p.Issue, p.RemoveLabel); err != nil {
			return core.VerdictSettled{}, err
		}

		return settledAs(p, core.VerdictLeftAlone), nil
	}

	return e.mergeDuplicate(ctx, p, scope, state.Commented)
}

// mergeDuplicate closes the issue of p, which is open, for its original, unless that does not allow it. It makes only the
// steps that were not made yet: the comment on the original, the one on the issue, which is there when commented is true,
// and the close. The label goes last, so that an issue that is reopened is triaged again only when it gets the label again.
func (e *Engine) mergeDuplicate(
	ctx context.Context, p *core.ApplyVerdict, scope *core.VerdictScope, commented bool,
) (core.VerdictSettled, error) {
	original, err := e.cfg.TriageTracker.ReadIssue(ctx, p.Repo, p.Duplicate.Original, p.Duplicate.Marker)

	switch {
	case err != nil:
		return core.VerdictSettled{}, err
	case !original.Exists:
		return settledAs(p, core.VerdictOriginalMissing), nil
	case !original.Open:
		return settledAs(p, core.VerdictOriginalClosed), nil
	case !scope.InMilestone(&original):
		// The run starts no work on the original, so that the work would leave the milestone unnoticed.
		settled := settledAs(p, core.VerdictOriginalOutside)
		settled.Milestone = original.Milestone

		return settled, nil
	case p.Duplicate.Waits || slices.ContainsFunc(original.Labels, func(l string) bool {
		return strings.EqualFold(l, core.DefaultRules().ReviewLabel)
	}):
		// The original is read right now, so a label that was added or removed since the backlog was read counts.
		return settledAs(p, core.VerdictOriginalWaits), nil
	case p.Duplicate.Comment != "" && (p.Duplicate.InProgress || original.HasPR):
		// Whoever works on it does not look for new comments any more, also not for one that an earlier try wrote.
		settled := settledAs(p, core.VerdictOriginalInProgress)
		settled.PullRequest = cmp.Or(original.PRURL, p.Duplicate.PullRequest)

		return settled, nil
	}

	if p.Duplicate.Outsider {
		// What the duplicate adds comes from someone outside the project, and the original's worker would read it as the
		// user's own comment. A person is asked instead.
		return settledAs(p, core.VerdictAuthorOutside), nil
	}

	if p.Duplicate.Comment != "" && !original.Commented {
		if err := e.cfg.TriageTracker.CommentIssue(ctx, p.Repo, p.Duplicate.Original, p.Duplicate.Comment); err != nil {
			return core.VerdictSettled{}, err
		}
	}

	if !commented {
		if err := e.cfg.TriageTracker.CommentIssue(ctx, p.Repo, p.Issue, p.Comment); err != nil {
			return core.VerdictSettled{}, err
		}
	}

	if err := e.cfg.TriageTracker.CloseDuplicate(ctx, p.Repo, p.Issue, p.Duplicate.Original); err != nil {
		return core.VerdictSettled{}, err
	}

	if err := e.cfg.TriageTracker.RemoveLabel(ctx, p.Repo, p.Issue, p.RemoveLabel); err != nil {
		return core.VerdictSettled{}, err
	}

	return settledAs(p, core.VerdictClosedDuplicate), nil
}

// changeIssue makes the changes of p that were not made yet, unless the issue is not in scope any more.
func (e *Engine) changeIssue(ctx context.Context, p *core.ApplyVerdict, scope *core.VerdictScope) (core.VerdictSettled, error) {
	state, err := e.cfg.TriageTracker.ReadIssue(ctx, p.Repo, p.Issue, p.Marker)
	if err != nil {
		return core.VerdictSettled{}, err
	}

	waits := slices.ContainsFunc(state.Labels, func(l string) bool { return strings.EqualFold(l, p.RemoveLabel) })

	if p.Duplicate != nil {
		return e.closeDuplicate(ctx, p, scope, &state, waits)
	}

	switch {
	case !waits && state.Commented:
		// An earlier try got to its end and could not record it.
		return settledAs(p, core.VerdictApplied), nil
	case !waits, !state.Open, !scope.Has(&state):
		return settledAs(p, core.VerdictLeftAlone), nil
	}

	if !state.Commented {
		if err := e.cfg.TriageTracker.CommentIssue(ctx, p.Repo, p.Issue, p.Comment); err != nil {
			return core.VerdictSettled{}, err
		}
	}

	if p.AddLabel != nil {
		if err := e.cfg.TriageTracker.AddLabel(ctx, p.Repo, p.Issue, *p.AddLabel); err != nil {
			return core.VerdictSettled{}, err
		}
	}

	if err := e.cfg.TriageTracker.RemoveLabel(ctx, p.Repo, p.Issue, p.RemoveLabel); err != nil {
		return core.VerdictSettled{}, err
	}

	return settledAs(p, core.VerdictApplied), nil
}
