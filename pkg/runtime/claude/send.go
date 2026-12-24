package claude

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// Errors wrapped by the errors SendMessage returns.
var (
	// ErrNotAsking means the session does not wait for an answer to the question any more. It was left as it is.
	ErrNotAsking = errors.New("the worker does not wait for this answer")
	// ErrBusy means the turn of the session that a fix is for has not ended. It was left as it is.
	ErrBusy = errors.New("the worker's turn has not ended")
	// ErrNotListed means the session that a fix is for is not listed by claude agents. Nothing was done.
	ErrNotListed = errors.New("the worker's session is not listed")
	// ErrStillHeld means a process still holds the session after claude stop, so that it cannot be resumed.
	ErrStillHeld = errors.New("the session is still running after claude stop")
	// ErrCopied means claude sent the message to a copy of the session. The copy is removed.
	ErrCopied = errors.New("claude started a copy of the session instead of waking it")
	// ErrNotWoken means the session was not seen to go on after the message was sent.
	ErrNotWoken = errors.New("the session was not seen to go on")
)

const (
	// stopTimeout limits claude stop.
	stopTimeout = 30 * time.Second
	// stopGrace is how long the process of a stopped session may stay in the list.
	stopGrace = 15 * time.Second
	// resumeTimeout limits claude --bg --resume.
	resumeTimeout = time.Minute
	// resumeGrace is how long a session that was sent a message may take to be back in its worktree.
	resumeGrace = 30 * time.Second
)

// copyPattern matches what claude prints when it started a copy of the session: "started a copy as <new-id>".
var copyPattern = regexp.MustCompile(`started a copy as ([A-Za-z0-9_-]+)`)

// wokePattern matches what claude prints when it woke the session: "woke session <id>".
var wokePattern = regexp.MustCompile(`woke session ([A-Za-z0-9_-]+)`)

// answerIntro begins the message with the user's answer. With it the message is never taken for a flag or a command.
const answerIntro = "The user's answer to your question:\n\n"

// SendMessage sends the user's answer to a worker that ended its turn with a question, in the one way that works (see
// docs/runtime-claude.md): it stops the session, which keeps its conversation and its worktree, resumes it in the
// background with the message and checks that the same session is back in its worktree. A session that a process still
// holds is never resumed, as claude would start a copy of it in the main checkout.
//
// Up to the resume nothing is sent, and the errors wrap core.ErrNotSent. Such an error also wraps ErrNotAsking when the
// worker does anything but wait for this answer, and ErrOtherCheckout when it belongs to another checkout than the one
// of r; nothing was done then. After any other error the session may be stopped; claude attach wakes it.
//
//nolint:gocritic // hugeParam: the signature is core.Runtime's
func (r *Runtime) SendMessage(ctx context.Context, cmd core.SendMessage) error {
	row, err := r.asking(ctx, &cmd)
	if err != nil {
		return fmt.Errorf("%w: %w", core.ErrNotSent, err)
	}

	return r.deliver(ctx, row, cmd.Worktree, answerIntro+cmd.Text)
}

// SendFix sends the message of a fix to a worker whose turn ended, in the same way as SendMessage, but whatever the
// worker wrote last. Up to the resume nothing is sent, and the errors wrap core.ErrNotSent. Such an error also wraps
// ErrBusy when the worker does anything, and ErrOtherCheckout when it belongs to another checkout than the one of r;
// nothing was done then. After any other error the session may be stopped; claude attach wakes it.
func (r *Runtime) SendFix(ctx context.Context, cmd core.DeliverFix) error {
	row, err := r.turnOver(ctx, cmd.ID, cmd.Worktree, ErrBusy)
	if err != nil {
		return fmt.Errorf("%w: %w", core.ErrNotSent, err)
	}

	return r.deliver(ctx, row, cmd.Worktree, cmd.Text)
}

