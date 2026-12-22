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
		where func(tr *testRepo) string
		name  string
		want  bool
	}{
		{name: "missing"},
		{name: "user's kiro skills", where: func(tr *testRepo) string { return filepath.Join(tr.home, ".kiro", "skills") }, want: true},
		{name: "user's agent skills", where: func(tr *testRepo) string { return filepath.Join(tr.home, ".agents", "skills") }, want: true},
		{name: "checkout's kiro skills", where: func(tr *testRepo) string { return filepath.Join(tr.dir, ".kiro", "skills") }, want: true},
		{name: "checkout's agent skills", where: func(tr *testRepo) string { return filepath.Join(tr.dir, ".agents", "skills") }, want: true},
		{name: "claude's skills only", where: func(tr *testRepo) string { return filepath.Join(tr.home, ".claude", "skills") }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)

			if tt.where != nil {
				writeFile(t, "---\nname: implement-issue\n---\n", tt.where(tr), "implement-issue", "SKILL.md")
			}

			err := tr.r.CheckSkill()

			if tt.want {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, ErrNoSkill)
			assert.ErrorContains(t, err, filepath.Join(tr.home, ".kiro", "skills"), "the message names where to install it")
			assert.ErrorContains(t, err, filepath.Join(tr.home, ".agents", "skills"))
		})
	}
}

func TestRuntime_CheckWorktreeHook(t *testing.T) {
	assert.NoError(t, New(ExecRunner{}, t.TempDir(), t.TempDir(), Options{}).CheckWorktreeHook())
}

func TestRuntime_Billing(t *testing.T) {
	b, err := New(ExecRunner{}, t.TempDir(), t.TempDir(), Options{}).Billing(t.Context(), time.Now())

	require.NoError(t, err)
	assert.Equal(t, core.Billing{Reminder: "Reminder: Kiro workers use the credits of your Kiro plan."}, b)
}
