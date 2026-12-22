package kiro

import (
	"context"
	"fmt"

	"github.com/ksysoev/muster/pkg/core"
)

// SendMessage sends nothing: a kiro-cli chat in non-interactive mode takes no messages. The error wraps core.ErrNotSent
// and says how the user answers in the session.
//
//nolint:gocritic // hugeParam: the signature is core.Runtime's
func (r *Runtime) SendMessage(_ context.Context, cmd core.SendMessage) error {
	return r.notSent(cmd.ID, "answers")
}

// PrepareFix writes nothing and sends nothing: fixes are not delivered to Kiro workers yet. The error wraps
// core.ErrNotSent and core.ErrWorkerGone, since no fix can ever reach the worker, so that its pull request is given to
// the user.
func (r *Runtime) PrepareFix(_ context.Context, cmd core.PrepareFix) (string, error) {
	return "", fmt.Errorf("%w: %w", core.ErrWorkerGone, r.notSent(cmd.ID, "fixes"))
}

// SendFix sends nothing: fixes are not delivered to Kiro workers yet. The error wraps core.ErrNotSent.
func (r *Runtime) SendFix(_ context.Context, cmd core.DeliverFix) error {
	return r.notSent(cmd.ID, "fixes")
}

// notSent returns the error for what, which is not delivered to the worker id, with the command that opens its session.
func (r *Runtime) notSent(id, what string) error {
	return fmt.Errorf("%w: kiro workers take no %s yet, open the session with: %s", core.ErrNotSent, what,
		NewHints(r.dir, r.gitDir).Attach(id))
}
