package kiro

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// skillName is the skill every worker runs.
const skillName = "implement-issue"

// Errors wrapped by the errors of the checks before a run.
var (
	// ErrNotLoggedIn means kiro-cli has no login.
	ErrNotLoggedIn = errors.New("kiro-cli is not logged in: run kiro-cli login")
	// ErrNoSkill means Kiro does not offer the implement-issue skill.
	ErrNoSkill = errors.New("skill " + skillName + " not found for Kiro")
)

// preflightTimeout limits each call of kiro-cli made by the checks.
const preflightTimeout = 30 * time.Second

// billingReminder is printed when a new run starts.
const billingReminder = "Reminder: Kiro workers use the credits of your Kiro plan."

// userHome returns the user's home directory.
func userHome() (string, error) {
	return os.UserHomeDir()
}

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

// CheckSkill returns an error wrapping ErrNoSkill unless Kiro offers the implement-issue skill: in .kiro/skills or
// .agents/skills of the checkout, or of the home directory.
func (r *Runtime) CheckSkill() error {
	roots := []string{filepath.Join(r.dir, ".kiro", "skills"), filepath.Join(r.dir, ".agents", "skills")}

	if home, err := r.home(); err == nil {
		roots = append(roots, filepath.Join(home, ".kiro", "skills"), filepath.Join(home, ".agents", "skills"))
	}

	for _, root := range roots {
		if info, err := os.Stat(filepath.Join(root, skillName, "SKILL.md")); err == nil && info.Mode().IsRegular() {
			return nil
		}
	}

	return fmt.Errorf("%w: install it as %s/SKILL.md in one of %s", ErrNoSkill, skillName, strings.Join(roots, ", "))
}

// CheckWorktreeHook returns nil: muster makes the worktrees of Kiro workers itself, so no hook can move them.
func (*Runtime) CheckWorktreeHook() error {
	return nil
}

// Billing returns the reminder that Kiro workers use the credits of the user's Kiro plan. Nothing is metered outside
// the plan, so there is nothing to warn about or agree to.
func (*Runtime) Billing(_ context.Context, _ time.Time) (core.Billing, error) {
	return core.Billing{Reminder: billingReminder}, nil
}
