package kiro

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

const (
	// worktreesDir is where the worktrees of the workers are, relative to the main checkout, with "/".
	worktreesDir = ".muster/worktrees"
	// excludeLine keeps the worktrees out of the checkout's status, in the info/exclude of the git directory.
	excludeLine = ".muster/"
	// startWait is how long StartWorker waits for the session id of a worker it started.
	startWait = time.Minute
	// startTimeout limits each git command that makes a worktree.
	startTimeout = 2 * time.Minute
	// startSlack allows for the times of muster's log and of the files being rounded differently.
	startSlack = time.Second
	// jobEnv is the variable that tells a worker its job directory.
	jobEnv = "MUSTER_JOB_DIR"
)

// ErrJobLeft is wrapped by the error of StartWorker for a job directory left from an earlier worker, next to a
// *core.WorktreeExistsError for the job directory: like a worktree that is left, it concerns that issue only.
var ErrJobLeft = errors.New("a job directory is left from an earlier worker")

// StartWorker makes a worktree for the issue of cmd from the default branch of origin and starts kiro-cli chat in it,
// detached, to follow the skill for the issue. It returns once the session id is in kiro-cli's stream: that is the id
// of the worker.
//
// It returns a *core.WorktreeExistsError when the worktree is there before, or the job directory, and touches nothing
// then. It returns an
// error wrapping core.ErrStartUnknown when kiro-cli was started but gave no session id in time, or when ctx was
// canceled meanwhile: FindWorker finds it later from the job directory. Any other error means no worker runs, and what
// was made for it is removed. A cmd.Worktree that is not the name of a worktree is refused with an error wrapping
// ErrInvalidName before anything is touched. A kiro-cli that does not know or cannot run the engine of the workers gives
// an error wrapping ErrNoEngine or ErrEngineFailed.
//
//nolint:gocritic // hugeParam: the signature is core.Runtime's
func (r *Runtime) StartWorker(ctx context.Context, cmd core.StartWorker) (core.WorkerRef, error) {
	if err := checkName(cmd.Worktree); err != nil {
		return core.WorkerRef{}, err
	}

	path := r.worktreePath(cmd.Worktree)

	if _, err := os.Lstat(path); err == nil {
		return core.WorkerRef{}, core.NewWorktreeExistsError(path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return core.WorkerRef{}, fmt.Errorf("failed to check the worktree: %w", err)
	}

	jobDir := r.jobDir(cmd.Worktree)
	if !workfiles.IsGone(jobDir) {
		return core.WorkerRef{}, fmt.Errorf("%w: %w: remove %s", ErrJobLeft, core.NewWorktreeExistsError(jobDir), jobDir)
	}

	requested := r.now()

	if err := r.makeWorktree(ctx, path); err != nil {
		return core.WorkerRef{}, err
	}

	j := job{RequestedAt: requested, Worktree: cmd.Worktree, WorktreePath: path, Issue: cmd.Issue, TrustFlag: r.opts.trustFlag()}

	pid, err := r.launch(&cmd, jobDir, &j)
	if err != nil {
		return core.WorkerRef{}, errors.Join(err, r.undoStart(ctx, path, jobDir))
	}

	id, err := r.awaitSessionID(ctx, jobDir, pid, r.now().Add(r.startWait))

	switch {
	case id != "":
		j.SessionID = id
		if err := writeJob(jobDir, &j); err != nil {
			return core.WorkerRef{}, fmt.Errorf("%w: session %s: %w", core.ErrStartUnknown, id, err)
		}

		return core.WorkerRef{ID: id, SessionID: id}, nil
	case err != nil:
		return core.WorkerRef{}, fmt.Errorf("%w: %w", core.ErrStartUnknown, err)
	case r.startedRunning(context.WithoutCancel(ctx), jobDir, pid):
		return core.WorkerRef{}, fmt.Errorf("%w: kiro-cli (pid %d) gave no session id within %s, see %s",
			core.ErrStartUnknown, pid, r.startWait, filepath.Join(jobDir, streamFile))
	default:
		return core.WorkerRef{}, errors.Join(noSession(jobDir), r.undoStart(ctx, path, jobDir))
	}
}

// noSession returns the error for a kiro-cli that exited before it started a session, from what it wrote to the job
// directory jobDir. It wraps ErrNoEngine or ErrEngineFailed when the engine is why.
func noSession(jobDir string) error {
	stderr := filepath.Join(jobDir, stderrFile)

	// A stream that cannot be read only leaves the reason out.
	res, _ := readResumed(filepath.Join(jobDir, streamFile), 0, "")

	if err := engineError(res.runError, stderr, 0); err != nil {
		return fmt.Errorf("kiro-cli exited before it started a session: %w", err)
	}

	return fmt.Errorf("kiro-cli exited before it started a session: %s", orNothing(lastLine(stderr)))
}

// orNothing returns s, or a word for nothing when s is empty.
func orNothing(s string) string {
	if s == "" {
		return "it wrote nothing"
	}

	return s
}

// makeWorktree makes a detached worktree at path from the default branch of origin, fetched first, and keeps the
// worktrees out of the checkout's status. Each git command has startTimeout. A worktree that git did not finish is
// removed, path and all, so that nothing of it is left.
func (r *Runtime) makeWorktree(ctx context.Context, path string) error {
	if err := r.excludeWorktrees(); err != nil {
		return err
	}

	remote, err := r.originHead(ctx)
	if err != nil {
		return err
	}

	// originHead checked the prefix.
	branch := strings.TrimPrefix(remote, "origin/")

	if _, err := r.gitTimed(ctx, "fetch", "origin", branch); err != nil {
		return fmt.Errorf("failed to fetch %s: %w", remote, err)
	}

	if _, err := r.gitTimed(ctx, "worktree", "add", "--detach", path, remote); err != nil {
		err = fmt.Errorf("failed to make the worktree %s: %w", path, err)

		return errors.Join(err, r.undoWorktree(ctx, path))
	}

	return nil
}

// undoWorktree removes what a git worktree add that failed left at path: the directory and its record in the git
// directory. It does so also when ctx is canceled.
func (r *Runtime) undoWorktree(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), startTimeout)
	defer cancel()

	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("failed to remove the worktree %s that was not finished: %w", path, err)
	}

	if _, err := r.git(ctx, r.dir, "worktree", "prune"); err != nil {
		return fmt.Errorf("failed to prune the worktree %s that was not finished: %w", path, err)
	}

	return nil
}

