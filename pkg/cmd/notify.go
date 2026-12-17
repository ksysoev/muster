package cmd

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const (
	// notifyTimeout limits one call of the notify command.
	notifyTimeout = 10 * time.Second
	// notifyGrace is how long the end of a run waits for the calls that are left.
	notifyGrace = 10 * time.Second
	// notifyQueue is how many messages may wait before the run waits as well.
	notifyQueue = 100
)

// notifier runs the user's notify command once per message, in order and apart from the run, which never waits for it
// or ends because of it. The nil notifier notifies nobody.
type notifier struct {
	messages chan string
	done     chan struct{}
	cancel   context.CancelFunc
	// args are the program and its arguments; the message is added as the last one.
	args    []string
	timeout time.Duration
	grace   time.Duration
}

// newNotifier returns a notifier that runs command, a program and its arguments separated by spaces, or nil when
// command is empty. No shell is involved, so quotes and variables mean nothing. The caller must close it.
func newNotifier(command string) *notifier {
	args := strings.Fields(command)
	if len(args) == 0 {
		return nil
	}

	return startNotifier(args, notifyTimeout, notifyGrace)
}

// startNotifier returns a notifier that runs args with these limits.
func startNotifier(args []string, timeout, grace time.Duration) *notifier {
	ctx, cancel := context.WithCancel(context.Background())
	n := &notifier{
		args: args, timeout: timeout, grace: grace, cancel: cancel,
		messages: make(chan string, notifyQueue), done: make(chan struct{}),
	}

	go func() {
		defer close(n.done)

		for message := range n.messages {
			n.run(ctx, message)
		}
	}()

	return n
}

// notify passes message on to the notify command.
func (n *notifier) notify(message string) {
	if n != nil {
		n.messages <- message
	}
}

// close waits for the messages that are left, but not for long, and stops the notifier.
func (n *notifier) close() {
	if n == nil {
		return
	}

	close(n.messages)

	select {
	case <-n.done:
	case <-time.After(n.grace):
	}

	n.cancel()
	<-n.done
}

// run runs the notify command with message. The command line and its output may hold a token or a webhook URL, so a
// failure is logged without them.
func (n *notifier) run(ctx context.Context, message string) {
	ctx, cancel := context.WithTimeout(ctx, n.timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, n.args[0], append(slices.Clone(n.args[1:]), message)...) //nolint:gosec // G204: the user's own command, no shell is involved

	err := cmd.Run()
	if err == nil {
		return
	}

	var pathErr *fs.PathError

	switch {
	case ctx.Err() != nil:
		err = ctx.Err()
	case errors.Is(err, exec.ErrNotFound):
		err = exec.ErrNotFound
	case errors.As(err, &pathErr):
		err = pathErr.Err
	}

	slog.Warn("The notify command failed, the run goes on", slog.Any("error", err))
}
