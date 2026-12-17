// Package github implements core.Tracker on top of the GitHub CLI, gh. It reaches GitHub only by running gh, so it
// uses whatever account and host gh is logged in to, and it reports facts only: statuses are derived in core.
package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ErrGHNotFound is returned when the gh executable cannot be found.
var ErrGHNotFound = errors.New("gh (GitHub CLI) not found in PATH: install it from https://cli.github.com")

// Runner runs gh.
type Runner interface {
	// Run runs gh with args and returns what it wrote to standard output. It returns an error wrapping
	// ErrGHNotFound when gh is not installed and a *CommandError when gh exits with a non-zero status.
	Run(ctx context.Context, args ...string) ([]byte, error)
}

// CommandError is returned when gh exits with a non-zero status.
type CommandError struct {
	// Stderr is what gh wrote to standard error, without surrounding white space.
	Stderr string
	// Args are the arguments gh was run with.
	Args []string
	// ExitCode is gh's exit status.
	ExitCode int
}

// newCommandError returns a *CommandError for gh run with args that exited with exitCode after writing stderr.
func newCommandError(args []string, exitCode int, stderr string) *CommandError {
	return &CommandError{Args: args, ExitCode: exitCode, Stderr: strings.TrimSpace(stderr)}
}

// Error returns the message, naming the gh command (its arguments up to the first flag), the exit status and what
// gh wrote to standard error.
func (e *CommandError) Error() string {
	name := []string{"gh"}

	for _, a := range e.Args {
		if strings.HasPrefix(a, "-") {
			break
		}

		name = append(name, a)
	}

	msg := fmt.Sprintf("%s failed (exit %d)", strings.Join(name, " "), e.ExitCode)
	if e.Stderr != "" {
		msg += ": " + e.Stderr
	}

	return msg
}

// callTimeout limits one call of gh, so that a connection that hangs does not hold up a run.
const callTimeout = time.Minute

// pipeDelay is how long to wait for gh's output to be closed once gh has exited or was stopped. A program that it started
// may inherit the pipes and keep them open.
const pipeDelay = 5 * time.Second

// ExecRunner runs the gh executable. No call takes longer than a minute. The zero value runs "gh" from PATH.
type ExecRunner struct {
	// Path is the gh executable to run, "gh" when empty.
	Path string
}

// Run runs gh with args and returns its standard output. See Runner. gh gets a process group of its own, so that Ctrl-C in
// the terminal reaches muster only and never cuts a merge short.
func (r ExecRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	path := r.Path
	if path == "" {
		path = "gh"
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	var stderr bytes.Buffer

	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stderr = &stderr
	cmd.WaitDelay = pipeDelay
	setProcessGroup(cmd)

	out, err := cmd.Output()

	// ErrWaitDelay means gh itself exited with status 0 and only the pipes stayed open.
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return out, nil
	}

	if errors.Is(err, exec.ErrNotFound) {
		return nil, ErrGHNotFound
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && ctx.Err() == nil {
		return nil, newCommandError(args, exitErr.ExitCode(), stderr.String())
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("failed to run gh: %w", ctxErr)
	}

	return nil, fmt.Errorf("failed to run gh: %w", err)
}
