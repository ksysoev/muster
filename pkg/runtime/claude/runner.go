// Package claude implements core.Runtime with background sessions of Claude Code. It runs the claude CLI and reads
// the files a session leaves behind: its transcript and its notes. docs/runtime-claude.md says what the CLI does and
// how that was found out; none of it is documented by Claude Code.
package claude

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ErrNotFound is returned when the claude executable cannot be found.
var ErrNotFound = errors.New("claude (Claude Code) not found in PATH: install it from https://docs.claude.com/en/docs/claude-code")

// pipeDelay is how long to wait for claude's output to be closed once claude has exited. The daemon it starts may
// inherit the pipes and keep them open.
const pipeDelay = 5 * time.Second

// defaultCallTimeout limits a call of claude whose context has no deadline, so that a claude that hangs does not hold up
// a run.
const defaultCallTimeout = 2 * time.Minute

// Output is what claude wrote.
type Output struct {
	Stdout []byte
	Stderr []byte
}

// Runner runs claude.
type Runner interface {
	// Run runs claude with args in the directory dir. The output is returned on error as well. It returns an error
	// wrapping ErrNotFound when claude is not installed and a *CommandError when claude exits with a non-zero status.
	Run(ctx context.Context, dir string, args ...string) (Output, error)
}

// CommandError is returned when claude exits with a non-zero status.
type CommandError struct {
	// Message is what claude wrote to standard error, or to standard output when standard error is empty.
	Message string
	// Args are the arguments claude was run with.
	Args []string
	// ExitCode is claude's exit status.
	ExitCode int
}

// newCommandError returns a *CommandError for claude run with args that exited with exitCode after writing out.
func newCommandError(args []string, exitCode int, out *Output) *CommandError {
	msg := cmp.Or(strings.TrimSpace(string(out.Stderr)), strings.TrimSpace(string(out.Stdout)))

	return &CommandError{Args: args, ExitCode: exitCode, Message: msg}
}

// Error returns the message. It names the arguments up to the first flag only, so that it never holds a prompt.
func (e *CommandError) Error() string {
	name := []string{"claude"}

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

// ExecRunner runs the claude executable. The zero value runs "claude" from PATH, for at most two minutes when the
// caller set no deadline.
type ExecRunner struct {
	// Path is the claude executable to run, "claude" when empty.
	Path string
	// Timeout is the longest a call may take when its context has no deadline, two minutes when zero. A deadline of the
	// context is kept as it is, also when it is later.
	Timeout time.Duration
}

// Run runs claude. See Runner. A call whose context has no deadline is stopped after Timeout. claude gets a process group of its own, so that Ctrl-C in the terminal reaches muster
// only and never a session that is being started.
func (r ExecRunner) Run(ctx context.Context, dir string, args ...string) (Output, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, cmp.Or(r.Timeout, defaultCallTimeout))
		defer cancel()
	}

	var stdout, stderr bytes.Buffer

	cmd := exec.CommandContext(ctx, cmp.Or(r.Path, "claude"), args...) //nolint:gosec // G204: the arguments are muster's own, no shell is involved
	cmd.Dir = dir
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = pipeDelay
	setProcessGroup(cmd)

	err := cmd.Run()
	out := Output{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}

	// ErrWaitDelay means claude itself exited with status 0 and only the pipes stayed open.
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return out, nil
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return out, fmt.Errorf("failed to run claude: %w", ctxErr)
	}

	if errors.Is(err, exec.ErrNotFound) {
		return out, ErrNotFound
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		err = newCommandError(args, exitErr.ExitCode(), &out)

		return out, err
	}

	return out, fmt.Errorf("failed to run claude: %w", err)
}
