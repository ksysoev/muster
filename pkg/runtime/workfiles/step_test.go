package workfiles

import (
	"os"
	"path/filepath"
	"testing"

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
		assert.Empty(t, Step(""))
	})

	t.Run("files only", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, "other.md", "x")
		assert.Equal(t, "exploring", Step(dir))

		write(dir, "brief.md", "x")
		assert.Equal(t, "planning", Step(dir))

		write(dir, "plan.md", "x")
		assert.Equal(t, "implementing", Step(dir))
	})

	t.Run("the last entry that names a phase wins", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, "plan.md", "x")
		write(dir, "log.md", "# Log\n\n## Phase 4: implement\nstuff\n## Review round 1\n- Phase 4 words later\n## notes\n")
		assert.Equal(t, "reviewing (round 1)", Step(dir))
	})

	t.Run("headings win over bullets", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, "log.md", "## Phase 4: implement\n- review round 2\n")
		assert.Equal(t, "implementing", Step(dir))
	})

	t.Run("bullets when there are no phase headings", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, "log.md", "- plan done\n- Review round 2\n")
		assert.Equal(t, "reviewing (round 2)", Step(dir))
	})
}