// deliver sends text to the session of row, whose turn ended, and checks that it goes on in the worktree named
// worktree. Errors up to the resume wrap core.ErrNotSent.
func (r *Runtime) deliver(ctx context.Context, row *agent, worktree, text string) error {
	id := row.ID

	if row.PID != 0 {
		if err := r.stop(ctx, id); err != nil {
			return fmt.Errorf("%w: %w", core.ErrNotSent, err)
		}
	}

	resumeCtx, cancel := context.WithTimeout(ctx, resumeTimeout)
	defer cancel()

	out, err := r.runner.Run(resumeCtx, r.dir, "--bg", "--resume", row.SessionID, text)
	printed := string(out.Stdout) + "\n" + string(out.Stderr)

	if m := copyPattern.FindStringSubmatch(printed); len(m) > 1 && m[1] != id {
		return errors.Join(fmt.Errorf("%w (%s)", ErrCopied, m[1]), r.removeCopy(ctx, m[1]))
	}

	// claude failed and does not say that it woke the session. When the session is back all the same, the user may have
	// attached to it.
	var failed *CommandError
	if errors.As(err, &failed) && !wokeSession(printed, id) {
		return fmt.Errorf("failed to resume session %s: %w", id, err)
	}

	// Otherwise the list tells whether the session goes on, also when claude did not answer in time.
	woken, lerr := r.awaitRow(ctx, id, resumeGrace, func(a *agent) bool {
		return a != nil && a.PID != 0 && isWithin(r.worktreePath(worktree), a.Cwd)
	})
	if woken {
		return nil
	}

	if err != nil {
		return errors.Join(fmt.Errorf("failed to resume session %s: %w", id, err), lerr)
	}

	return errors.Join(fmt.Errorf("%w: %s", ErrNotWoken, strings.TrimSpace(printed)), lerr)
}

// wokeSession reports whether claude says in text that it woke session id.
func wokeSession(text, id string) bool {
	m := wokePattern.FindStringSubmatch(text)

	return len(m) > 1 && m[1] == id
}

// asking returns the row of the session that cmd is for, or an error unless the session ended its turn with the question
// that cmd answers.
func (r *Runtime) asking(ctx context.Context, cmd *core.SendMessage) (*agent, error) {
	row, err := r.turnOver(ctx, cmd.ID, cmd.Worktree, ErrNotAsking)
	if err != nil {
		return nil, err
	}

	last, err := r.lastMessage(row.SessionID)
	if err != nil {
		return nil, err
	}

	if !last.isQuestion() || (!cmd.AskedAt.IsZero() && !last.Time.Equal(cmd.AskedAt)) {
		return nil, fmt.Errorf("%w: session %s wrote something else since", ErrNotAsking, cmd.ID)
	}

	return row, nil
}

// turnOver returns the row of session id, of the worker in the worktree named worktree, or an error unless its turn
// ended. A session that is not listed or still does something gives an error wrapping busy.
func (r *Runtime) turnOver(ctx context.Context, id, worktree string, busy error) (*agent, error) {
	agents, err := r.agents(ctx)
	if err != nil {
		return nil, err
	}

	i := slices.IndexFunc(agents, func(a agent) bool { return a.ID == id })
	if i < 0 || agents[i].SessionID == "" {
		return nil, fmt.Errorf("%w: claude does not list session %s", busy, id)
	}

	row := &agents[i]
	if !row.turnEnded() {
		return nil, fmt.Errorf("%w: session %s is %s", busy, id, strings.TrimSpace(row.State+" "+row.WaitingFor))
	}

	// Resumed from here, a session of another checkout would go on without its worktree.
	if resolvePath(row.Cwd) != resolvePath(r.dir) && !isWithin(r.worktreePath(worktree), row.Cwd) {
		return nil, fmt.Errorf("%w: session %s is in %q", ErrOtherCheckout, id, row.Cwd)
	}

	return row, nil
}

// stop stops session id and waits until no process holds it.
func (r *Runtime) stop(ctx context.Context, id string) error {
	stopCtx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()

	if _, err := r.runner.Run(stopCtx, r.dir, "stop", id); err != nil {
		return fmt.Errorf("failed to stop session %s: %w", id, err)
	}

	stopped, err := r.awaitRow(ctx, id, stopGrace, func(a *agent) bool { return a != nil && a.PID == 0 })
	if stopped {
		return nil
	}

	return errors.Join(fmt.Errorf("%w (%s)", ErrStillHeld, id), err)
}

// removeCopy removes the copy of a session that claude started by mistake. It has no worktree of its own.
func (r *Runtime) removeCopy(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()

	_, stopErr := r.runner.Run(ctx, r.dir, "stop", id)

	if _, err := r.runner.Run(ctx, r.dir, "rm", id); err != nil {
		return fmt.Errorf("the copy is left, remove it with claude rm %s: %w", id, errors.Join(stopErr, err))
	}

	return nil
}

// awaitRow looks at the row of session id until ok accepts it, for at most grace. ok gets nil when there is no row. It
// returns the last error when the list could not be read at the end.
func (r *Runtime) awaitRow(ctx context.Context, id string, grace time.Duration, ok func(a *agent) bool) (bool, error) {
	for until := r.now().Add(grace); ; {
		agents, err := r.agents(ctx)
		if err == nil {
			var row *agent
			if i := slices.IndexFunc(agents, func(a agent) bool { return a.ID == id }); i >= 0 {
				row = &agents[i]
			}

			if ok(row) {
				return true, nil
			}
		}

		if !r.now().Before(until) {
			return false, err
		}

		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(r.sessionPoll):
		}
	}
}
