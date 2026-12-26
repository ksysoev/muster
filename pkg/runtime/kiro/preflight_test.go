package kiro

import (
	"path/filepath"
	"strings"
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
	const name = "my-skill"

	tests := []struct {
		name string
		// root is where the skill is, in the home directory when user is true and else in the checkout. Empty means nowhere.
		root         string
		user         bool
		commit       bool
		push         bool
		want         bool
		checkoutOnly bool
	}{
		{name: "missing"},
		{name: "user's kiro skills", root: ".kiro/skills", user: true, want: true},
		{name: "user's agent skills", root: ".agents/skills", user: true, want: true},
		{name: "claude's skills only", root: ".claude/skills", user: true},
		{name: "kiro skills on origin", root: ".kiro/skills", commit: true, push: true, want: true},
		{name: "agent skills on origin", root: ".agents/skills", commit: true, push: true, want: true},
		{name: "kiro skills in the checkout only", root: ".kiro/skills", checkoutOnly: true},
		{name: "agent skills in the checkout only", root: ".agents/skills", checkoutOnly: true},
		{name: "committed and not pushed", root: ".kiro/skills", commit: true, checkoutOnly: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			home := t.TempDir()
			t.Setenv("HOME", home)

			base := tr.dir
			if tt.user {
				base = home
			}

			file := filepath.Join(base, filepath.FromSlash(tt.root), name, "SKILL.md")

			if tt.root != "" {
				writeFile(t, "x", file)
			}

			if tt.commit {
				gitIn(t, tr.dir, "add", "-A")
				gitIn(t, tr.dir, "commit", "-q", "-m", "skill")
			}

			if tt.push {
				gitIn(t, tr.dir, "push", "-q", "origin", "main")
			}

			err := tr.r.CheckSkill(t.Context(), name)

			if tt.want {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, ErrNoSkill)

			for _, want := range []string{
				"my-skill/SKILL.md", filepath.Join(home, ".kiro", "skills"), filepath.Join(home, ".agents", "skills"),
				".kiro/skills or .agents/skills of origin/main as last fetched",
			} {
				require.ErrorContains(t, err, want)
			}

			assert.Equal(t, tt.checkoutOnly, strings.Contains(err.Error(), file+" is only in the checkout"), err)
		})
	}
}

// Without the default branch of origin only the user's skills can be looked at.
func TestRuntime_CheckSkill_NoDefaultBranch(t *testing.T) {
	tr := newTestRepo(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	gitIn(t, tr.dir, "remote", "set-head", "origin", "--delete")

	err := tr.r.CheckSkill(t.Context(), "my-skill")

	require.ErrorIs(t, err, ErrNoSkill)
	require.ErrorIs(t, err, ErrNoDefaultBranch)

	writeFile(t, "x", home, ".kiro", "skills", "my-skill", "SKILL.md")
	assert.NoError(t, tr.r.CheckSkill(t.Context(), "my-skill"))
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
