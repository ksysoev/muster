package kiro

import (
	"path/filepath"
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

func TestRuntime_CheckSkill(t *testing.T) {
	tests := []struct {
		where        func(tr *testRepo) string
		name         string
		push         bool
		want         bool
		checkoutOnly bool
	}{
		{name: "missing"},
		{name: "user's kiro skills", where: func(tr *testRepo) string { return filepath.Join(tr.home, ".kiro", "skills") }, want: true},
		{name: "user's agent skills", where: func(tr *testRepo) string { return filepath.Join(tr.home, ".agents", "skills") }, want: true},
		{
			name: "kiro skills on origin", where: func(tr *testRepo) string { return filepath.Join(tr.dir, ".kiro", "skills") },
			push: true, want: true,
		},
		{
			name: "agent skills on origin", where: func(tr *testRepo) string { return filepath.Join(tr.dir, ".agents", "skills") },
			push: true, want: true,
		},
		{
			name: "kiro skills in the checkout only", where: func(tr *testRepo) string { return filepath.Join(tr.dir, ".kiro", "skills") },
			checkoutOnly: true,
		},
		{
			name: "agent skills in the checkout only", where: func(tr *testRepo) string { return filepath.Join(tr.dir, ".agents", "skills") },
			checkoutOnly: true,
		},
		{name: "claude's skills only", where: func(tr *testRepo) string { return filepath.Join(tr.home, ".claude", "skills") }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)

			if tt.where != nil {
				writeFile(t, "---\nname: implement-issue\n---\n", tt.where(tr), "implement-issue", "SKILL.md")
			}

			if tt.push {
				gitIn(t, tr.dir, "add", "-A")
				gitIn(t, tr.dir, "commit", "-q", "-m", "skill")
				gitIn(t, tr.dir, "push", "-q", "origin", "main")
			}

			err := tr.r.CheckSkill()

			if tt.want {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, ErrNoSkill)
			require.ErrorContains(t, err, filepath.Join(tr.home, ".kiro", "skills"), "the message names where to install it")
			require.ErrorContains(t, err, filepath.Join(tr.home, ".agents", "skills"))
			require.ErrorContains(t, err, "push it to the default branch of origin")

			if tt.checkoutOnly {
				assert.ErrorContains(t, err, filepath.Join(tt.where(tr), "implement-issue", "SKILL.md")+" is only in the checkout")
			} else {
				assert.NotContains(t, err.Error(), "only in the checkout")
			}
		})
	}
}

// A skill committed in the checkout but not pushed is not on origin, where the worktrees come from.
func TestRuntime_CheckSkill_NotPushed(t *testing.T) {
	tr := newTestRepo(t)
	writeFile(t, "---\nname: implement-issue\n---\n", tr.dir, ".kiro", "skills", "implement-issue", "SKILL.md")
	gitIn(t, tr.dir, "add", "-A")
	gitIn(t, tr.dir, "commit", "-q", "-m", "skill")

	err := tr.r.CheckSkill()

	require.ErrorIs(t, err, ErrNoSkill)
	assert.ErrorContains(t, err, "is only in the checkout")
}

func TestRuntime_CheckWorktreeHook(t *testing.T) {
	assert.NoError(t, New(ExecRunner{}, t.TempDir(), t.TempDir(), Options{}).CheckWorktreeHook())
}

func TestRuntime_Billing(t *testing.T) {
	b, err := New(ExecRunner{}, t.TempDir(), t.TempDir(), Options{}).Billing(t.Context(), time.Now())

	require.NoError(t, err)
	assert.Equal(t, core.Billing{Reminder: "Reminder: Kiro workers use the credits of your Kiro plan."}, b)
}

// Without the default branch of origin no worker can start, whatever skill there is.
func TestRuntime_CheckSkill_NoDefaultBranch(t *testing.T) {
	tr := newTestRepo(t)
	writeFile(t, "---\nname: implement-issue\n---\n", tr.home, ".kiro", "skills", "implement-issue", "SKILL.md")
	gitIn(t, tr.dir, "remote", "set-head", "origin", "--delete")

	err := tr.r.CheckSkill()

	require.ErrorIs(t, err, ErrNoDefaultBranch)
	assert.ErrorContains(t, err, "origin has no default branch here: run git remote set-head origin --auto")
}
