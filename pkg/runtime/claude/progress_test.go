package claude

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEntryStep(t *testing.T) {
	tests := []struct {
		line string
		want string
	}{
		{"## Phase 2: understand", "exploring"},
		{"## Phase 3: plan", "planning"},
		{"## Phase 4: implement", "implementing"},
		{"## Phase 5: review rounds", "reviewing"},
		{"## Phase 6: manual verification", "verifying"},
		{"## Phase 7: open the PR", "PR open"},
		{"## Phase 8: CI", "waiting for CI"},
		{"## Phase 9", ""},
		{"## Review round 2", "reviewing (round 2)"},
		{"- **Round 1**: found nothing", "reviewing (round 1)"},
		{"## Code review round 3", "reviewing (round 3)"},
		{"## Review", "reviewing"},
		{"## CI", "waiting for CI"},
		{"## CI: fixed lint", "waiting for CI"},
		{"## Circle", ""},
		{"## PR", "PR open"},
		{"## Pull request opened", "PR open"},
		{"## Manual verification", "verifying"},
		{"## E2E run", "verifying"},
		{"## Implementation", "implementing"},
		{"## Plan", "planning"},
		{"## Exploration", "exploring"},
		{"## Requirements", "exploring"},
		{"## Something else", ""},
		{"## Phase 5: review, round 4", "reviewing (round 4)"},
	}

	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			assert.Equal(t, tt.want, entryStep(lower(tt.line)))
		})
	}
}

func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}

	return string(b)
}

func TestStepOf(t *testing.T) {
	write := func(dir, name, text string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
	}

	t.Run("no notes", func(t *testing.T) {
		assert.Empty(t, stepOf(""))
	})

	t.Run("files only", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, "other.md", "x")
		assert.Equal(t, "exploring", stepOf(dir))

		write(dir, "brief.md", "x")
		assert.Equal(t, "planning", stepOf(dir))

		write(dir, "plan.md", "x")
		assert.Equal(t, "implementing", stepOf(dir))
	})

	t.Run("the last entry that names a phase wins", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, "plan.md", "x")
		write(dir, "log.md", "# Log\n\n## Phase 4: implement\nstuff\n## Review round 1\n- Phase 4 words later\n## notes\n")
		assert.Equal(t, "reviewing (round 1)", stepOf(dir))
	})

	t.Run("headings win over bullets", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, "log.md", "## Phase 4: implement\n- review round 2\n")
		assert.Equal(t, "implementing", stepOf(dir))
	})

	t.Run("bullets when there are no phase headings", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, "log.md", "- plan done\n- Review round 2\n")
		assert.Equal(t, "reviewing (round 2)", stepOf(dir))
	})
}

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
