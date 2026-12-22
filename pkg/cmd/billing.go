package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// billingSource tells who pays for the workers.
type billingSource interface {
	// Billing returns what the user is to be told at the time now about who pays for the workers. It returns an
	// error when the workers cannot start, such as without a login, and ctx.Err() when ctx is canceled.
	Billing(ctx context.Context, now time.Time) (core.Billing, error)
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

// run prints the warnings. It returns an error when the workers cannot start, or when they would bill metered usage
// and the user does not agree.
func (b *billingCheck) run(ctx context.Context) error {
	billing, err := b.source.Billing(ctx, b.now)

	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return err
	}

	for _, warning := range billing.Warnings {
		b.warn("%s", warning)
	}

	if billing.Metered {
		if err := b.confirm(ctx); err != nil {
			return err
		}
	}

	if b.newRun && billing.Reminder != "" {
		_, _ = fmt.Fprintln(b.out, billing.Reminder)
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
