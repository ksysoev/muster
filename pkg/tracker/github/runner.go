// Package github implements core.Tracker on top of the GitHub CLI, gh. It reaches GitHub only by running gh, so it
// uses whatever account and host gh is logged in to, and it reports facts only: statuses are derived in core.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// ErrGHNotFound is returned when the gh executable cannot be found.
var ErrGHNotFound = errors.New("gh (GitHub CLI) not found in PATH: install it from https://cli.github.com")

// Runner runs gh.
type Runner interface {
	// Run runs gh with args and returns what it wrote to standard output. It returns an error wrapping
	// ErrGHNotFound when gh is not installed and a *CommandError when gh exits with a non-zero status. When GitHub
	// refused the call because of its rate limit, the *CommandError is wrapped in a *core.RateLimitError.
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

// rateLimitTimeout limits the call of gh that asks GitHub when its rate limit is reset.
const rateLimitTimeout = 15 * time.Second

// pipeDelay is how long to wait for gh's output to be closed once gh has exited or was stopped. A program that it started
// may inherit the pipes and keep them open.
const pipeDelay = 5 * time.Second

// withCallTimeout returns ctx limited to callTimeout when it has no deadline. A deadline that the caller set, such as
// that of a merge, is kept as it is, however far away it is.
func withCallTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}

	return context.WithTimeout(ctx, callTimeout)
}

// ExecRunner runs the gh executable. A call takes no longer than a minute unless the caller sets a deadline. The zero value runs "gh" from PATH.
type ExecRunner struct {
	// Path is the gh executable to run, "gh" when empty.
	Path string
}

// Run runs gh with args and returns its standard output. See Runner. gh gets a process group of its own, so that Ctrl-C in
// the terminal reaches muster only and never cuts a merge short. When GitHub's rate limit was hit, "gh api rate_limit"
// tells when it is reset; the reset is zero when that cannot be found out.
func (r ExecRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	out, err := r.run(ctx, args...)

	var cmdErr *CommandError
	if errors.As(err, &cmdErr) && rateLimited(cmdErr.Stderr) {
		return nil, &core.RateLimitError{Reset: r.rateLimitReset(ctx), Err: err}
	}

	return out, err
}

// rateLimited reports whether gh, which wrote stderr, failed because GitHub refused the call because of its rate limit.
func rateLimited(stderr string) bool {
	s := strings.ToLower(stderr)

	switch {
	case strings.Contains(s, "api rate limit exceeded"), strings.Contains(s, "rate limit already exceeded"),
		strings.Contains(s, "secondary rate limit"):
		return true
	default:
		return strings.Contains(s, "rate limit") && (strings.Contains(s, "http 403") || strings.Contains(s, "http 429"))
	}
}

// rateLimits is the part of the answer of "gh api rate_limit" that tells when GitHub takes calls again.
type rateLimits struct {
	Resources map[string]struct {
		Remaining int   `json:"remaining"`
		Reset     int64 `json:"reset"`
	} `json:"resources"`
}

// usedResources are the rate limits of GitHub that the calls of gh in muster count against. The others, such as that of
// search, do not keep these calls from working.
var usedResources = []string{"core", "graphql"}

// rateLimitReset returns when the rate limits of usedResources that are used up are reset, the latest of them, or the
// zero time when none is used up or it cannot be found out. Its own failure is not looked at again.
func (r ExecRunner) rateLimitReset(ctx context.Context) time.Time {
	ctx, cancel := context.WithTimeout(ctx, rateLimitTimeout)
	defer cancel()

	out, err := r.run(ctx, "api", "rate_limit")
	if err != nil {
		return time.Time{}
	}

	var limits rateLimits
	if err := json.Unmarshal(out, &limits); err != nil {
		return time.Time{}
	}

	var reset time.Time

	for _, name := range usedResources {
		l, ok := limits.Resources[name]
		if at := time.Unix(l.Reset, 0); ok && l.Remaining == 0 && l.Reset > 0 && at.After(reset) {
			reset = at
		}
	}

	return reset
}

// run runs gh with args once and returns its standard output, as Run does but without looking at the rate limit.
func (r ExecRunner) run(ctx context.Context, args ...string) ([]byte, error) {
	path := r.Path
	if path == "" {
		path = "gh"
	}

	ctx, cancel := withCallTimeout(ctx)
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