// gitTimed runs git with args in the main checkout, for up to startTimeout, and returns its standard output.
func (r *Runtime) gitTimed(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()

	return r.git(ctx, r.dir, args...)
}

// excludeWorktrees adds excludeLine to the info/exclude file of the git directory, unless a line of it is that already.
func (r *Runtime) excludeWorktrees() error {
	path := filepath.Join(r.gitDir, "info", "exclude")

	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("failed to read %s: %w", path, err)
	}

	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == excludeLine {
			return nil
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("failed to make the directory of %s: %w", path, err)
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("failed to open %s: %w", path, err)
	}

	line := excludeLine + "\n"
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		line = "\n" + line
	}

	_, err = f.WriteString(line)
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}

	return nil
}

// launch makes the job directory jobDir with j in it and starts kiro-cli for cmd in the worktree of j. It records the
// process id in the job and returns it.
func (r *Runtime) launch(cmd *core.StartWorker, jobDir string, j *job) (int, error) {
	notes := jobNotes(jobDir, cmd.Issue)
	if err := os.MkdirAll(notes, 0o750); err != nil {
		return 0, fmt.Errorf("failed to make the job directory: %w", err)
	}

	if err := writeJob(jobDir, j); err != nil {
		return 0, err
	}

	stdout, err := os.OpenFile(filepath.Join(jobDir, streamFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, fmt.Errorf("failed to make the stream file: %w", err)
	}

	defer func() { _ = stdout.Close() }()

	stderr, err := os.OpenFile(filepath.Join(jobDir, stderrFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, fmt.Errorf("failed to make the error file: %w", err)
	}

	defer func() { _ = stderr.Close() }()

	args := []string{
		chatCommand, noInteractive, engineFlag, outputFormat, streamJSON, j.TrustFlag, workerPrompt(cmd, r.opts.Skill, notes),
	}

	env := append(os.Environ(), jobEnv+"="+jobDir)

	pid, err := r.runner.Start(j.WorktreePath, args, env, stdout, stderr)
	if err != nil {
		return 0, err
	}

	j.PID, j.StartedAt = pid, r.now()

	// The worker runs either way. Without its pid in the job it counts as gone once it has ended its turn.
	if err := writeJob(jobDir, j); err != nil {
		slog.Warn("Process id of the worker not recorded", slog.Int("pid", pid), slog.Any("error", err))
	}

	return pid, nil
}

// workerPrompt returns the prompt of the worker: to follow skill for the issue of cmd, what every worker is
// told about working under muster, with its notes in the directory notes, and what only Kiro needs.
func workerPrompt(cmd *core.StartWorker, skill workfiles.Skill, notes string) string {
	return workfiles.Prompt(cmd, skill) + "\n\n" + workfiles.Contract(notes) + "\n\n" +
		"Kiro: this session runs without a terminal, for one turn. When you end your turn nothing wakes you, not even a " +
		"background command that exits, so wait for commands within the turn. A tool that is not trusted is denied, and " +
		"nobody can approve it: do without it, or ask with the QUESTION: line when you can't."
}

// awaitSessionID waits until the stream in jobDir has a session id, the process pid is gone or the time until has
// passed, and returns the session id, "" when there is none. It returns ctx.Err() when ctx is canceled first.
func (r *Runtime) awaitSessionID(ctx context.Context, jobDir string, pid int, until time.Time) (string, error) {
	stream := filepath.Join(jobDir, streamFile)

	for {
		// The stream is read after the look at the process, so that an id written just before it exited is not missed.
		running := r.startedRunning(ctx, jobDir, pid)

		id, err := readSessionID(stream)
		if err != nil {
			return "", fmt.Errorf("failed to read %s: %w", stream, err)
		}

		if id != "" || !running || !r.now().Before(until) {
			return id, nil
		}

		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(r.poll):
		}
	}
}

// undoStart removes the worktree at path and the job directory jobDir of a start that failed. Nothing ran in the
// worktree but git, so it is removed by force. It is removed also when ctx is canceled.
func (r *Runtime) undoStart(ctx context.Context, path, jobDir string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), startTimeout)
	defer cancel()

	var errs []error

	if !workfiles.IsGone(path) {
		if _, err := r.git(ctx, r.dir, "worktree", "remove", "--force", path); err != nil {
			errs = append(errs, fmt.Errorf("failed to remove the worktree %s: %w", path, err))
		}
	}

	if err := os.RemoveAll(jobDir); err != nil {
		errs = append(errs, fmt.Errorf("failed to remove the job directory %s: %w", jobDir, err))
	}

	return errors.Join(errs...)
}

