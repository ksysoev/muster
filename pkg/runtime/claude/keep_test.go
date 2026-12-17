package claude

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// tree returns the files below dir with their contents.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()

	files := map[string]string{}

	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		data, err := os.ReadFile(path) //nolint:gosec // G122: a directory of the test
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(dir, path)
		files[filepath.ToSlash(rel)] = string(data)

		return err
	}))

	return files
}

func TestRuntime_KeepNotes(t *testing.T) {
	const prev = "7.prev-20261216T134343Z/"

	tests := []struct {
		job  map[string]string // files in the job directory's tmp
		git  map[string]string // files in the git directory's implement-issue, before
		want map[string]string // and after
		name string
		from string // relative to tmp
		out  core.NotesOutcome
	}{
		{
			name: "copied from the issue's notes",
			job:  map[string]string{"implement-issue/7/result.md": "r", "implement-issue/7/sub/deep.md": "d", "scratch": "x"},
			want: map[string]string{"7/result.md": "r", "7/sub/deep.md": "d"}, out: core.NotesCopied, from: "implement-issue/7",
		},
		{
			name: "copied from the other place", job: map[string]string{"notes/result.md": "r"},
			want: map[string]string{"7/result.md": "r"}, out: core.NotesCopied, from: "notes",
		},
		{
			name: "earlier notes set aside", job: map[string]string{"implement-issue/7/result.md": "new"},
			git: map[string]string{"7/result.md": "old", "7/extra.md": "e", "8/result.md": "other"},
			want: map[string]string{
				"7/result.md": "new", prev + "result.md": "old", prev + "extra.md": "e", "8/result.md": "other",
			},
			out: core.NotesCopied, from: "implement-issue/7",
		},
		{
			name: "earlier notes of the same second", job: map[string]string{"implement-issue/7/result.md": "new"},
			git: map[string]string{"7/result.md": "old", prev + "result.md": "older"},
			want: map[string]string{
				"7/result.md": "new", prev + "result.md": "older", "7.prev-20261216T134343Z-2/result.md": "old",
			},
			out: core.NotesCopied, from: "implement-issue/7",
		},
		{
			name: "already copied", job: map[string]string{"implement-issue/7/result.md": "r"},
			git: map[string]string{"7/result.md": "r"}, want: map[string]string{"7/result.md": "r"}, out: core.NotesAlreadyKept,
		},
		{
			name: "job directory gone", git: map[string]string{"7/result.md": "r"},
			want: map[string]string{"7/result.md": "r"}, out: core.NotesAlreadyKept,
		},
		{
			name: "no notes, earlier ones do not count", job: map[string]string{"scratch": "x"},
			git: map[string]string{"7/result.md": "old"}, want: map[string]string{"7/result.md": "old"}, out: core.NotesNone,
		},
		{name: "nothing at all", want: map[string]string{}, out: core.NotesNone},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := newTestRuntime(t)
			tmp := filepath.Join(r.jobDir("aaaa0001"), "tmp")
			git := filepath.Dir(r.keptNotes(7))

			require.NoError(t, os.MkdirAll(git, 0o750))

			for name, data := range tt.job {
				writeFile(t, data, tmp, filepath.FromSlash(name))
			}

			for name, data := range tt.git {
				writeFile(t, data, git, filepath.FromSlash(name))
			}

			want := core.NotesKept{Issue: 7, ID: "aaaa0001", Outcome: tt.out}
			if tt.out != core.NotesNone {
				want.Dir = r.keptNotes(7)
			}

			if tt.from != "" {
				want.From = filepath.Join(tmp, filepath.FromSlash(tt.from))
			}

			got, err := r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: "aaaa0001"})

			require.NoError(t, err)
			assert.Equal(t, want, got)
			assert.Equal(t, tt.want, tree(t, git))

			// Again, before and after claude rm: nothing changes.
			if want.From, want.Outcome = "", core.NotesAlreadyKept; tt.out == core.NotesNone {
				want.Outcome = core.NotesNone
			}

			got, err = r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: "aaaa0001"})

			require.NoError(t, err)
			assert.Equal(t, want, got)
			assert.Equal(t, tt.want, tree(t, git))

			if tt.out == core.NotesNone {
				return
			}

			require.NoError(t, os.RemoveAll(r.jobDir("aaaa0001")))

			got, err = r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: "aaaa0001"})

			require.NoError(t, err)
			assert.Equal(t, want, got)
			assert.Equal(t, tt.want, tree(t, git))
		})
	}
}

