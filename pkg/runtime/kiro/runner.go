// Package kiro implements core.Runtime with Kiro CLI. Each worker is a kiro-cli chat in non-interactive mode, started
// detached in a git worktree of its own, whose stream of JSON events and notes muster reads. Kiro CLI has no background
// sessions of its own, so muster keeps a job directory per worker in the git directory: what it started, the stream
// and the notes. docs/runtime-kiro.md says what the CLI does and how that was found out.
//
// A kiro-cli chat in non-interactive mode runs one turn and exits, and it takes no permission prompts. SendMessage and
// SendFix deliver a message by starting kiro-cli chat --resume-id with it, detached in the worker's worktree, which
// runs one more turn of the same session and writes to the end of its stream. They return nil once the session took
// the message. PrepareFix writes the details of a fix to the worker's notes and sets its result aside.
package kiro

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/proc"
)

// kiroCLI is the name of the Kiro CLI executable.
const kiroCLI = "kiro-cli"

// Arguments of every kiro-cli chat that muster starts.
const (
	// chatCommand is the command of kiro-cli that starts a chat.
	chatCommand = "chat"
	// noInteractive makes the chat run one turn and ask nobody.
	noInteractive = "--no-interactive"
	// outputFormat is the flag for the format of the output, which is streamJSON.
	outputFormat = "--output-format"
	// streamJSON is one JSON event per line.
	streamJSON = "stream-json"
	// engineFlag names the engine that muster is built on. Without it kiro-cli takes the one of the user's settings or,
	// when they name none, one that depends on the tools that are trusted.
	engineFlag = "--agent-engine=" + engineV3
	// engineV3 is that engine, also as the stream of a run names it.
	engineV3 = "v3"
)

// ErrNotFound is returned when the kiro-cli executable cannot be found.
var ErrNotFound = errors.New("kiro-cli (Kiro CLI) not found in PATH: install it from https://kiro.dev/docs/cli/ and run kiro-cli login")

// defaultCallTimeout limits a call whose context has no deadline, so that a program that hangs does not hold up a run.
const defaultCallTimeout = 2 * time.Minute

// Output is what a program wrote.
type Output struct {
	Stdout []byte
	Stderr []byte
}

// Runner runs the programs the runtime needs: kiro-cli, git and ps.
type Runner interface {
	// Run runs the program name with args in the directory dir, the current one when empty, and waits for it. The output
	// is returned on error as well. It returns an error wrapping ErrNotFound when name is kiro-cli and it is not
	// installed, and a *CommandError when the program exits with a non-zero status.
	Run(ctx context.Context, dir, name string, args []string) (Output, error)
	// Start starts kiro-cli with args in the directory dir, with the environment env, writing to stdout and stderr, and
	// returns its process id without waiting for it. The process does not get the signals of muster's terminal and goes
	// on when muster ends. It returns an error wrapping ErrNotFound when kiro-cli is not installed.
	Start(dir string, args, env []string, stdout, stderr *os.File) (int, error)
}

// CommandError is returned when a program exits with a non-zero status.
type CommandError struct {
	// Name is the program.
	Name string
	// Message is what the program wrote to standard error, or to standard output when standard error is empty.
	Message string
	// Args are the arguments the program was run with.
	Args []string
	// ExitCode is the program's exit status.
	ExitCode int
}

// newCommandError returns a *CommandError for the program name run with args that exited with exitCode after writing
// out.
func newCommandError(name string, args []string, exitCode int, out *Output) *CommandError {
	msg := cmp.Or(strings.TrimSpace(string(out.Stderr)), strings.TrimSpace(string(out.Stdout)))

	return &CommandError{Name: name, Args: args, ExitCode: exitCode, Message: msg}
}

// Error returns the message. It names the arguments up to the first flag only, so that it never holds a prompt.
func (e *CommandError) Error() string {
	name := []string{e.Name}

	for _, a := range e.Args {
		if strings.HasPrefix(a, "-") {
			break
		}

		name = append(name, a)
	}

	msg := fmt.Sprintf("%s failed (exit %d)", strings.Join(name, " "), e.ExitCode)
	if e.Message != "" {
		msg += ": " + e.Message
	}

	return msg
}

// ExecRunner runs the programs from PATH. The zero value runs "kiro-cli", and a call takes at most two minutes when
// the caller set no deadline.
type ExecRunner struct {
	// Path is the kiro-cli executable to run, "kiro-cli" when empty. Other programs are always looked up in PATH.
	Path string
	// Timeout is the longest a call of Run may take when its context has no deadline, two minutes when zero. A deadline
	// of the context is kept as it is, also when it is later.
	Timeout time.Duration
}

// path returns the executable to run for the program name.
func (r ExecRunner) path(name string) string {
	if name == kiroCLI {
		return cmp.Or(r.Path, kiroCLI)
	}

	return name
}

// Run runs a program and waits for it. See Runner. A call whose context has no deadline is stopped after Timeout. The
// program gets a process group of its own, so that Ctrl-C in the terminal reaches muster only, and the whole group is
// killed when the context ends, where the platform has process groups.
func (r ExecRunner) Run(ctx context.Context, dir, name string, args []string) (Output, error) {
	return r.run(ctx, dir, name, args, nil)
}

// RunSession runs kiro-cli with args in the directory dir and waits for it, as Run does, with the variables env, as
// NAME=value, in addition to those of muster. See SessionRunner.
func (r ExecRunner) RunSession(ctx context.Context, dir string, args, env []string) (Output, error) {
	return r.run(ctx, dir, kiroCLI, args, env)
}

// run runs the program name for Run and RunSession.
func (r ExecRunner) run(ctx context.Context, dir, name string, args, env []string) (Output, error) {
	res, f := proc.Run(ctx, proc.Command{
		Path:    r.path(name),
		Args:    args,
		Env:     env,
		Dir:     dir,
		Timeout: cmp.Or(r.Timeout, defaultCallTimeout),
		Group:   proc.GroupKilled,
	})
	out := Output{Stdout: res.Stdout, Stderr: res.Stderr}

	switch {
	case f == nil:
		return out, nil
	case f.CtxErr != nil:
		return out, fmt.Errorf("failed to run %s: %w", name, f.CtxErr)
	case f.NotFound && name == kiroCLI:
		return out, ErrNotFound
	case f.Exited:
		err := newCommandError(name, args, f.ExitCode, &out)

		return out, err
	default:
		return out, fmt.Errorf("failed to run %s: %w", name, f.Err)
	}
}

// Start starts kiro-cli in a session of its own, with no input, and returns its process id. See Runner. The process is
// waited for in the background, so that it does not stay behind as a zombie that looks alive while muster runs.
func (r ExecRunner) Start(dir string, args, env []string, stdout, stderr *os.File) (int, error) {
	//nolint:gosec,noctx // G204: the arguments are muster's own, no shell is involved; the worker outlives muster, so no context may end it
	cmd := exec.Command(r.path(kiroCLI), args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	setSession(cmd)

	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return 0, ErrNotFound
		}

		return 0, fmt.Errorf("failed to start %s: %w", kiroCLI, err)
	}

	go func() { _ = cmd.Wait() }()

	return cmd.Process.Pid, nil
}
