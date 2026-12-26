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
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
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
	// launchGrace is how long a session may take to show up after a launch that gave no clear answer.
	launchGrace = 30 * time.Second
	// startSlack allows for the times of claude and of muster's log being rounded differently.
	startSlack = time.Second
)

// backgroundedPattern matches the line claude --bg prints: "backgrounded · <id> · <name>".
var backgroundedPattern = regexp.MustCompile(`backgrounded · ([A-Za-z0-9_-]+)`)

// StartWorker starts a background session that follows the skill for the issue of cmd, in a new worktree, and returns
// it. If claude fails or prints no session id, the session is looked for before giving up: for a while when it may still
// show up, once when claude refused clearly.
//
// It returns a *core.WorktreeExistsError when the worktree is there before the launch, and errors wrapping ErrNotFound
// and ErrNotTrusted when claude is not installed or does not trust the checkout. It returns an error wrapping
// core.ErrStartUnknown when the sessions cannot be listed or when claude made the worktree but no session is found.
//
//nolint:gocritic // hugeParam: the signature is core.Runtime's
func (r *Runtime) StartWorker(ctx context.Context, cmd core.StartWorker) (core.WorkerRef, error) {
	path := r.worktreePath(cmd.Worktree)

	if _, err := os.Lstat(path); err == nil {
		return core.WorkerRef{}, core.NewWorktreeExistsError(path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return core.WorkerRef{}, fmt.Errorf("failed to check the worktree: %w", err)
	}

	find := core.FindWorker{Issue: cmd.Issue, Name: cmd.Name, Worktree: cmd.Worktree, RequestedAt: r.now()}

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

	until := r.now()

	var refused *CommandError
	if !errors.As(err, &refused) || !isGone(path) {
		until = until.Add(launchGrace)
	}

	if err == nil {
		err = fmt.Errorf("%w: %s", ErrNoSession, strings.TrimSpace(text))
	}

	ref, ok, ferr := r.awaitSession(ctx, &find, until)

	switch {
	case ferr != nil:
		return core.WorkerRef{}, fmt.Errorf("%w: %w: %w", core.ErrStartUnknown, err, ferr)
	case ok:
		return ref, nil
	case !isGone(path):
		return core.WorkerRef{}, fmt.Errorf("%w: worktree %s was made: %w", core.ErrStartUnknown, path, err)
	default:
		return core.WorkerRef{}, err
	}
}

// isGone reports whether there is surely nothing at path.
func isGone(path string) bool {
	_, err := os.Lstat(path)

	return errors.Is(err, fs.ErrNotExist)
}

// launch runs claude --bg for cmd.
func (r *Runtime) launch(ctx context.Context, cmd *core.StartWorker) (Output, error) {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()

	args := []string{"--bg", "--worktree", cmd.Worktree, "--name", cmd.Name, "--permission-mode", cmd.PermissionMode}

	// Claude Code finds and reads an installed skill itself.
	if r.skill.Name == "" {
		args = append(args, "--allowedTools="+readRule(r.skill.File))
	}

	return r.runner.Run(ctx, r.dir,
		append(args, "--append-system-prompt", workerNote(cmd.Issue), workfiles.Prompt(cmd, r.skill))...)
}

// readRule returns the permission rule that lets a worker read the skill file at the path file without asking, in every
// permission mode: it is outside its worktree. A file named SKILL.md has a directory of its own, whose other files the
// rule covers too. Any other file may be next to files that have nothing to do with it, so the rule is for it alone.
// A path in a rule is absolute when it begins with two slashes.
func readRule(file string) string {
	if filepath.Base(file) == skillFile {
		return "Read(/" + filepath.ToSlash(filepath.Dir(file)) + "/**)"
	}

	return "Read(/" + filepath.ToSlash(file) + ")"
}

// workerNote returns what a worker is told about working under muster: the contract for every agent, then what only
// Claude Code needs. The job directory is not known before the session is started, so the worker looks it up.
func workerNote(issue int) string {
	return workfiles.Contract("$CLAUDE_JOB_DIR/tmp/"+skillNotes+"/"+strconv.Itoa(issue)) + "\n\n" +
		"Claude Code: don't use the AskUserQuestion tool, ask with the QUESTION: line. " +
		"Permission prompts are handled by the user as usual. " +
		"Read $CLAUDE_JOB_DIR with a plain echo and write the path out in every command and tool call. If it is empty, use the " +
		"job directory that your system prompt names, and if there is none, ask: muster finds no notes elsewhere. A session in a worktree " +
		"may not write its notes elsewhere, and it refuses compound commands with $(git rev-parse ...) or a cd to the notes in " +
		"them. Make the directory with a plain mkdir -p and write the notes with the Write and Edit tools. " +
		"The Bash tool stops a foreground command after at most 10 minutes: run a longer one with run_in_background, " +
		"which wakes you when it exits."
}

// FindWorker looks for the session of a start that was cut short. The claude of a muster that was killed may still be
// starting it, so it keeps looking until a launch begun at cmd.RequestedAt would have timed out. It looks at least once.
func (r *Runtime) FindWorker(ctx context.Context, cmd core.FindWorker) (core.WorkerRef, bool, error) {
	until := cmd.RequestedAt.Add(startTimeout)

	// A clock that was set back must not make the wait any longer.
	if limit := r.now().Add(startTimeout); until.After(limit) {
		until = limit
	}

	return r.awaitSession(ctx, &cmd, until)
}

// awaitSession looks for the session of cmd until it shows up or the time until has passed.
func (r *Runtime) awaitSession(ctx context.Context, cmd *core.FindWorker, until time.Time) (core.WorkerRef, bool, error) {
	for {
		ref, ok, err := r.findSession(ctx, cmd)
		if err != nil || ok || !r.now().Before(until) {
			return ref, ok, err
		}

		select {
		case <-ctx.Done():
			return core.WorkerRef{}, false, ctx.Err()
		case <-time.After(r.sessionPoll):
		}
	}
}

// findSession returns the newest background session with the name of cmd that was started at or after
// cmd.RequestedAt in the worker's worktree or, as stopped sessions are listed, in the main checkout.
func (r *Runtime) findSession(ctx context.Context, cmd *core.FindWorker) (core.WorkerRef, bool, error) {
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
