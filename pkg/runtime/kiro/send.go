package kiro

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// Errors wrapped by the errors SendMessage and SendFix return, next to core.ErrNotSent.
var (
	// ErrNotAsking means the worker does not wait for an answer to the question any more. It was left as it is.
	ErrNotAsking = errors.New("the worker does not wait for this answer")
	// ErrBusy means the turn of the worker has not ended: its kiro-cli runs, or one that resumes its session, as the
	// user's does. It was left as it is.
	ErrBusy = errors.New("the worker's turn has not ended")
	// ErrTooLong means the message does not fit in an argument of kiro-cli. Nothing was started.
	ErrTooLong = errors.New("the message is too long for an argument of kiro-cli")
)

const (
	// acceptWait is how long SendMessage and SendFix wait for the resumed session to take the message.
	acceptWait = time.Minute
	// maxArgument is the most bytes of a message, which is one argument of kiro-cli. Linux takes at most 131072 bytes
	// for one argument.
	maxArgument = 120_000
	// answerIntro begins the message with the user's answer, as in the Claude runtime. With it the message is never
	// taken for a flag or a command.
	answerIntro = "The user's answer to your question:\n\n"
)

// SendMessage sends the user's answer to a worker that ended its turn with a question: it starts kiro-cli chat
// --resume-id with the answer, detached in the worker's worktree, trusting the tools that resumeTrust says, and waits
// until the session takes the answer. The run writes to the end of the worker's stream, so the worker
// counts as working while it runs.
//
// It returns nil once the session took the answer. The errors wrap core.ErrNotSent when nothing was sent: also
// ErrNotAsking when the worker does anything but wait for this answer, such as a kiro-cli that runs for it (a session
// the user resumed, which is also the only way a Kiro worker waits for a permission), ErrTooLong for an answer that
// does not fit in an argument, and none of them when kiro-cli exited before it took the answer; the stream is then put
// back as it was. Any other error means the answer may have arrived.
//
//nolint:gocritic // hugeParam: the signature is core.Runtime's
func (r *Runtime) SendMessage(ctx context.Context, cmd core.SendMessage) error {
	text := answerIntro + cmd.Text
	if err := checkLength(text); err != nil {
		return err
	}

	dir, j, err := r.turnOver(ctx, cmd.ID, cmd.Worktree, ErrNotAsking)
	if err != nil {
		return fmt.Errorf("%w: %w", core.ErrNotSent, err)
	}

	if err := asking(dir, &j, &cmd); err != nil {
		return fmt.Errorf("%w: %w", core.ErrNotSent, err)
	}

	return r.deliver(ctx, dir, &j, text)
}

// SendFix sends the message of a fix to a worker whose turn ended, in the same way as SendMessage, but whatever the
// worker wrote last. The errors wrap core.ErrNotSent when nothing was sent: also ErrBusy when a kiro-cli runs for the
// worker and ErrTooLong for a message that does not fit in an argument. Any other error means the message may have
// arrived.
func (r *Runtime) SendFix(ctx context.Context, cmd core.DeliverFix) error {
	if err := checkLength(cmd.Text); err != nil {
		return err
	}

	dir, j, err := r.turnOver(ctx, cmd.ID, cmd.Worktree, ErrBusy)
	if err != nil {
		return fmt.Errorf("%w: %w", core.ErrNotSent, err)
	}

	return r.deliver(ctx, dir, &j, cmd.Text)
}

// checkLength returns an error wrapping core.ErrNotSent and ErrTooLong when text is longer than maxArgument bytes.
func checkLength(text string) error {
	if len(text) > maxArgument {
		return fmt.Errorf("%w: %w: %d bytes, at most %d", core.ErrNotSent, ErrTooLong, len(text), maxArgument)
	}

	return nil
}

// turnOver returns the job directory and the job of the worker with the session id, whose worktree is called worktree,
// or an error unless its turn ended and it can be resumed in its worktree. A kiro-cli that runs for the worker gives an
// error wrapping busy.
func (r *Runtime) turnOver(ctx context.Context, id, worktree string, busy error) (string, job, error) {
	dir, j, found, err := r.locate(id, worktree)
	if err != nil {
		return "", job{}, err
	}

	if !found {
		return "", job{}, fmt.Errorf("no job of session %s", id)
	}

	pid, ok, err := r.kiroRunsSure(ctx, dir, id, &j)

	switch {
	case err != nil:
		return "", job{}, fmt.Errorf("%w: %w", busy, err)
	case ok:
		return "", job{}, fmt.Errorf("%w: kiro-cli (pid %d) runs for session %s", busy, pid, id)
	}

	if err := r.checkWorktree(id, worktree, &j); err != nil {
		return "", job{}, err
	}

	return dir, j, nil
}

