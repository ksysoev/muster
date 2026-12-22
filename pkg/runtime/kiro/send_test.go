package kiro

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestRuntime_Send(t *testing.T) {
	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	r := New(ExecRunner{Path: "muster-test-no-such-kiro-cli"}, dir, gitDir, Options{})
	notes := r.JobNotes("issue-7", 7)
	require.NoError(t, os.MkdirAll(notes, 0o750))
	writeFile(t, "status: pr-open https://github.com/o/repo/pull/40", notes, "result.md")

	path, prepareErr := r.PrepareFix(t.Context(), core.PrepareFix{ID: "sess_1", Issue: 7, File: "merge-fix-1.md", Aside: "result-1.md", Details: "x"})
	assert.Empty(t, path)

	tests := []struct {
		err  error
		name string
		want string
		gone bool
	}{
		{name: "answer", err: r.SendMessage(t.Context(), core.SendMessage{ID: "sess_1", Worktree: "issue-7", Text: "blue"}), want: "answers"},
		{name: "prepare fix", err: prepareErr, want: "fixes", gone: true},
		{name: "fix", err: r.SendFix(t.Context(), core.DeliverFix{ID: "sess_1", Issue: 7, Worktree: "issue-7", Text: "PR x"}), want: "fixes"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.ErrorIs(t, tt.err, core.ErrNotSent)
			assert.Equal(t, tt.gone, errors.Is(tt.err, core.ErrWorkerGone), "no fix ever reaches the worker")
			assert.ErrorContains(t, tt.err, "kiro workers take no "+tt.want+" yet, open the session with: kiro-cli chat --resume-id sess_1")
		})
	}

	entries, err := os.ReadDir(notes)
	require.NoError(t, err)
	require.Len(t, entries, 1, "PrepareFix writes nothing")
	assert.Equal(t, "result.md", entries[0].Name())
}
