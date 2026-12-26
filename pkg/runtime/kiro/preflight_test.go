package kiro

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestRuntime_CheckAgents(t *testing.T) {
	tests := []struct {
		want      error
		name      string
		path      string
		loggedOut bool
	}{
		{name: "installed and logged in"},
		{name: "not installed", path: "muster-test-no-such-kiro-cli", want: ErrNotFound},
		{name: "logged out", loggedOut: true, want: ErrNotLoggedIn},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)

			if tt.path != "" {
				tr.r.runner = ExecRunner{Path: tt.path}
			}

			if tt.loggedOut {
				t.Setenv("FAKE_LOGGED_OUT", "1")
			}

			err := tr.r.CheckAgents(t.Context())

			if tt.want == nil {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, tt.want)
			assert.ErrorContains(t, err, "kiro-cli login", "the message says what to do")
		})
	}
}

func TestRuntime_CheckWorktrees(t *testing.T) {
	assert.NoError(t, newTestRepo(t).r.CheckWorktrees(t.Context()))
}

func TestRuntime_Billing(t *testing.T) {
	b, err := New(ExecRunner{}, t.TempDir(), t.TempDir(), Options{}).Billing(t.Context(), time.Now())

	require.NoError(t, err)
	assert.Equal(t, core.Billing{Reminder: "Reminder: Kiro workers use the credits of your Kiro plan."}, b)
}

// Without the default branch of origin no worker can start.
func TestRuntime_CheckWorktrees_NoDefaultBranch(t *testing.T) {
	tr := newTestRepo(t)
	gitIn(t, tr.dir, "remote", "set-head", "origin", "--delete")

	err := tr.r.CheckWorktrees(t.Context())

	require.ErrorIs(t, err, ErrNoDefaultBranch)
	assert.ErrorContains(t, err, "origin has no default branch here: run git remote set-head origin --auto")
}
