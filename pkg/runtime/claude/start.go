package claude

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// Errors wrapped by the errors StartWorker returns.
var (
	// ErrNotTrusted means Claude Code was never told to trust the checkout.
	ErrNotTrusted = errors.New("workspace not trusted")
	// ErrNoSession means claude reported success but no session was found.
	ErrNoSession = errors.New("no session found after claude --bg")
)

const (
	// startTimeout limits the launch of a worker, which includes making its worktree.
	startTimeout = 2 * time.Minute
	// startSlack allows for the times of claude and of muster's log being rounded differently.
	startSlack = time.Second
)

// backgroundedPattern matches the line claude --bg prints: "backgrounded · <id> · <name>".
var backgroundedPattern = regexp.MustCompile(`backgrounded · ([A-Za-z0-9_-]+)`)

// StartWorker starts a background session that runs /implement-issue on the issue of cmd, in a new worktree, and
// returns it. If claude fails or prints no session id, the session is looked up before giving up.
//
// It returns a *core.WorktreeExistsError when the worktree is there already. With cmd.Recover it first waits for a
// session in it, because the claude of the process that was cut short may still be starting one. It returns errors
// wrapping ErrNotFound and ErrNotTrusted when claude is not installed or does not trust the checkout, and
// core.ErrStartUnknown when a session may exist but the sessions cannot be listed.
//
//nolint:gocritic // hugeParam: the signature is core.Runtime's
func (r *Runtime) StartWorker(ctx context.Context, cmd core.StartWorker) (core.WorkerRef, error) {
	path := r.worktreePath(cmd.Worktree)

	if _, err := os.Lstat(path); err == nil {
		if cmd.Recover {
			return r.awaitWorker(ctx, &cmd, path)
		}

		return core.WorkerRef{}, core.NewWorktreeExistsError(path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return core.WorkerRef{}, fmt.Errorf("failed to check the worktree: %w", err)
	}

	cmd.RequestedAt = r.now()

	out, err := r.launch(ctx, &cmd)
	text := string(out.Stdout) + "\n" + string(out.Stderr)

	if m := backgroundedPattern.FindStringSubmatch(text); err == nil && m != nil {
		return core.WorkerRef{ID: m[1]}, nil
	}

	if errors.Is(err, ErrNotFound) {
		return core.WorkerRef{}, err
	}

	if strings.Contains(text, "Workspace not trusted") {
		return core.WorkerRef{}, fmt.Errorf("%w: run `claude` in %s once and accept the trust prompt", ErrNotTrusted, r.dir)
	}

	if err == nil {
		err = fmt.Errorf("%w: %s", ErrNoSession, strings.TrimSpace(text))
	}

	ref, ok, ferr := r.FindWorker(ctx, cmd)
	if ferr != nil {
		return core.WorkerRef{}, fmt.Errorf("%w: %w: %w", core.ErrStartUnknown, err, ferr)
	}

	if ok {
		return ref, nil
	}

	return core.WorkerRef{}, err
}

// awaitWorker looks for the session of cmd, whose worktree at path exists, until it shows up or worktreeWait is over.
func (r *Runtime) awaitWorker(ctx context.Context, cmd *core.StartWorker, path string) (core.WorkerRef, error) {
	// Not a deadline of ctx: that would cut a call to claude short and look like sessions that cannot be listed.
	over := time.After(r.worktreeWait)

	for {
		ref, ok, err := r.FindWorker(ctx, *cmd)

		switch {
		case ok:
			return ref, nil
		case err != nil:
			return core.WorkerRef{}, fmt.Errorf("%w: worktree %s exists: %w", core.ErrStartUnknown, path, err)
		}

		select {
		case <-ctx.Done():
			return core.WorkerRef{}, fmt.Errorf("%w: worktree %s exists: %w", core.ErrStartUnknown, path, ctx.Err())
		case <-over:
			return core.WorkerRef{}, core.NewWorktreeExistsError(path)
		case <-time.After(r.worktreePoll):
		}
	}
}

// launch runs claude --bg for cmd.
func (r *Runtime) launch(ctx context.Context, cmd *core.StartWorker) (Output, error) {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()

	return r.runner.Run(ctx, r.dir,
		"--bg", "--worktree", cmd.Worktree, "--name", cmd.Name, "--permission-mode", cmd.PermissionMode,
		"--append-system-prompt", workerNote(cmd.Issue), workerPrompt(cmd))
}

// workerPrompt returns the prompt of the worker: the skill, the issue and the review rounds when they are set.
func workerPrompt(cmd *core.StartWorker) string {
	prompt := "/implement-issue https://github.com/" + cmd.Repo + "/issues/" + strconv.Itoa(cmd.Issue)
	if cmd.Rounds != nil {
		prompt += " " + strconv.Itoa(*cmd.Rounds)
	}

	return prompt
}

// workerNote returns what a worker is told about working under muster. The question line and the place of the notes
// are what ObserveWorkers looks for.
func workerNote(issue int) string {
	return "You are a worker in a muster run. muster watches this session and tells the user when you need them. " +
		"When you need input from the user, don't use the AskUserQuestion tool: write the question as your final message, " +
		"starting with the line QUESTION: (then what you need decided, the options, your recommendation first), " +
		"and end your turn. The answer arrives as a new message; take it as the user's answer and continue. " +
		"Permission prompts are handled by the user as usual. " +
		"Keep your /implement-issue notes (NOTES) in $CLAUDE_JOB_DIR/tmp/implement-issue/" + strconv.Itoa(issue) +
		", written as its absolute path: muster reads brief.md, plan.md, log.md and result.md there."
}

// FindWorker returns the newest background session with the name of cmd that was started at or after
// cmd.RequestedAt in the worker's worktree or, as stopped sessions are listed, in the main checkout.
//
//nolint:gocritic // hugeParam: the signature is core.Runtime's
func (r *Runtime) FindWorker(ctx context.Context, cmd core.StartWorker) (core.WorkerRef, bool, error) {
	agents, err := r.agents(ctx)
	if err != nil {
		return core.WorkerRef{}, false, err
	}

	dir := resolvePath(r.dir)
	worktree := filepath.Join(dir, ".claude", "worktrees", cmd.Worktree)
	since := cmd.RequestedAt.Add(-startSlack).UnixMilli()

	var found *agent

	for i := range agents {
		a := &agents[i]
		if a.ID == "" || a.Kind != "background" || a.Name != cmd.Name || a.StartedAt < since {
			continue
		}

		if cwd := resolvePath(a.Cwd); cwd != dir && cwd != worktree {
			continue
		}

		if found == nil || a.StartedAt > found.StartedAt {
			found = a
		}
	}

	if found == nil {
		return core.WorkerRef{}, false, nil
	}

	return core.WorkerRef{ID: found.ID, SessionID: found.SessionID}, true, nil
}

// resolvePath resolves the symlinks in path. Of a path that is gone, the part that still exists is resolved.
func resolvePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}

	parent := filepath.Dir(path)
	if parent == path {
		return path
	}

	return filepath.Join(resolvePath(parent), filepath.Base(path))
}
