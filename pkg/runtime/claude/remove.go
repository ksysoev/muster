package claude

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// Errors wrapped by the errors RemoveWorker returns.
var (
	// ErrStillListed means claude reported success but the session is still there.
	ErrStillListed = errors.New("the session is still there after claude rm")
	// ErrWorktreeLeft means the session is gone and its worktree is not.
	ErrWorktreeLeft = errors.New("the session is gone but its worktree is left")
)

const (
	// removeTimeout limits claude rm, which deletes a worktree.
	removeTimeout = 2 * time.Minute
	// removeGrace is how long a removed session may stay in the list.
	removeGrace = 15 * time.Second
)

// RemoveWorker removes the session and the worktree of a worker with claude rm. A session that is gone already is not
// removed again. claude refuses to delete a worktree with work that is not pushed or committed; muster never overrides
// that and returns what claude said. What claude reports is checked, because it can also remove the session and keep the
// worktree: the error wraps ErrStillListed or ErrWorktreeLeft then.
func (r *Runtime) RemoveWorker(ctx context.Context, cmd core.RemoveWorker) error {
	listed, err := r.isListed(ctx, cmd.ID)
	if err != nil {
		return err
	}

	said := ""

	// A session can be missing from the list for a moment. Its job directory is there until it is removed.
	if listed || !isGone(r.jobDir(cmd.ID)) {
		if said, err = r.remove(ctx, cmd.ID); err != nil {
			return err
		}
	}

	if path := r.worktreePath(cmd.Worktree); !isGone(path) {
		return fmt.Errorf("%w: %s%s", ErrWorktreeLeft, path, said)
	}

	return nil
}

// remove runs claude rm for session id and waits until the session is gone from the list. It returns what claude wrote,
// ready to be added to an error.
func (r *Runtime) remove(ctx context.Context, id string) (string, error) {
	rmCtx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()

	out, err := r.runner.Run(rmCtx, r.dir, "rm", id)
	if err != nil {
		return "", fmt.Errorf("failed to remove session %s: %w", id, err)
	}

	said := strings.TrimSpace(string(out.Stdout) + "\n" + string(out.Stderr))
	if said != "" {
		said = " (" + said + ")"
	}

	for until := r.now().Add(removeGrace); ; {
		listed, err := r.isListed(ctx, id)
		if err != nil {
			return "", err
		}

		if !listed {
			return said, nil
		}

		if !r.now().Before(until) {
			return "", fmt.Errorf("%w%s", ErrStillListed, said)
		}

		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(r.sessionPoll):
		}
	}
}

// isListed reports whether claude knows session id.
func (r *Runtime) isListed(ctx context.Context, id string) (bool, error) {
	agents, err := r.agents(ctx)

	return slices.ContainsFunc(agents, func(a agent) bool { return a.ID == id }), err
}
