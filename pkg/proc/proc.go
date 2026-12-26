// Package proc runs one external program and waits for it. It reports facts; it never words an error.
package proc

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"time"
)

// ErrNoGroup is the Err of the Failure that Run returns for a Command whose Group is not one of the Group values.
var ErrNoGroup = errors.New("proc: Command.Group is not set")

// waitDelay is how long to wait for the output to be closed once the program has exited or was stopped. A program that
// it started may inherit the pipes and keep them open.
const waitDelay = 5 * time.Second

// Group says what the end of the context kills. The zero value is invalid on purpose: every caller names its decision.
type Group int

const (
	// GroupOwn gives the program a process group of its own; the end of the context kills the program alone.
	GroupOwn Group = iota + 1
	// GroupKilled gives the program a process group of its own, and the end of the context kills the whole group.
	GroupKilled
)

// Command is one program to run.
type Command struct {
	// Path is the executable, looked up in PATH when it has no separator.
	Path string
	// Dir is the directory to run in, the current one when empty.
	Dir string
	// Args are the arguments of the program.
	Args []string
	// Env are variables, as NAME=value, that are set in addition to those of muster itself, and win over them.
	Env []string
	// Stdin is what the program reads from its standard input, nothing when empty.
	Stdin []byte
	// Timeout limits the run only when the context has no deadline; 0 adds no limit.
	Timeout time.Duration
	// Group says what the end of the context kills. It is required.
	Group Group
}

// Output is what the program wrote. Run always returns it, on failure too.
type Output struct {
	Stdout []byte
	Stderr []byte
}

// Failure holds the facts of a run that did not end with status 0. The facts are independent, not ranked: callers
// choose precedence and wording.
type Failure struct {
	// Err is what os/exec returned, or ErrNoGroup when nothing was started.
	Err error
	// CtxErr is Err() of the context the program ran under, the Timeout of the Command included; nil when it is not done.
	CtxErr error
	// ExitCode is the exit status of the program, meaningful when Exited.
	ExitCode int
	// Exited says that the program ran and ended with a non-zero status.
	Exited bool
	// NotFound says that the executable was not found.
	NotFound bool
}

// Run runs the program of c and waits for it. On unix the program gets a process group of its own, so that Ctrl-C in
// the terminal does not reach it. A nil Failure means that the program ended with status 0, also when a program it
// started kept the output open for longer than five seconds. A deadline of ctx is never shortened or extended. A
// Command without a valid Group gives a Failure with only Err set, and nothing is started.
func Run(ctx context.Context, c Command) (Output, *Failure) { //nolint:gocritic // hugeParam: copied once per process
	if c.Group != GroupOwn && c.Group != GroupKilled {
		return Output{}, &Failure{Err: ErrNoGroup}
	}

	if _, ok := ctx.Deadline(); !ok && c.Timeout != 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}

	var stdout, stderr bytes.Buffer

	cmd := exec.CommandContext(ctx, c.Path, c.Args...) //nolint:gosec // G204: the callers pass muster's own arguments, no shell is involved
	cmd.Dir = c.Dir
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = waitDelay
	setGroup(cmd, c.Group)

	if len(c.Env) > 0 {
		cmd.Env = append(cmd.Environ(), c.Env...)
	}

	if len(c.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}

	err := cmd.Run()
	out := Output{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}

	// ErrWaitDelay means the program itself exited with status 0 and only the pipes stayed open.
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return out, nil
	}

	f := &Failure{Err: err, CtxErr: ctx.Err(), NotFound: errors.Is(err, exec.ErrNotFound)}

	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		f.Exited = true
		f.ExitCode = exitErr.ExitCode()
	}

	return out, f
}
