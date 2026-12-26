package kiro

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// Errors wrapped by the errors of the checks before a run.
var (
	// ErrNotLoggedIn means kiro-cli has no login.
	ErrNotLoggedIn = errors.New("kiro-cli is not logged in: run kiro-cli login")
	// ErrNoDefaultBranch means the checkout does not know the default branch of origin, from which the worktrees of the
	// workers are made.
	ErrNoDefaultBranch = errors.New("origin has no default branch here: run git remote set-head origin --auto")
)

// preflightTimeout limits each call of kiro-cli made by the checks.
const preflightTimeout = 30 * time.Second

// billingReminder is printed when a new run starts.
const billingReminder = "Reminder: Kiro workers use the credits of your Kiro plan."

// CheckAgents returns an error when kiro-cli is not installed, wrapping ErrNotFound, or not logged in, wrapping
// ErrNotLoggedIn: workers could not start then.
func (r *Runtime) CheckAgents(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()

	if _, err := r.runner.Run(ctx, r.dir, kiroCLI, []string{"--version"}); err != nil {
		if errors.Is(err, ErrNotFound) {
			return err
		}

		return fmt.Errorf("kiro-cli does not work: %w", err)
	}

	out, err := r.runner.Run(ctx, r.dir, kiroCLI, []string{"whoami"})

	var exitErr *CommandError

	switch {
	case errors.As(err, &exitErr):
		return fmt.Errorf("%w (%s)", ErrNotLoggedIn, exitErr.Message)
	case err != nil:
		return fmt.Errorf("failed to read the kiro-cli login: %w", err)
	case strings.Contains(string(out.Stdout)+string(out.Stderr), "Not logged in"):
		return ErrNotLoggedIn
	default:
		return nil
	}
}

// CheckWorktrees returns an error wrapping ErrNoDefaultBranch when the checkout does not know the default branch of
// origin, from which the worktrees of the workers are made. muster makes them itself, so no hook can move them.
func (r *Runtime) CheckWorktrees(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()

	_, err := r.originHead(ctx)

	return err
}

// originHead returns the default branch of origin as it was last fetched, such as origin/main. It returns an error
// wrapping ErrNoDefaultBranch when it is not known.
func (r *Runtime) originHead(ctx context.Context) (string, error) {
	out, err := r.gitTimed(ctx, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNoDefaultBranch, err)
	}

	remote := strings.TrimSpace(out)
	if branch, ok := strings.CutPrefix(remote, "origin/"); !ok || branch == "" {
		return "", fmt.Errorf("%w: it is %q", ErrNoDefaultBranch, remote)
	}

	return remote, nil
}

// Billing returns the reminder that Kiro workers use the credits of the user's Kiro plan. Nothing is metered outside
// the plan, so there is nothing to warn about or agree to.
func (*Runtime) Billing(_ context.Context, _ time.Time) (core.Billing, error) {
	return core.Billing{Reminder: billingReminder}, nil
}
