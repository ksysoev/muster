package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/runtime/claude"
)

// loginWarning is how long before the login expires the user is warned. Workers stop when it does.
const loginWarning = 48 * time.Hour

// billingSource tells who pays for the workers.
type billingSource interface {
	// Auth returns how Claude Code is logged in.
	Auth(ctx context.Context) (claude.Auth, error)
	// MeteredSources names the places that make the workers bill metered usage instead of the subscription, given
	// how Claude Code is logged in, without any secret.
	MeteredSources(auth claude.Auth) []string
}

// billingCheck makes sure that the user knows who pays for the workers before any is started.
type billingCheck struct {
	now    time.Time
	source billingSource
	// in is where the answer is read from, nil when the user cannot be asked.
	in io.Reader
	// out gets the warnings and the question.
	out io.Writer
	// yes answers the question without asking.
	yes bool
	// newRun is false when the run is resumed. The reminder is left out then.
	newRun bool
}

// run prints the warnings. It returns an error when the workers have neither a valid login nor an API key, or when
// they would bill an API key and the user does not agree.
func (b *billingCheck) run(ctx context.Context) error {
	auth, err := b.source.Auth(ctx)
	keys := b.source.MeteredSources(auth)

	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		b.warn("cannot check the Claude Code login: %v", err)
	case !auth.LoggedIn && len(keys) == 0:
		return errors.New("Claude Code is not logged in: run `claude auth login`") //nolint:staticcheck // ST1005: Claude Code is a name
	case !auth.LoggedIn || auth.LoginExpiresAt.IsZero():
	case !auth.LoginExpiresAt.After(b.now) && len(keys) == 0:
		return fmt.Errorf("the Claude Code login expired at %s: run `claude auth login`", formatTime(auth.LoginExpiresAt))
	case !auth.LoginExpiresAt.After(b.now):
		b.warn("the Claude Code login expired at %s, run `claude auth login` to renew it", formatTime(auth.LoginExpiresAt))
	case !auth.LoginExpiresAt.After(b.now.Add(loginWarning)):
		b.warn("the Claude Code login expires at %s, run `claude auth login` to renew it: workers that use it stop then",
			formatTime(auth.LoginExpiresAt))
	}

	if len(keys) > 0 {
		b.warn("the workers would bill metered usage instead of your subscription: %s", strings.Join(keys, ", "))

		if err := b.confirm(ctx); err != nil {
			return err
		}
	}

	if b.newRun {
		_, _ = fmt.Fprintln(b.out, "Reminder: all sessions and their subagents share your plan's 5-hour and weekly limits, see /usage in claude.")
	}

	return nil
}

// warn prints a warning.
func (b *billingCheck) warn(format string, args ...any) {
	_, _ = fmt.Fprintln(b.out, "Warning: "+cleanText(fmt.Sprintf(format, args...)))
}

// confirm asks the user to go on and returns an error unless the answer is yes.
func (b *billingCheck) confirm(ctx context.Context) error {
	if b.yes {
		return nil
	}

	if b.in == nil {
		return errors.New("a worker would bill metered usage, and you cannot be asked as standard input is in use: pass --yes to accept that")
	}

	_, _ = fmt.Fprint(b.out, "Continue? [y/N] ")

	// A read from the terminal cannot be canceled, so it is left behind when Ctrl-C comes first.
	answer := make(chan string, 1)

	go func() {
		line, _ := bufio.NewReader(b.in).ReadString('\n')
		answer <- line
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case line := <-answer:
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return nil
		default:
			return errors.New("not started: the workers would bill metered usage (pass --yes to accept that)")
		}
	}
}
