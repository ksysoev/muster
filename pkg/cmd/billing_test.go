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

	"github.com/ksysoev/muster/pkg/runtime/claude"
)

// fakeBilling is a billingSource with fixed answers.
type fakeBilling struct {
	err  error
	auth claude.Auth
	keys []string
}

func (f *fakeBilling) Auth(context.Context) (claude.Auth, error) { return f.auth, f.err }

func (f *fakeBilling) MeteredSources(claude.Auth) []string { return f.keys }

func TestBillingCheck(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	loggedIn := claude.Auth{LoggedIn: true, LoginExpiresAt: now.Add(49 * time.Hour)}
	key := []string{"apiKeyHelper in /c/settings.json"}

	tests := []struct {
		source  fakeBilling
		name    string
		input   string
		wantErr string
		want    []string // parts of the output
		not     []string // parts that must not be in the output
		yes     bool
		newRun  bool
	}{
		{name: "all fine", source: fakeBilling{auth: loggedIn}, not: []string{"Warning", "Continue?", "Reminder"}},
		{
			name: "new run", source: fakeBilling{auth: loggedIn}, newRun: true, not: []string{"Warning"},
			want: []string{"5-hour and weekly limits, see /usage"},
		},
		{
			name: "key, yes", source: fakeBilling{auth: loggedIn, keys: key}, input: "y\n",
			want: []string{"would bill metered usage instead of your subscription: apiKeyHelper in /c/settings.json", "Continue? [y/N]"},
		},
		{name: "key, YES without a newline", source: fakeBilling{auth: loggedIn, keys: key}, input: "YES"},
		{name: "key, no", source: fakeBilling{auth: loggedIn, keys: key}, input: "n\n", wantErr: "--yes"},
		{name: "key, just enter", source: fakeBilling{auth: loggedIn, keys: key}, input: "\n", wantErr: "--yes"},
		{name: "key, no terminal", source: fakeBilling{auth: loggedIn, keys: key}, wantErr: "--yes"},
		{
			name: "key, --yes", source: fakeBilling{auth: loggedIn, keys: key}, yes: true,
			want: []string{"would bill metered usage"}, not: []string{"Continue?"},
		},
		{
			name: "login expires soon", source: fakeBilling{auth: claude.Auth{LoggedIn: true, LoginExpiresAt: now.Add(48 * time.Hour)}},
			want: []string{"Warning: the Claude Code login expires at 2026-12-19T10:00:00Z"},
		},
		{
			name: "login expired", source: fakeBilling{auth: claude.Auth{LoggedIn: true, LoginExpiresAt: now}},
			wantErr: "the Claude Code login expired at 2026-12-17T10:00:00Z: run `claude auth login`",
		},
		{
			name: "login expired, with a key", yes: true, want: []string{"login expired at 2026-12-17T10:00:00Z", "would bill metered usage"},
			source: fakeBilling{auth: claude.Auth{LoggedIn: true, LoginExpiresAt: now}, keys: key},
		},
		{
			name: "login expires soon, with a key", yes: true, want: []string{"login expires at 2026-12-17T11:00:00Z", "would bill metered usage"},
			source: fakeBilling{auth: claude.Auth{LoggedIn: true, LoginExpiresAt: now.Add(time.Hour)}, keys: key},
		},
		{name: "expiry not known", source: fakeBilling{auth: claude.Auth{LoggedIn: true}}, not: []string{"Warning"}},
		{name: "logged out", wantErr: "run `claude auth login`"},
		{name: "logged out with a key", source: fakeBilling{keys: key}, yes: true, want: []string{"would bill metered usage"}},
		{
			name: "login not readable", source: fakeBilling{err: errors.New("odd output")},
			want: []string{"Warning: cannot check the Claude Code login: odd output"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			check := billingCheck{
				source: &tt.source, in: strings.NewReader(tt.input), out: &out, now: now, yes: tt.yes, newRun: tt.newRun,
			}

			err := check.run(t.Context())

			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}

			for _, want := range tt.want {
				assert.Contains(t, out.String(), want)
			}

			for _, not := range tt.not {
				assert.NotContains(t, out.String(), not)
			}
		})
	}
}

// Ctrl-C must work while the question waits for an answer.
func TestBillingCheck_Canceled(t *testing.T) {
	in, answer := io.Pipe()
	defer func() { _ = answer.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)

	check := billingCheck{source: &fakeBilling{keys: []string{"a key"}}, in: in, out: io.Discard}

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
