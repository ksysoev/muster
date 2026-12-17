package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// NotDeliveredError is returned by Engine.Answer for an answer that was recorded but may not have reached the worker.
type NotDeliveredError struct {
	// Worker is the short id of the worker's session.
	Worker string
	// Reason says what went wrong.
	Reason string
}

// NewNotDeliveredError returns a *NotDeliveredError for the worker with the session id worker.
func NewNotDeliveredError(worker, reason string) *NotDeliveredError {
	return &NotDeliveredError{Worker: worker, Reason: reason}
}

// Error returns the message.
func (e *NotDeliveredError) Error() string {
	return "the answer was not delivered to worker " + e.Worker + ": " + e.Reason
}

// NotSentError is returned by Engine.Answer for an answer of which nothing was sent, so that it can be given again.
type NotSentError struct {
	// Reason says what went wrong.
	Reason string
}

// NewNotSentError returns a *NotSentError with reason, the message of an error wrapping core.ErrNotSent.
func NewNotSentError(reason string) *NotSentError { return &NotSentError{Reason: reason} }

// Error returns the message.
func (e *NotSentError) Error() string {
	return e.Reason + "\nThe question is still open: run muster answer again once that is fixed"
}

// systemClock is the real time.
type systemClock struct{}

// Now returns the current time.
func (systemClock) Now() time.Time { return time.Now() }

// attend records what needs the user since the last time and what does not any more. issue limits it to the items of one
// issue when it is not 0.
func (e *Engine) attend(ctx context.Context, issue int) error {
	opened, resolved := core.AttentionChanges(&e.state, e.cfg.Clock.Now())

	for i := range resolved {
		if issue != 0 && resolved[i].Issue != issue {
			continue
		}

		if err := e.record(ctx, core.EventAttentionResolved, resolved[i]); err != nil {
			return err
		}
	}

	for i := range opened {
		if issue != 0 && opened[i].Issue != issue {
			continue
		}

		// The last look did not find this worker, and the next one tells whether it ended. What is known of it is from before.
		if opened[i].Worker != "" && e.ended[opened[i].Issue] {
			continue
		}

		if err := e.record(ctx, core.EventAttentionOpened, opened[i]); err != nil {
			return err
		}
	}

	return nil
}

// recordReadable records when the workers' states cannot be read any more, with err as the reason, and when they can be
// read again, as the start and the end of a streak of failures of core.CallAgents.
func (e *Engine) recordReadable(ctx context.Context, err error) error {
	unreadable := errors.Is(err, core.ErrWorkersUnreadable)
	_, degraded := e.state.Degraded[core.CallAgents]

	switch {
	case unreadable && !degraded && ctx.Err() == nil:
		return e.record(ctx, core.EventProviderDegraded, core.ProviderDegraded{
			Provider: core.ProviderClaude, Call: core.CallAgents,
			Error: strings.TrimPrefix(core.LastLine(err), core.ErrWorkersUnreadable.Error()+": "),
		})
	case !unreadable && degraded:
		return e.record(ctx, core.EventProviderRecovered, core.ProviderRecovered{Provider: core.ProviderClaude, Call: core.CallAgents})
	default:
		return nil
	}
}

// wait waits for the time between two rounds and takes the answers that come in meanwhile.
func (e *Engine) wait(ctx context.Context) error {
	// Counted from the end of the round, as a session that was just started or a daemon that restarts needs the time
	// between two looks to show up, however long the round took.
	next := time.After(e.cfg.PollInterval)

	var answers <-chan time.Time

	if e.cfg.Answers != nil {
		ticker := time.NewTicker(e.cfg.AnswerInterval)
		defer ticker.Stop()

		answers = ticker.C
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-next:
			return nil
		case <-answers:
			if err := e.takeAnswers(ctx); err != nil {
				return err
			}
		}
	}
}

// takeAnswers takes the answers that another process handed over and gives them to the workers. One that must not be
// given is recorded as refused, so that the other process hears of it.
func (e *Engine) takeAnswers(ctx context.Context) error {
	if e.cfg.Answers == nil {
		return nil
	}

	requests, err := e.cfg.Answers.Take(ctx)
	if err != nil && !e.answersUnreadable && ctx.Err() == nil {
		slog.Warn("Failed to take answers, trying again", slog.Any("error", err))
	}

	e.answersUnreadable = err != nil

	for i := range requests {
		r := &requests[i]

		if err := e.lookAt(ctx, r.Issue); err != nil {
			// The request is gone from the box, so its fate is recorded also when ctx is canceled.
			if rerr := e.refuse(ctx, r, err); rerr != nil {
				return rerr
			}

			continue
		}

		err := e.answer(ctx, r)

		var refused *core.AnswerRefusedError

		switch {
		case errors.As(err, &refused):
			if err := e.refuse(ctx, r, err); err != nil {
				return err
			}
		case err != nil:
			return err
		}
	}

	// What a look at a worker led to.
	return e.execute(ctx)
}

