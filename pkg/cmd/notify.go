package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// notifyTimeout limits one call of the notify command.
	notifyTimeout = 10 * time.Second
	// notifyGrace is how long the calls that are left may take once the user wants muster to stop.
	notifyGrace = 10 * time.Second
)

// notifier runs the user's notify command once per message, in order and apart from the run, which never waits for it
// or ends because of it. The nil notifier notifies nobody.
type notifier struct {
	// wake says that queue or closing changed.
	wake   chan struct{}
	done   chan struct{}
	cancel context.CancelFunc
	// args are the program and its arguments; the message is added as the last one.
	args []string
	// queue holds the messages that are not sent yet, without a limit: there is one per thing that needs the user.
	queue   []string
	timeout time.Duration
	grace   time.Duration
	// mu guards queue and closing.
	mu      sync.Mutex
	closing bool
}

// newNotifier returns a notifier that runs command, a program and its arguments separated by spaces, or nil when
// command is empty. No shell is involved, so quotes and variables mean nothing. The notifier goes on when ctx is
// canceled, so that it can send what is left: the caller must close it.
func newNotifier(ctx context.Context, command string) *notifier {
	args := strings.Fields(command)
	if len(args) == 0 {
		return nil
	}

	return startNotifier(ctx, args, notifyTimeout, notifyGrace)
}

// startNotifier returns a notifier that runs args with these limits. See newNotifier for ctx.
func startNotifier(ctx context.Context, args []string, timeout, grace time.Duration) *notifier {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	n := &notifier{
		args: args, timeout: timeout, grace: grace, cancel: cancel,
		wake: make(chan struct{}, 1), done: make(chan struct{}),
	}

	go n.loop(ctx)

	return n
}

// loop sends the messages until the notifier is closed and none is left. Once it is closed, the first call that runs
// into its limit ends it too, as the next ones would most likely hang as well.
func (n *notifier) loop(ctx context.Context) {
	defer close(n.done)

	for {
		message, ok, closing := n.next()

		switch {
		case ctx.Err() != nil:
			return
		case ok:
			timedOut := n.run(ctx, message)
			if ctx.Err() != nil || (timedOut && n.isClosing()) {
				return
			}

			n.sent()
		case closing:
			return
		default:
			select {
			case <-n.wake:
			case <-ctx.Done():
			}
		}
	}
}

// next returns the first message of the queue, which stays there until sent is called, if there is one.
func (n *notifier) next() (message string, ok, closing bool) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if len(n.queue) == 0 {
		return "", false, n.closing
	}

	return n.queue[0], true, n.closing
}

// sent drops the first message of the queue.
func (n *notifier) sent() {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.queue = n.queue[1:]
}

// isClosing reports whether close was called.
func (n *notifier) isClosing() bool {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.closing
}

// notify passes message on to the notify command. It never waits.
func (n *notifier) notify(message string) {
	if n == nil {
		return
	}

	n.mu.Lock()
	n.queue = append(n.queue, message)
	n.mu.Unlock()

	n.signal()
}

// signal wakes the loop up.
func (n *notifier) signal() {
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// close sends the messages that are left and stops the notifier. It gives up after a call that runs into its limit and,
// once ctx is canceled because the user wants muster to stop, after the grace time for all of them together.
func (n *notifier) close(ctx context.Context) {
	if n == nil {
		return
	}

	n.mu.Lock()
	n.closing = true
	n.mu.Unlock()
	n.signal()

	select {
	case <-n.done:
	case <-ctx.Done():
		select {
		case <-n.done:
		case <-time.After(n.grace):
		}
	}

	n.cancel()
	<-n.done

	if left := len(n.queue); left > 0 {
		slog.Warn("Not everything that needs you was passed to the notify command, see muster status", slog.Int("left", left))
	}
}

// run runs the notify command with message. The command line and its output may hold a token or a webhook URL, so a
// failure is logged without them. It reports whether the command ran into its limit.
func (n *notifier) run(ctx context.Context, message string) (timedOut bool) {
	ctx, cancel := context.WithTimeout(ctx, n.timeout)
	defer cancel()

	//nolint:gosec // G204: the user's own command, no shell is involved
	cmd := exec.CommandContext(ctx, n.args[0], append(slices.Clone(n.args[1:]), message)...)

	// Ctrl-C in the terminal is for muster, which still sends what is left.
	ownProcessGroup(cmd)

	err := cmd.Run()
	if err == nil {
		return false
	}

	var pathErr *fs.PathError

	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		err = fmt.Errorf("it took longer than %s", n.timeout)
	case ctx.Err() != nil:
		err = ctx.Err()
	case errors.Is(err, exec.ErrNotFound):
		err = exec.ErrNotFound
	case errors.As(err, &pathErr):
		err = pathErr.Err
	}

	slog.Warn("The notify command failed, the run goes on", slog.Any("error", err))

	return errors.Is(ctx.Err(), context.DeadlineExceeded)
}
