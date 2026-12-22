package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// fakeBilling is a billingSource with fixed answers.
type fakeBilling struct {
	err     error
	billing core.Billing
}

func (f *fakeBilling) Billing(context.Context, time.Time) (core.Billing, error) {
	return f.billing, f.err
}

func TestBillingCheck(t *testing.T) {
	const reminder = "Reminder: the workers share your plan's limits."

	metered := core.Billing{Reminder: reminder, Warnings: []string{"the login expires soon", "keys bill metered usage"}, Metered: true}

	tests := []struct {
		name    string
		input   string
		wantErr string
		want    string // the whole output
		source  fakeBilling
		yes     bool
		newRun  bool
	}{
		{name: "all fine", source: fakeBilling{billing: core.Billing{Reminder: reminder}}},
		{name: "new run", source: fakeBilling{billing: core.Billing{Reminder: reminder}}, newRun: true, want: reminder + "\n"},
		{name: "new run, no reminder", newRun: true},
		{
			name: "warnings", source: fakeBilling{billing: core.Billing{Warnings: []string{"one", "two\x1b[31m"}}},
			want: "Warning: one\nWarning: two[31m\n",
		},
		{
			name: "metered, yes", source: fakeBilling{billing: metered}, input: "y\n", newRun: true,
			want: "Warning: the login expires soon\nWarning: keys bill metered usage\nContinue? [y/N] " + reminder + "\n",
		},
		{
			name: "metered, YES without a newline", source: fakeBilling{billing: metered}, input: "YES",
			want: "Warning: the login expires soon\nWarning: keys bill metered usage\nContinue? [y/N] ",
		},
		{
			name: "metered, no", source: fakeBilling{billing: metered}, input: "n\n", newRun: true, wantErr: "--yes",
			want: "Warning: the login expires soon\nWarning: keys bill metered usage\nContinue? [y/N] ",
		},
		{
			name: "metered, just enter", source: fakeBilling{billing: metered}, input: "\n", wantErr: "--yes",
			want: "Warning: the login expires soon\nWarning: keys bill metered usage\nContinue? [y/N] ",
		},
		{
			name: "metered, --yes", source: fakeBilling{billing: metered}, yes: true,
			want: "Warning: the login expires soon\nWarning: keys bill metered usage\n",
		},
		{name: "cannot start", source: fakeBilling{err: errors.New("not logged in")}, newRun: true, wantErr: "not logged in"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			check := billingCheck{
				source: &tt.source, in: strings.NewReader(tt.input), out: &out, yes: tt.yes, newRun: tt.newRun,
			}

			err := check.run(t.Context())

			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}

			assert.Equal(t, tt.want, out.String())
		})
	}
}

// A metered worker cannot start when the user cannot be asked.
func TestBillingCheck_NoInput(t *testing.T) {
	check := billingCheck{source: &fakeBilling{billing: core.Billing{Metered: true}}, out: io.Discard}

	require.ErrorContains(t, check.run(t.Context()), "pass --yes")
}

// Ctrl-C must work while the question waits for an answer.
func TestBillingCheck_Canceled(t *testing.T) {
	in, answer := io.Pipe()
	defer func() { _ = answer.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)

	check := billingCheck{source: &fakeBilling{billing: core.Billing{Metered: true}}, in: in, out: io.Discard}

	require.ErrorIs(t, check.run(ctx), context.Canceled)
}

// What a check says once it was cut short is noise, such as "failed to run claude: context canceled".
func TestNotStarted(t *testing.T) {
	err := errors.New("no skill")

	ctx, cancel := context.WithCancel(t.Context())
	require.ErrorIs(t, notStarted(ctx, err), err)

	cancel()
	require.ErrorIs(t, notStarted(ctx, err), errInterrupted)
}
