package claude

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestBilling(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	loggedIn := Auth{LoggedIn: true, LoginExpiresAt: now.Add(49 * time.Hour)}
	key := []string{"apiKeyHelper in /c/settings.json"}
	metered := "the workers would bill metered usage instead of your subscription: apiKeyHelper in /c/settings.json"

	tests := []struct {
		authErr error
		name    string
		wantErr string
		auth    Auth
		keys    []string
		want    []string
		metered bool
	}{
		{name: "all fine", auth: loggedIn},
		{name: "key", auth: loggedIn, keys: key, want: []string{metered}, metered: true},
		{
			name: "two keys", auth: loggedIn, keys: []string{"ANTHROPIC_API_KEY", "a Console login"}, metered: true,
			want: []string{"the workers would bill metered usage instead of your subscription: ANTHROPIC_API_KEY, a Console login"},
		},
		{
			name: "login expires soon", auth: Auth{LoggedIn: true, LoginExpiresAt: now.Add(48 * time.Hour)},
			want: []string{
				"the Claude Code login expires at 2026-12-19T10:00:00Z, run `claude auth login` to renew it: workers that use it stop then",
			},
		},
		{
			name: "login expired", auth: Auth{LoggedIn: true, LoginExpiresAt: now},
			wantErr: "the Claude Code login expired at 2026-12-17T10:00:00Z: run `claude auth login`",
		},
		{
			name: "login expired, with a key", auth: Auth{LoggedIn: true, LoginExpiresAt: now}, keys: key, metered: true,
			want: []string{"the Claude Code login expired at 2026-12-17T10:00:00Z, run `claude auth login` to renew it", metered},
		},
		{
			name: "login expires soon, with a key", auth: Auth{LoggedIn: true, LoginExpiresAt: now.Add(time.Hour)}, keys: key, metered: true,
			want: []string{
				"the Claude Code login expires at 2026-12-17T11:00:00Z, run `claude auth login` to renew it: workers that use it stop then",
				metered,
			},
		},
		{
			name: "login time in another zone",
			auth: Auth{LoggedIn: true, LoginExpiresAt: now.Add(time.Hour).In(time.FixedZone("x", 3600))},
			want: []string{
				"the Claude Code login expires at 2026-12-17T11:00:00Z, run `claude auth login` to renew it: workers that use it stop then",
			},
		},
		{name: "expiry not known", auth: Auth{LoggedIn: true}},
		{name: "logged out", wantErr: "Claude Code is not logged in: run `claude auth login`"},
		{name: "logged out with a key", keys: key, want: []string{metered}, metered: true},
		{
			name: "login not readable", authErr: errors.New("odd output"),
			want: []string{"cannot check the Claude Code login: odd output"},
		},
		{
			name: "login not readable, with a key", authErr: errors.New("odd output"), keys: key, metered: true,
			want: []string{"cannot check the Claude Code login: odd output", metered},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := billing(tt.auth, tt.authErr, tt.keys, now)

			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, core.Billing{
				Reminder: "Reminder: all sessions and their subagents share your plan's 5-hour and weekly limits, see /usage in claude.",
				Warnings: tt.want,
				Metered:  tt.metered,
			}, got)
		})
	}
}

func TestRuntime_Billing(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	for _, v := range meteredVars {
		t.Setenv(v.name, "")
	}

	t.Run("reads the login", func(t *testing.T) {
		r, runner := newTestRuntime(t)
		runner.EXPECT().Run(mock.Anything, r.dir, []string{"auth", "status"}).
			Return(Output{Stdout: []byte(`{"loggedIn":false}`)}, nil).Once()

		_, err := r.Billing(t.Context(), now)

		require.EqualError(t, err, "Claude Code is not logged in: run `claude auth login`")
	})

	t.Run("reads the keys", func(t *testing.T) {
		t.Setenv(apiKeyEnv, "secret")

		r, runner := newTestRuntime(t)
		runner.EXPECT().Run(mock.Anything, r.dir, []string{"auth", "status"}).
			Return(Output{Stdout: []byte(`{"loggedIn":false}`)}, nil).Once()

		got, err := r.Billing(t.Context(), now)

		require.NoError(t, err)
		assert.True(t, got.Metered)
		assert.Equal(t, []string{"the workers would bill metered usage instead of your subscription: ANTHROPIC_API_KEY in the environment"},
			got.Warnings)
	})

	t.Run("canceled", func(t *testing.T) {
		r, runner := newTestRuntime(t)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		runner.EXPECT().Run(mock.Anything, r.dir, []string{"auth", "status"}).Return(Output{}, context.Canceled).Once()

		_, err := r.Billing(ctx, now)

		require.ErrorIs(t, err, context.Canceled)
	})
}
