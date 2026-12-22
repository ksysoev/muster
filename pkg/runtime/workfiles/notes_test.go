package workfiles

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHoldsTree(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	writeFile(t, "x", a, "f")
	writeFile(t, "y", b, "f")

	require.ErrorIs(t, HoldsTree(a, b), ErrCopyDiffers)

	writeFile(t, "x", b, "f")
	require.NoError(t, HoldsTree(a, b))

	writeFile(t, "x", b, "g")
	require.ErrorIs(t, HoldsTree(a, b), ErrCopyDiffers)
	require.NoError(t, HoldsTree(b, a))
	require.ErrorIs(t, HoldsTree(a, filepath.Join(b, "none")), fs.ErrNotExist)
}

// writeFile writes data to the file at the path made of elem, with its directories.
func writeFile(t *testing.T, data string, elem ...string) {
	t.Helper()

	path := filepath.Join(elem...)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
}

func TestCopyNotes(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		name     string
		earlier  string
		wantPrev []string
	}{
		{name: "nothing there"},
		{name: "earlier notes set aside", earlier: "old", wantPrev: []string{"7.prev-20261222T100000Z"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, git := t.TempDir(), t.TempDir()
			dest := KeptNotes(git, 7)

			writeFile(t, "status: stopped x", src, ResultFile)
			writeFile(t, "log", src, "sub", "log.md")

			if tt.earlier != "" {
				writeFile(t, tt.earlier, dest, "log.md")
			}

			require.NoError(t, CopyNotes(src, dest, now))
			require.NoError(t, HoldsTree(dest, src))

			var prev []string

			entries, err := os.ReadDir(filepath.Dir(dest))
			require.NoError(t, err)

			for _, e := range entries {
				if e.Name() != "7" {
					prev = append(prev, e.Name())
				}
			}

			assert.Equal(t, tt.wantPrev, prev)

			for _, p := range prev {
				data, err := os.ReadFile(filepath.Join(filepath.Dir(dest), p, "log.md"))
				require.NoError(t, err)
				assert.Equal(t, tt.earlier, string(data), "earlier notes are kept")
			}
		})
	}
}

func TestCopyNotes_LinkOutside(t *testing.T) {
	src, git := t.TempDir(), t.TempDir()
	writeFile(t, "x", git, "outside")
	require.NoError(t, os.Symlink(filepath.Join(git, "outside"), filepath.Join(src, "link")))

	err := CopyNotes(src, KeptNotes(git, 7), time.Now())

	require.ErrorIs(t, err, ErrLinkOutside)
	assert.NoDirExists(t, KeptNotes(git, 7))
}

func TestHasFiles(t *testing.T) {
	dir := t.TempDir()

	ok, err := HasFiles(filepath.Join(dir, "missing"), time.Time{})
	require.NoError(t, err)
	assert.False(t, ok)

	writeFile(t, "x", dir, "a", "f")

	ok, err = HasFiles(dir, time.Time{})
	require.NoError(t, err)
	assert.True(t, ok)

	ok, err = HasFiles(dir, time.Now().Add(time.Hour))
	require.NoError(t, err)
	assert.False(t, ok, "only older files")
}
