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
	// ErrNoDefaultBranch means the checkout does not know the default branch of origin, from which the worktrees of the
	// workers are made.
	ErrNoDefaultBranch = errors.New("origin has no default branch here: run git remote set-head origin --auto")
)

// preflightTimeout limits each call of kiro-cli made by the checks.
const preflightTimeout = 30 * time.Second

// billingReminder is printed when a new run starts.
const billingReminder = "Reminder: Kiro workers use the credits of your Kiro plan."

// userHome returns the user's home directory.
func userHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to find the home directory: %w", err)
	}

	return home, nil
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
// .agents/skills of the home directory, or of the default branch of origin, from which the worktrees of the workers are
// made. A skill that is in the checkout but not on that branch is not offered to the workers, and the error says to
// commit and push it. It returns an error wrapping ErrNoDefaultBranch first when the checkout does not know that
// branch: no worker could start then.
func (r *Runtime) CheckSkill() error {
	ctx, cancel := context.WithTimeout(context.Background(), preflightTimeout)
	defer cancel()

	branch, err := r.originHead(ctx)
	if err != nil {
		return err
	}

	var userRoots []string

	if home, err := r.home(); err == nil {
		userRoots = []string{filepath.Join(home, ".kiro", "skills"), filepath.Join(home, ".agents", "skills")}
	}

	for _, root := range userRoots {
		if isFile(filepath.Join(root, skillName, "SKILL.md")) {
			return nil
		}
	}

	var checkoutOnly []string

	for _, root := range workspaceSkills {
		rel := root + "/" + skillName + "/SKILL.md"

		if _, err := r.git(ctx, r.dir, "cat-file", "-e", branch+":"+rel); err == nil {
			return nil
		}

		if path := filepath.Join(r.dir, filepath.FromSlash(rel)); isFile(path) {
			checkoutOnly = append(checkoutOnly, path)
		}
	}

	err = fmt.Errorf("%w: install it as %s/SKILL.md in one of %s, or commit it in %s and push it to the default "+
		"branch of origin", ErrNoSkill, skillName, strings.Join(userRoots, ", "), strings.Join(workspaceSkills, " or "))

	if len(checkoutOnly) > 0 {
		err = fmt.Errorf("%w (%s is only in the checkout, and workers run in worktrees made from the default branch)",
			err, strings.Join(checkoutOnly, ", "))
	}

	return err
}

// workspaceSkills are the directories of a repository, relative to its root and with "/", where Kiro finds skills.
var workspaceSkills = []string{".kiro/skills", ".agents/skills"}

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

// isFile reports whether path is a regular file.
func isFile(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.Mode().IsRegular()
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
