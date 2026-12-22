package claude

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRuntime_Activity(t *testing.T) {
	r, _ := newTestRuntime(t)

	assert.True(t, r.activity("", "").IsZero())
	assert.True(t, r.activity("s1", "").IsZero())

	old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	newer := old.Add(time.Hour)
	newest := old.Add(2 * time.Hour)

	notes := t.TempDir()
	transcript := filepath.Join(r.configDir, "projects", "p", "s1.jsonl")
	sub := filepath.Join(r.configDir, "projects", "p", "s1", "subagents", "a.jsonl")

	for path, at := range map[string]time.Time{filepath.Join(notes, "log.md"): old, transcript: newer, sub: newest} {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
		require.NoError(t, os.Chtimes(path, at, at))
	}

	assert.True(t, newest.Equal(r.activity("s1", notes)))
	assert.True(t, old.Equal(r.activity("", notes)))
}
