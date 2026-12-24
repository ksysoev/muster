package kiro

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHints(t *testing.T) {
	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	jobDir := filepath.Join(gitDir, "muster", "kiro", "issue-7")
	require.NoError(t, os.MkdirAll(jobDir, 0o750))
	require.NoError(t, writeJob(jobDir, &job{
		Issue: 7, Worktree: "issue-7", WorktreePath: filepath.Join(dir, ".muster", "worktrees", "issue-7"), SessionID: "sess_1",
	}))

	h := NewHints(dir, gitDir)

	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "attach", got: h.Attach("sess_1"), want: "cd .muster/worktrees/issue-7 && kiro-cli chat --resume-id sess_1"},
		{name: "attach unknown", got: h.Attach("sess_9"), want: "kiro-cli chat --resume-id sess_9"},
		{name: "remove", got: h.Remove("sess_1"), want: "git worktree remove .muster/worktrees/issue-7 && rm -r .git/muster/kiro/issue-7"},
		{
			name: "remove unknown", got: h.Remove("sess_9"),
			want: "git worktree remove .muster/worktrees/<name> && rm -r .git/muster/kiro/<name>",
		},
		{name: "sessions", got: h.Sessions(), want: "kiro-cli chat --list-sessions"},
		{name: "inspect", got: h.InspectSessions(), want: "cat .git/muster/kiro/*/job.json"},
		{name: "worktree", got: h.Worktree("issue-7"), want: ".muster/worktrees/issue-7"},
		{name: "worktree without a name", got: h.Worktree(""), want: ""},
		{name: "worktree is the directory itself", got: h.Worktree("."), want: ""},
		{name: "worktree of two elements", got: h.Worktree("a/b"), want: ""},
		{name: "worktree outside", got: h.Worktree("../x"), want: ""},
		{name: "jobs", got: h.Jobs(), want: ".git/muster/kiro"},
		{name: "no git directory", got: Hints{}.Attach("sess_1"), want: "kiro-cli chat --resume-id sess_1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.got)
		})
	}
}