// checkWorktree returns an error unless the job j of the worker with the session id names the worktree called worktree,
// as the log of the run has it, where muster puts it, and it is there. The job is in reach of the worker, so what it
// names is used only then: the session is resumed nowhere else.
func (r *Runtime) checkWorktree(id, worktree string, j *job) error {
	want := r.worktreePath(worktree)

	if j.Worktree != worktree || !samePath(j.WorktreePath, want) {
		return fmt.Errorf("the job of session %s names the worktree %q, not %q", id, j.WorktreePath, want)
	}

	if workfiles.IsGone(want) {
		return fmt.Errorf("the worktree %s of session %s is gone", want, id)
	}

	return nil
}

// asking returns an error wrapping ErrNotAsking unless the worker of the job j in the job directory dir ended its turn
// with the question that cmd answers and nothing was written since: not its stream, and no result, which the user's
// own session writes when the user answered there.
func asking(dir string, j *job, cmd *core.SendMessage) error {
	stream := filepath.Join(dir, streamFile)

	end, finished, err := readFinish(stream, tailSize)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", stream, err)
	}

	if !finished || !end.isQuestion() {
		return fmt.Errorf("%w: session %s asks nothing", ErrNotAsking, cmd.ID)
	}

	if answered(stream, filepath.Join(jobNotes(dir, j.Issue), workfiles.ResultFile)) {
		return fmt.Errorf("%w: session %s wrote a result since", ErrNotAsking, cmd.ID)
	}

	if !cmd.AskedAt.IsZero() && !newest(stream, "").Equal(cmd.AskedAt) {
		return fmt.Errorf("%w: session %s wrote something else since", ErrNotAsking, cmd.ID)
	}

	return nil
}

// deliver starts kiro-cli chat --resume-id with text for the job j in the job directory dir, whose turn ended, and waits
// until the session takes it, see awaitTaken. kiro-cli writes to the end of the stream and of the error file of the
// job. Errors up to the start wrap core.ErrNotSent.
func (r *Runtime) deliver(ctx context.Context, dir string, j *job, text string) error {
	stream := filepath.Join(dir, streamFile)

	var before streamState

	// The run writes to the end of the error file: what is there before says nothing about it.
	if info, err := os.Stat(filepath.Join(dir, stderrFile)); err == nil {
		before.stderrSize = info.Size()
	}

	info, err := os.Stat(stream)

	switch {
	case err == nil:
		before.size, before.modTime, before.existed = info.Size(), info.ModTime(), true
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: failed to read %s: %w", core.ErrNotSent, stream, err)
	}

	before.engine, err = readEngine(stream)
	if err != nil {
		return fmt.Errorf("%w: %w", core.ErrNotSent, err)
	}

	trust, err := r.resumeTrust(j)
	if err != nil {
		return fmt.Errorf("%w: %w", core.ErrNotSent, err)
	}

	pid, err := r.resume(dir, j, before.engine, trust, text)
	if err != nil {
		return fmt.Errorf("%w: %w", core.ErrNotSent, err)
	}

	j.PID = pid

	// The run goes on either way, and it counts as the worker's by its session id.
	if err := writeJob(dir, j); err != nil {
		slog.Warn("Process id of the resumed worker not recorded", slog.Int("pid", pid), slog.Any("error", err))
	}

	return r.awaitTaken(ctx, dir, j, &before)
}

// trustPattern matches the flag of kiro-cli chat that trusts some tools, as Options.trustFlag makes it: tool names,
// @server, @server/tool and patterns, separated by commas.
var trustPattern = regexp.MustCompile(`^--trust-tools=[A-Za-z0-9_@/*?.:,-]*$`)

// resumeTrust returns the flag that trusts the tools of the resumed run of the job j: that of the settings of r, or,
// with Options.TrustFromJob, the one the job records. The job is in reach of the worker, so that one must be a flag
// that trusts tools and nothing else. A job without one, of an older muster, is not resumed then: the tools it trusts
// are not known.
func (r *Runtime) resumeTrust(j *job) (string, error) {
	if !r.opts.TrustFromJob {
		return r.opts.trustFlag(), nil
	}

	switch flag := j.TrustFlag; {
	case flag == "":
		return "", fmt.Errorf("the job of session %s does not say which tools it trusts, open the session with: %s",
			j.SessionID, NewHints(r.dir, r.gitDir).Attach(j.SessionID, j.Worktree))
	case flag == "--trust-all-tools", trustPattern.MatchString(flag):
		return flag, nil
	default:
		return "", fmt.Errorf("the job of session %s has a trust flag that is not one: %q", j.SessionID, flag)
	}
}

// samePath reports whether the paths a and b name the same place, also when one goes through a symbolic link.
func samePath(a, b string) bool {
	if a == b {
		return true
	}

	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)

	return errA == nil && errB == nil && ra == rb
}

// ErrInvalidName is wrapped by the errors of StartWorker, KeepNotes and RemoveWorker for a worktree name that is not one
// element of a path, as a damaged log of a run may give. Nothing is looked at, made or removed then.
var ErrInvalidName = errors.New("invalid worktree name")

// checkName returns an error wrapping ErrInvalidName when name is not the name of a worktree, see validName.
func checkName(name string) error {
	if !validName(name) {
		return fmt.Errorf("%w %q", ErrInvalidName, name)
	}

	return nil
}

