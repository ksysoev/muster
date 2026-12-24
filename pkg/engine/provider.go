package engine

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// due reports whether call is to be made at the time now: not while its last failure asks to wait, and, for a call of
// GitHub, not while GitHub's rate limit is hit.
func (e *Engine) due(call string, now time.Time) bool {
	if d, ok := e.state.Degraded[call]; ok && now.Before(d.RetryAt) {
		return false
	}

	if call == core.CallAgents {
		return true
	}

	for _, d := range e.state.Degraded {
		if d.Provider == core.ProviderGitHub && d.RateLimited && now.Before(d.RetryAt) {
			return false
		}
	}

	return true
}

// degraded records that call of provider, made at the time started, failed with err. The call is made again after
// core.RetryDelay counted from started, or once GitHub's rate limit is reset. prefixes are what muster put in front of
// the provider's message, which the event leaves out, see errorLine. Nothing is recorded when ctx is canceled:
// the run is interrupted then, and the call did not fail.
func (e *Engine) degraded(
	ctx context.Context, provider core.Provider, call string, started time.Time, err error, prefixes ...string,
) error {
	if ctx.Err() != nil {
		return nil //nolint:nilerr // an interrupt is not a failure of the call
	}

	failures := e.state.Degraded[call].Failures + 1
	p := core.ProviderDegraded{
		Provider: provider, Call: call, Error: errorLine(err, prefixes...),
		RetryAt: started.Add(core.RetryDelay(failures, e.cfg.PollInterval, core.MaxRetryDelay)),
	}

	if limited, ok := errors.AsType[*core.RateLimitError](err); ok {
		p.RateLimited, p.RetryAt = true, started.Add(core.MaxRetryDelay)

		if limited.Reset.After(started) {
			p.RetryAt = limited.Reset
		}
	}

	return e.record(ctx, core.EventProviderDegraded, p)
}

// recovered records that call works again, if it was failing.
func (e *Engine) recovered(ctx context.Context, call string) error {
	d, ok := e.state.Degraded[call]
	if !ok {
		return nil
	}

	return e.record(ctx, core.EventProviderRecovered, core.ProviderRecovered{Provider: d.Provider, Call: call})
}

// settle records how the reads of call that began at the time started went: as a failure when failed is not nil, and
// else as working when at least one of them was made. prefixes are as for degraded.
func (e *Engine) settle(
	ctx context.Context, provider core.Provider, call string, started time.Time, failed error, read bool, prefixes ...string,
) error {
	switch {
	case failed != nil:
		return e.degraded(ctx, provider, call, started, failed, prefixes...)
	case read:
		return e.recovered(ctx, call)
	default:
		return nil
	}
}

// errorLine returns what tells why a call failed: the last line of err, without the first of prefixes it begins with,
// which muster itself put in front.
func errorLine(err error, prefixes ...string) string {
	line := core.LastLine(err)

	for _, prefix := range prefixes {
		if rest, ok := strings.CutPrefix(line, prefix); ok && rest != "" {
			return rest
		}
	}

	return line
}

// listFailure returns the error in err that says that the runtime could not list the sessions, nil when there is none:
// the other errors of a look at the workers are about single workers.
func listFailure(err error) error {
	if !errors.Is(err, core.ErrWorkersUnreadable) {
		return nil
	}

	// errors.Join and fmt.Errorf with two %w both wrap a list. The error that wraps the sentinel itself is the one that
	// says why the list failed.
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return err
	}

	for _, e := range joined.Unwrap() {
		if e == core.ErrWorkersUnreadable { //nolint:errorlint // the sentinel itself, not an error that wraps it
			return err
		}

		if found := listFailure(e); found != nil {
			return found
		}
	}

	return err
}