// refuse records that r was not given because of err.
func (e *Engine) refuse(ctx context.Context, r *core.AnswerRequest, err error) error {
	return e.record(ctx, core.EventAnswerRefused, core.AnswerRefused{Issue: r.Issue, Request: r.ID, Reason: err.Error()})
}

// lookAt looks at the worker of issue and records how it is now, so that an answer goes to the question it is for. A
// result or an end is not recorded: Run does that and takes the next step. It returns an error when the worker's state
// cannot be read or when it has reached its end.
func (e *Engine) lookAt(ctx context.Context, issue int) error {
	w := e.state.Workers[issue]
	if !w.Active() || w.ID == "" {
		return nil
	}

	obs, err := e.cfg.Runtime.ObserveWorkers(ctx, []core.Worker{w})
	if err != nil || len(obs) != 1 {
		return fmt.Errorf("the answer was not sent, as the worker's state cannot be read, try again: %w",
			errors.Join(err, ctx.Err()))
	}

	if err := e.recordReadable(ctx, nil); err != nil {
		return err
	}

	// A session can be missing from the list for a moment, so that is not called an end.
	if obs[0].Finished == nil && obs[0].Observed.EndState == core.EndGone {
		return core.NewAnswerRefusedError(fmt.Sprintf("the answer was not sent, as the session of the worker of #%d is not listed right now, try again", issue))
	}

	if obs[0].Finished != nil || obs[0].Observed.State == core.WorkerEnded {
		return core.NewAnswerRefusedError(fmt.Sprintf("the worker of #%d has reached its end, it waits for no answer", issue))
	}

	if w.Changed(&obs[0].Observed) {
		if err := e.record(ctx, core.EventWorkerObserved, &obs[0].Observed); err != nil {
			return err
		}
	}

	return e.attend(ctx, issue)
}

// answer gives r to its worker if core allows it and records how that went. It returns a *core.AnswerRefusedError, and
// has recorded nothing, when core does not.
func (e *Engine) answer(ctx context.Context, r *core.AnswerRequest) error {
	if err := core.CheckAnswer(&e.state, r); err != nil {
		return err
	}

	w := e.state.Workers[r.Issue]

	err := e.record(ctx, core.EventAnswerGiven, core.AnswerGiven{Issue: r.Issue, ID: w.ID, Request: r.ID, Text: r.Text})
	if err != nil {
		return err
	}

	if err := e.execute(ctx); err != nil {
		return err
	}

	return e.attend(ctx, r.Issue)
}

// sendMessage sends an answer to a worker and records how that went. Once the answer is recorded, canceling ctx does
// not stop it, so that no worker is left stopped halfway.
func (e *Engine) sendMessage(ctx context.Context, cmd *core.Command) error {
	var p core.SendMessage
	if err := decode(cmd, &p); err != nil {
		return err
	}

	if err := e.cfg.Runtime.SendMessage(context.WithoutCancel(ctx), p); err != nil {
		return e.record(ctx, core.EventAnswerFailed, core.AnswerFailed{
			Issue: p.Issue, ID: p.ID, Reason: err.Error(), NotSent: errors.Is(err, core.ErrNotSent),
		})
	}

	return e.record(ctx, core.EventAnswerDelivered, core.AnswerDelivered{Issue: p.Issue, ID: p.ID})
}

// Answer gives one answer to a worker while no process runs the run, and does nothing else: no other worker is looked
// at and nothing is started. The Engine needs a Store and a Runtime only, and is used for this single call.
//
// It returns a *core.AnswerRefusedError when the worker does not wait for this answer, a *NotDeliveredError when the
// answer was recorded but may not have reached the worker, a *NotSentError when it was not sent at all, and another error when the worker's state or the log cannot
// be read.
func (e *Engine) Answer(ctx context.Context, r core.AnswerRequest) error {
	if err := e.replay(ctx); err != nil {
		return err
	}

	if err := e.lookAt(ctx, r.Issue); err != nil {
		return err
	}

	// What else follows from that look is for the run, which asks for it again when it is resumed.
	e.pending = nil

	if err := e.answer(ctx, &r); err != nil {
		return err
	}

	switch w := e.state.Workers[r.Issue]; {
	case w.NotSent != "":
		return NewNotSentError(w.NotSent)
	case w.Answer.Undelivered():
		return NewNotDeliveredError(w.ID, w.Answer.Failure)
	default:
		return nil
	}
}
