package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ksysoev/muster/pkg/store"
)

// findCheckout returns the main checkout of the git repository the current directory belongs to, also when that is a
// linked worktree. It returns an error unless one of the repository's remotes is repo ("owner/repo") on GitHub:
// workers would work on the wrong code.
func findCheckout(ctx context.Context, repo string) (string, error) {
	hint := "run muster from a local clone of " + repo

	dir, err := mainCheckout(ctx)
	if err != nil {
		return "", fmt.Errorf("%s: %w", hint, err)
	}

	remotes, err := gitOutput(ctx, "remote", "-v")
	if err != nil {
		return "", fmt.Errorf("%s: %w", hint, err)
	}

	if !hasRemote(remotes, repo) {
		return "", fmt.Errorf("%s: no remote of %s is that repository", hint, dir)
	}

	return dir, nil
}

// mainCheckout returns the main checkout of the current directory's repository, or an error when it has none.
func mainCheckout(ctx context.Context) (string, error) {
	out, err := gitOutput(ctx, "rev-parse", "--path-format=absolute", "--is-bare-repository", "--git-dir", "--git-common-dir")
	if err != nil {
		return "", err
	}

	info := strings.Split(strings.TrimSpace(out), "\n")
	if len(info) != 3 {
		return "", errors.New("unexpected output of git rev-parse")
	}

	bare, gitDir, commonDir := info[0] == "true", info[1], info[2]
	if bare {
		return "", fmt.Errorf("%s is a bare repository", gitDir)
	}

	// Outside a linked worktree the list of worktrees is not used: for a submodule, or a git directory kept elsewhere,
	// it names the git directory and not the checkout.
	if gitDir == commonDir {
		top, err := gitOutput(ctx, "rev-parse", "--show-toplevel")

		return strings.TrimSuffix(top, "\n"), err
	}

	worktrees, err := gitOutput(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}

	// The first entry is the main checkout. Entries end with an empty line.
	first, _, _ := strings.Cut(worktrees, "\n\n")
	lines := strings.Split(strings.TrimSpace(first), "\n")

	dir, ok := strings.CutPrefix(lines[0], "worktree ")
	if !ok {
		return "", errors.New("unexpected output of git worktree list")
	}

	if slices.Contains(lines, "bare") {
		return "", fmt.Errorf("%s is a bare repository", dir)
	}

	// Here too the entry can be a git directory. git then names the checkout, or fails when it does not know it.
	top, err := gitOutput(ctx, "-C", dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("cannot find the main checkout, run muster from there: %w", err)
	}

	return strings.TrimSuffix(top, "\n"), nil
}

// gitCommonDir returns the git directory that the checkout dir shares with its linked worktrees.
func gitCommonDir(ctx context.Context, dir string) (string, error) {
	out, err := gitOutput(ctx, "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("failed to find the git directory of %s: %w", dir, err)
	}

	return strings.TrimSuffix(out, "\n"), nil
}

// hasRemote reports whether remotes, the output of git remote -v, has a URL of repo on GitHub.
func hasRemote(remotes, repo string) bool {
	for line := range strings.Lines(remotes) {
		// A line is "name<tab>url (fetch)".
		_, rest, _ := strings.Cut(strings.TrimSpace(line), "\t")
		remote, _, _ := strings.Cut(rest, " ")

		if got, err := parseRemoteURL(remote); err == nil && strings.EqualFold(got, repo) {
			return true
		}

		if got, ok := sshRemoteRepo(remote); ok && strings.EqualFold(got, repo) {
			return true
		}
	}

	return false
}

// sshRemoteRepo returns the "owner/repo" of a remote reached over SSH: [user@]host:owner/repo(.git) or
// ssh://[user@]host/owner/repo(.git). The host must look like an alias for GitHub from the user's SSH configuration.
func sshRemoteRepo(remote string) (string, bool) {
	var host, path string

	if u, err := url.Parse(remote); err == nil && u.Scheme == "ssh" {
		host, path = u.Hostname(), u.Path
	} else {
		var ok bool

		host, path, ok = strings.Cut(remote, ":")
		if !ok || strings.Contains(host, "/") || strings.HasPrefix(path, "//") {
			return "", false
		}

		host = host[strings.LastIndex(host, "@")+1:]
	}

	if !maybeGitHubAlias(host) {
		return "", false
	}

	repo, err := parseRepo(strings.Trim(path, "/"))

	return repo, err == nil
}

// maybeGitHubAlias reports whether an SSH host can be an alias for GitHub. A name with a dot is a real host, such as
// gitlab.com, unless it says github, as in github.com-work.
func maybeGitHubAlias(host string) bool {
	return !strings.Contains(host, ".") || strings.Contains(strings.ToLower(host), "github")
}

// gitOutput runs git with args in the current directory and returns its output. The error holds git's message.
func gitOutput(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err == nil {
		return string(out), nil
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
			err = fmt.Errorf("%w: %s", err, msg)
		}
	}

	return "", fmt.Errorf("git %s: %w", args[0], err)
}

// bindCheckout settles which checkout the run belongs to when "muster run" in the checkout dir resumes or starts the
// run of repo whose log recorded bound, and returns the checkout to record. A run without a recorded checkout is
// adopted by dir. One bound to another checkout that is still a clone of repo is refused. One whose checkout is gone
// moves to dir, and movedFrom is the checkout it left.
func bindCheckout(ctx context.Context, dir, repo, bound string) (checkout, movedFrom string, err error) {
	if err := checkBound(ctx, dir, repo, bound); err != nil {
		return "", "", err
	}

	if bound != "" && !samePath(bound, dir) {
		movedFrom = bound
	}

	return dir, movedFrom, nil
}

// checkBound returns an error that names the checkout bound unless the run may go on in dir: bound is empty, is dir, or
// is not a clone of repo any more.
func checkBound(ctx context.Context, dir, repo, bound string) error {
	if bound == "" || samePath(bound, dir) || !isCloneOf(ctx, bound, repo) {
		return nil
	}

	return fmt.Errorf("this run belongs to the checkout %s, not to %s: run muster from there", cleanText(bound), dir)
}

// samePath reports whether a and b name the same directory, also through symbolic links.
func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}

	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)

	return errA == nil && errB == nil && ra == rb
}

// isCloneOf reports whether dir exists and is the top of a git checkout that has a remote of repo.
func isCloneOf(ctx context.Context, dir, repo string) bool {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return false
	}

	top, err := gitOutput(ctx, "-C", dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return unreadable(ctx, err)
	}

	if !samePath(strings.TrimSuffix(top, "\n"), dir) {
		return false
	}

	remotes, err := gitOutput(ctx, "-C", dir, "remote", "-v")
	if err != nil {
		return unreadable(ctx, err)
	}

	return hasRemote(remotes, repo)
}

// unreadable reports whether a failed git call says nothing about the checkout: the run was interrupted, or git refuses
// to read a directory of another owner. The checkout then counts as still there, so that a run is never taken over
// because of a check that failed.
func unreadable(ctx context.Context, err error) bool {
	return ctx.Err() != nil || strings.Contains(err.Error(), "dubious ownership")
}

// recordedCheckout returns the checkout that the log in the run directory runDir recorded, read without opening the
// log for writing. It is empty when there is none, or when the log cannot be read: the check after the log is opened
// decides then.
func recordedCheckout(runDir string) string {
	events, err := store.Load(filepath.Join(runDir, store.LogFile))
	if err != nil {
		return ""
	}

	state, err := replay(events)
	if err != nil {
		return ""
	}

	return state.Run.Config.Checkout
}