func TestRuntime_KeepNotes_Copy(t *testing.T) {
	r, _ := newTestRuntime(t)
	src := filepath.Join(r.jobDir("aaaa0001"), "tmp", "notes")
	written := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	writeFile(t, "status: failed x", src, resultFile)
	require.NoError(t, os.Chtimes(filepath.Join(src, resultFile), written, written))
	require.NoError(t, os.Symlink(resultFile, filepath.Join(src, "link")))
	require.NoError(t, os.MkdirAll(r.keptNotes(7), 0o750))

	_, err := r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: "aaaa0001"})
	require.NoError(t, err)

	info, err := os.Stat(filepath.Join(r.keptNotes(7), resultFile))
	require.NoError(t, err)
	assert.True(t, info.ModTime().Equal(written), "the time tells whose result it is")

	target, err := os.Readlink(filepath.Join(r.keptNotes(7), "link"))
	require.NoError(t, err)
	assert.Equal(t, resultFile, target)

	entries, err := os.ReadDir(filepath.Dir(r.keptNotes(7)))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "an empty directory is no earlier notes")
}

// Whatever fails, the notes stay where they are and the git directory is as it was.
func TestRuntime_KeepNotes_Fails(t *testing.T) {
	tests := []struct {
		setup   func(t *testing.T, r *Runtime, notes string)
		name    string
		wantErr string
	}{
		{
			name: "split",
			setup: func(t *testing.T, _ *Runtime, notes string) {
				t.Helper()
				writeFile(t, "x", notes, "..", "..", "notes", "log.md")
			},
			wantErr: "notes split between ",
		},
		{
			name: "unreadable file",
			setup: func(t *testing.T, _ *Runtime, notes string) {
				t.Helper()

				if os.Geteuid() == 0 {
					t.Skip("root reads every file")
				}

				require.NoError(t, os.Chmod(filepath.Join(notes, "log.md"), 0))
			},
			wantErr: "permission denied",
		},
		{
			name: "git directory not writable",
			setup: func(t *testing.T, r *Runtime, _ string) {
				t.Helper()

				if os.Geteuid() == 0 {
					t.Skip("root writes everywhere")
				}

				dir := filepath.Dir(r.keptNotes(7))
				require.NoError(t, os.Chmod(dir, 0o500))
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			},
			wantErr: "failed to make a directory for the copy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := newTestRuntime(t)
			notes := filepath.Join(r.jobDir("aaaa0001"), "tmp", "implement-issue", "7")

			writeFile(t, "log", notes, "log.md")
			writeFile(t, "old", r.keptNotes(7), "log.md")
			tt.setup(t, r, notes)

			_, err := r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: "aaaa0001"})

			require.ErrorContains(t, err, tt.wantErr)
			assert.Equal(t, map[string]string{"7/log.md": "old"}, tree(t, filepath.Dir(r.keptNotes(7))))
			assert.FileExists(t, filepath.Join(notes, "log.md"))

			entries, err := os.ReadDir(filepath.Dir(r.keptNotes(7)))
			require.NoError(t, err)
			assert.Len(t, entries, 1, "no half copy is left")
		})
	}
}

func TestSplitNotesError(t *testing.T) {
	r, _ := newTestRuntime(t)
	tmp := filepath.Join(r.jobDir("aaaa0001"), "tmp")

	writeFile(t, "a", tmp, "implement-issue", "7", "log.md")
	writeFile(t, "b", tmp, "notes", "log.md")

	_, err := r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: "aaaa0001"})

	var split *SplitNotesError

	require.ErrorAs(t, err, &split)
	assert.EqualError(t, err, "notes split between "+filepath.Join(tmp, "implement-issue", "7")+" and "+filepath.Join(tmp, "notes"))
}

func TestSameTree(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	writeFile(t, "x", a, "f")
	writeFile(t, "y", b, "f")

	require.ErrorIs(t, sameTree(a, b), ErrCopyDiffers)

	writeFile(t, "x", b, "f")
	require.NoError(t, sameTree(a, b))

	writeFile(t, "x", b, "g")
	require.ErrorIs(t, sameTree(a, b), ErrCopyDiffers)
	require.ErrorIs(t, sameTree(a, filepath.Join(b, "none")), fs.ErrNotExist)
}
