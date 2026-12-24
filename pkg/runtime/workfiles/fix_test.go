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

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "merge-fix-1.md")

	require.NoError(t, WriteFileAtomic(path, "first"))
	require.NoError(t, WriteFileAtomic(path, "second"))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "second", string(data))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no file is left next to it")

	assert.Error(t, WriteFileAtomic(filepath.Join(dir, "missing", "x.md"), "x"))
}

func TestMoveResult(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		files map[string]string
		want  map[string]string
		name  string
	}{
		{
			name:  "moves the result",
			files: map[string]string{ResultFile: "status: pr-open x"},
			want:  map[string]string{"result-1.md": "status: pr-open x"},
		},
		{
			name:  "no result was moved before",
			files: map[string]string{"result-1.md": "status: pr-open x"},
			want:  map[string]string{"result-1.md": "status: pr-open x"},
		},
		{
			name:  "something at aside is set aside",
			files: map[string]string{ResultFile: "new", "result-1.md": "old"},
			want:  map[string]string{"result-1.md": "new", "result-1.md.prev-20261222T100000Z": "old"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, data := range tt.files {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
			}

			require.NoError(t, MoveResult(dir, "result-1.md", now))

			got := map[string]string{}
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)

			for _, e := range entries {
				data, err := os.ReadFile(filepath.Join(dir, e.Name()))
				require.NoError(t, err)

				got[e.Name()] = string(data)
			}

			assert.Equal(t, tt.want, got)
		})
	}
}

func TestWriteFileAtomic_Fails(t *testing.T) {
	dir := t.TempDir()
	taken := filepath.Join(dir, "taken")
	require.NoError(t, os.Mkdir(taken, 0o750))

	err := WriteFileAtomic(filepath.Join(dir, "missing", "f"), "x")
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.ErrorContains(t, err, "failed to make a temporary file: ")

	var linkErr *os.LinkError

	err = WriteFileAtomic(taken, "x")
	require.ErrorAs(t, err, &linkErr)
	require.ErrorContains(t, err, "failed to move the temporary file into place: ")

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "the temporary file is removed")
}