// FindWorker looks for the worker of a start that was cut short, from its job directory. While its kiro-cli runs, or
// may still be started, without a session id in its stream, it waits until a start begun at cmd.RequestedAt would have
// given up. It looks at least once. A job from before cmd.RequestedAt is an earlier worker's and is not it.
func (r *Runtime) FindWorker(ctx context.Context, cmd core.FindWorker) (core.WorkerRef, bool, error) {
	until := cmd.RequestedAt.Add(r.startWait)

	// A clock that was set back must not make the wait any longer.
	if limit := r.now().Add(r.startWait); until.After(limit) {
		until = limit
	}

	jobDir := r.jobDir(cmd.Worktree)

	for {
		j, err := readJob(jobDir)

		switch {
		case errors.Is(err, fs.ErrNotExist):
			return core.WorkerRef{}, false, nil
		case err != nil:
			return core.WorkerRef{}, false, err
		case j.RequestedAt.Before(cmd.RequestedAt.Add(-startSlack)):
			return core.WorkerRef{}, false, nil
		case j.SessionID != "":
			return core.WorkerRef{ID: j.SessionID, SessionID: j.SessionID}, true, nil
		}

		pid, running := r.startedRuns(ctx, jobDir, &j)

		id, err := readSessionID(filepath.Join(jobDir, streamFile))
		if err != nil {
			return core.WorkerRef{}, false, fmt.Errorf("failed to read the stream of %s: %w", jobDir, err)
		}

		if id != "" {
			j.SessionID = id

			// The id is in the stream, which is where it is read from when the job cannot be written.
			_ = writeJob(jobDir, &j)

			return core.WorkerRef{ID: id, SessionID: id}, true, nil
		}

		// A kiro-cli that was started is either running or gone. One that was not may still be.
		if j.PID != 0 && !running {
			return core.WorkerRef{}, false, nil
		}

		if !r.now().Before(until) {
			if running {
				return core.WorkerRef{}, false, fmt.Errorf("kiro-cli (pid %d) of %s runs without a session id", pid, jobDir)
			}

			return core.WorkerRef{}, false, nil
		}

		select {
		case <-ctx.Done():
			return core.WorkerRef{}, false, ctx.Err()
		case <-time.After(r.poll):
		}
	}
}

// git runs git with args in the directory dir and returns its standard output.
func (r *Runtime) git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := r.runner.Run(ctx, dir, "git", args)

	return string(out.Stdout), err
}