// validName reports whether name is the name of a worktree: one element of a path that is not the directory itself.
func validName(name string) bool {
	return name != "" && name != "." && filepath.IsLocal(name) && filepath.Base(name) == name
}

// resume starts kiro-cli chat --resume-id with text for the job j in the job directory dir, detached in its worktree,
// and returns its process id. engine is the one that the worker runs on, which is named only when it is
// engineV3.
func (r *Runtime) resume(dir string, j *job, engine, trust, text string) (int, error) {
	stdout, err := os.OpenFile(filepath.Join(dir, streamFile), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return 0, fmt.Errorf("failed to open the stream file: %w", err)
	}

	defer func() { _ = stdout.Close() }()

	stderr, err := os.OpenFile(filepath.Join(dir, stderrFile), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return 0, fmt.Errorf("failed to open the error file: %w", err)
	}

	defer func() { _ = stderr.Close() }()

	// The session id comes right after --resume-id and is followed by another argument, as processes.kiro looks for it.
	args := []string{chatCommand, "--resume-id", j.SessionID, noInteractive}

	// A session stays with the engine it was started on. A worker of an older muster may run on another one.
	if engine == engineV3 {
		args = append(args, engineFlag)
	}

	args = append(args, outputFormat, streamJSON, trust, text)

	env := append(os.Environ(), jobEnv+"="+dir)

	return r.runner.Start(j.WorktreePath, args, env, stdout, stderr)
}

// streamState is what a stream was before a run was resumed, so that it can be put back.
type streamState struct {
	// modTime is when the stream was last written.
	modTime time.Time
	// engine is the engine that the worker runs on, see readEngine.
	engine string
	// size is the size of the stream.
	size int64
	// stderrSize is the size of the error file next to it.
	stderrSize int64
	// existed is false when there was no stream.
	existed bool
}

// awaitTaken waits, for up to acceptWait, until the resumed run of the job j in the job directory dir has taken its
// message, as its stream says after the size of before. It returns nil then. When the run exited without naming a
// session, or with an error before it took the message, nothing was sent: the stream is put back as before and the
// error wraps core.ErrNotSent. Any other error, of a run that exited after it loaded the session, that did not take the
// message in time or of a ctx canceled meanwhile, means the message may have arrived.
func (r *Runtime) awaitTaken(ctx context.Context, dir string, j *job, before *streamState) error {
	stream := filepath.Join(dir, streamFile)

	for until := r.now().Add(r.acceptWait); ; {
		// The stream is read after the look at the process, so that what was written just before it exited is not missed.
		// Only the run muster started counts: a session the user opened in the worktree meanwhile is not it.
		_, running := r.startedRuns(context.WithoutCancel(ctx), dir, j)

		res, err := readResumed(stream, before.size, j.SessionID)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", stream, err)
		}

		switch {
		case res.taken:
			return nil
		case !running && (!res.sessions || res.runError != "" || res.failed != ""):
			// A run that failed before the message got its id did not take it, also after it loaded the session.
			err := fmt.Errorf("%w: %w", core.ErrNotSent, notTaken(&res, filepath.Join(dir, stderrFile), before))

			return errors.Join(err, restoreStream(stream, before))
		case !running:
			return fmt.Errorf("kiro-cli exited without saying that it took the message, see %s", stream)
		case !r.now().Before(until):
			return fmt.Errorf("kiro-cli (pid %d) did not say within %s that it took the message, see %s",
				j.PID, r.acceptWait, stream)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("kiro-cli (pid %d) was started with the message: %w", j.PID, ctx.Err())
		case <-time.After(r.poll):
		}
	}
}

// notTaken returns the error for a resumed run that exited before it took its message, from what it wrote: res to the
// stream, and the file at stderr after what was there before. It wraps ErrNoEngine or ErrEngineFailed when the engine was
// named and is why.
func notTaken(res *resumed, stderr string, before *streamState) error {
	if before.engine == engineV3 && !res.sessions {
		if err := engineError(res.runError, stderr, before.stderrSize); err != nil {
			return fmt.Errorf("kiro-cli exited before it took the message: %w", err)
		}
	}

	why := cmp.Or(res.runError, finishedWith(res.failed), lastLine(stderr))

	return fmt.Errorf("kiro-cli exited before it took the message: %s", orNothing(why))
}

// finishedWith returns what a turn that finished with status says, "" for none.
func finishedWith(status string) string {
	if status == "" {
		return ""
	}

	return "the turn finished with status " + status
}

// restoreStream puts the stream at path back as before: what a run that took nothing wrote is cut off and the time of
// the stream is set back, so that the worker asks the same question as before.
func restoreStream(path string, before *streamState) error {
	if !before.existed {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("failed to remove %s: %w", path, err)
		}

		return nil
	}

	if err := os.Truncate(path, before.size); err != nil {
		return fmt.Errorf("failed to put %s back: %w", path, err)
	}

	if err := os.Chtimes(path, before.modTime, before.modTime); err != nil {
		return fmt.Errorf("failed to put the time of %s back: %w", path, err)
	}

	return nil
}
