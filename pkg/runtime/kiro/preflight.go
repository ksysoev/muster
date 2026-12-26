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
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// Errors wrapped by the errors of the checks before a run.
var (
	// ErrNotLoggedIn means kiro-cli has no login.
	ErrNotLoggedIn = errors.New("kiro-cli is not logged in: run kiro-cli login")
	// ErrNoSkill means Kiro does not offer a skill to the workers.
	ErrNoSkill = errors.New("skill not found for Kiro")
	// ErrNoDefaultBranch means the checkout does not know the default branch of origin, from which the worktrees of the
	// workers are made.
	ErrNoDefaultBranch = errors.New("origin has no default branch here: run git remote set-head origin --auto")
)

// preflightTimeout limits each call of kiro-cli made by the checks.
const preflightTimeout = 30 * time.Second

// billingReminder is printed when a new run starts.
const billingReminder = "Reminder: Kiro workers use the credits of your Kiro plan."

// CheckAgents returns an error when kiro-cli is not installed, wrapping ErrNotFound, does not know the engine of the
// workers, wrapping ErrNoEngine, or is not logged in, wrapping ErrNotLoggedIn: workers could not start then. Whether the
// engine works shows only when a worker is started.
func (r *Runtime) CheckAgents(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()

	if _, err := r.runner.Run(ctx, r.dir, kiroCLI, []string{"--version"}); err != nil {
		if errors.Is(err, ErrNotFound) {
			return err
		}

		return fmt.Errorf("kiro-cli does not work: %w", err)
	}

	var exitErr *CommandError

	// With --help nothing is started: kiro-cli only reads its arguments, and refuses those that it does not know.
	_, err := r.runner.Run(ctx, r.dir, kiroCLI, []string{chatCommand, engineFlag, "--help"})

	switch {
	case errors.As(err, &exitErr) && refusesEngine(exitErr.Message):
		why, _, _ := strings.Cut(exitErr.Message, "\n")

		return fmt.Errorf("%w (%s)", ErrNoEngine, clean(why))
	case err != nil:
		return fmt.Errorf("failed to check that kiro-cli knows its %s engine: %w", engineV3, err)
	}

	out, err := r.runner.Run(ctx, r.dir, kiroCLI, []string{"whoami"})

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

// repoSkillRoots returns the directories where Kiro finds skills in a repository, with "/". They are the same in the home
// directory of the user.
func repoSkillRoots() []string { return []string{".kiro/skills", ".agents/skills"} }

// userSkillRoots returns the directories where Kiro finds the skills of the user.
func userSkillRoots() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("failed to find the home directory: %w", err)
	}

	return inDir(home, repoSkillRoots()), nil
}

// inDir returns the paths roots, which have "/", in the directory dir.
func inDir(dir string, roots []string) []string {
	paths := make([]string, 0, len(roots))
	for _, root := range roots {
		paths = append(paths, filepath.Join(dir, filepath.FromSlash(root)))
	}

	return paths
}

// findSkill returns the path of the file of the skill called name in the first of roots that has it, empty for none.
func findSkill(roots []string, name string) string {
	for _, root := range roots {
		if workfiles.HasSkill(root, name) {
			return filepath.Join(root, name, workfiles.SkillFile)
		}
	}

	return ""
}

// CheckSkill returns an error wrapping ErrNoSkill, which names the places it looked in, unless Kiro offers the skill
// called name to the workers: from .kiro/skills or .agents/skills of the home directory, or of the default branch of
// origin as it was last fetched, from which the worktrees of the workers are made. Links that are committed there are
// followed, as Kiro does. The error names one that leads out of the repository or to nothing. A skill that is in the
// checkout but not on that branch is not offered to them, and the error says so. When that branch is not known the error wraps
// ErrNoDefaultBranch too.
func (r *Runtime) CheckSkill(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()

	userRoots, err := userSkillRoots()
	if err != nil {
		return err
	}

	if findSkill(userRoots, name) != "" {
		return nil
	}

	roots := repoSkillRoots()
	file := name + "/" + workfiles.SkillFile

	missing := fmt.Errorf("%w: there is no %s in %s", ErrNoSkill, file, strings.Join(userRoots, " or "))

	branch, err := r.originHead(ctx)
	if err != nil {
		return fmt.Errorf("%w, and the repository was not searched: %w", missing, err)
	}

	found, linkErrs, err := r.searchCommitted(ctx, branch, file)
	if err != nil {
		return fmt.Errorf("%w, and the repository was not searched: %w", missing, err)
	}

	if found {
		return nil
	}

	missing = fmt.Errorf("%w, nor in %s of %s as last fetched (git fetch origin updates it)", missing, strings.Join(roots, " or "), branch)

	var checkoutOnly []string

	for _, root := range roots {
		linkErr := linkErrs[root]
		if linkErr != nil {
			missing = fmt.Errorf("%w; on %s %w", missing, branch, linkErr)
		}

		if linkErr != nil && linkErr.outside {
			// Pushing does not help, also when the link leads to the skill on this machine.
			missing = fmt.Errorf("%w: link to a place inside it, or give the path of the skill file instead of its name", missing)

			continue
		}

		if dir := filepath.Join(r.dir, filepath.FromSlash(root)); workfiles.HasSkill(dir, name) {
			checkoutOnly = append(checkoutOnly, filepath.Join(dir, filepath.FromSlash(file)))
		}
	}

	if len(checkoutOnly) > 0 {
		return fmt.Errorf("%w (%s is only in the checkout, and the workers run in worktrees made from %s: commit it and push it there)",
			missing, strings.Join(checkoutOnly, ", "), branch)
	}

	return missing
}

// searchCommitted reports whether one of repoSkillRoots has file on branch, also through links. When none has, linkErrs
// has the link that is to blame for each root where one is.
func (r *Runtime) searchCommitted(ctx context.Context, branch, file string) (found bool, linkErrs map[string]*linkError, err error) {
	git := func(ctx context.Context, args ...string) (string, error) { return r.git(ctx, r.dir, args...) }
	linkErrs = make(map[string]*linkError)

	for _, root := range repoSkillRoots() {
		_, err := committedFile(ctx, git, branch, root+"/"+file)

		var linkErr *linkError

		switch {
		case err == nil:
			return true, nil, nil
		case errors.As(err, &linkErr):
			linkErrs[root] = linkErr
		case !errors.Is(err, errNotCommitted):
			return false, nil, err
		}
	}

	return false, linkErrs, nil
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
