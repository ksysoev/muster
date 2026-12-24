package workfiles

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// writeFileAt writes data to the file at the path made of elem and sets its modification time to at.
func writeFileAt(t *testing.T, at time.Time, data string, elem ...string) {
	t.Helper()

	writeFile(t, data, elem...)
	require.NoError(t, os.Chtimes(filepath.Join(elem...), at, at))
}

func TestResult(t *testing.T) {
	requested := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	fixed := requested.Add(time.Hour)
	prOpen := "status: pr-open https://example.com/pr/1 ci=green\n"
	want := core.WorkerFinished{Issue: 7, ID: "w1", Status: core.ResultPROpen, PRURL: "https://example.com/pr/1", CI: "green"}

	tests := []struct {
		// write puts files in the job notes and the kept notes and returns the job.
		write  func(t *testing.T, notes, kept string) Job
		want   core.WorkerFinished
		name   string
		worker core.Worker
	}{
		{
			name:  "no notes in the job",
			write: func(*testing.T, string, string) Job { return Job{} },
		},
		{
			name: "kept result not read while the job is there",
			write: func(t *testing.T, _, kept string) Job {
				t.Helper()

				writeFileAt(t, requested.Add(time.Minute), prOpen, kept, ResultFile)

				return Job{}
			},
		},
		{
			name: "notes without a result",
			write: func(t *testing.T, notes, _ string) Job {
				t.Helper()

				writeFile(t, "log", notes, "log.md")

				return Job{Notes: notes}
			},
		},
		{
			name: "blank result",
			write: func(t *testing.T, notes, _ string) Job {
				t.Helper()

				writeFile(t, " \n", notes, ResultFile)

				return Job{Notes: notes}
			},
		},
		{
			name: "result in the job",
			write: func(t *testing.T, notes, _ string) Job {
				t.Helper()

				writeFile(t, prOpen, notes, ResultFile)

				return Job{Notes: notes}
			},
			want: want,
		},
		{
			name: "result in the job older than the worker counts",
			write: func(t *testing.T, notes, _ string) Job {
				t.Helper()

				writeFileAt(t, requested.Add(-time.Hour), prOpen, notes, ResultFile)

				return Job{Notes: notes}
			},
			want: want,
		},
		{
			name: "line that cannot be read counts as failed",
			write: func(t *testing.T, notes, _ string) Job {
				t.Helper()

				writeFile(t, "done", notes, ResultFile)

				return Job{Notes: notes}
			},
			want: core.WorkerFinished{
				Issue: 7, ID: "w1", Status: core.ResultFailed, Reason: `cannot read the first line of result.md: "done"`,
			},
		},
		{
			name: "job gone and nothing kept",
			write: func(*testing.T, string, string) Job {
				return Job{Gone: true}
			},
		},
		{
			name: "kept result of the worker",
			write: func(t *testing.T, _, kept string) Job {
				t.Helper()

				writeFileAt(t, requested.Add(time.Minute), prOpen, kept, ResultFile)

				return Job{Gone: true}
			},
			want: want,
		},
		{
			name: "kept result within the slack",
			write: func(t *testing.T, _, kept string) Job {
				t.Helper()

				writeFileAt(t, requested.Add(-slack), prOpen, kept, ResultFile)

				return Job{Gone: true}
			},
			want: want,
		},
		{
			name: "kept notes of an earlier worker",
			write: func(t *testing.T, _, kept string) Job {
				t.Helper()

				writeFileAt(t, requested.Add(-time.Minute), prOpen, kept, ResultFile)

				return Job{Gone: true}
			},
		},
		{
			name: "kept result of an earlier worker next to a newer file",
			write: func(t *testing.T, _, kept string) Job {
				t.Helper()

				writeFileAt(t, requested.Add(-time.Minute), prOpen, kept, ResultFile)
				writeFileAt(t, requested.Add(time.Minute), "x", kept, "brief.md")

				return Job{Gone: true}
			},
		},
		{
			name: "result the fix is for",
			write: func(t *testing.T, notes, _ string) Job {
				t.Helper()

				writeFileAt(t, fixed.Add(-time.Minute), prOpen, notes, ResultFile)

				return Job{Notes: notes}
			},
			worker: core.Worker{Fix: core.Fix{StartedAt: fixed}},
		},
		{
			name: "kept result the fix is for",
			write: func(t *testing.T, _, kept string) Job {
				t.Helper()

				writeFileAt(t, fixed.Add(-time.Minute), prOpen, kept, ResultFile)

				return Job{Gone: true}
			},
			worker: core.Worker{Fix: core.Fix{StartedAt: fixed}},
		},
		{
			name: "result after the fix",
			write: func(t *testing.T, notes, _ string) Job {
				t.Helper()

				writeFileAt(t, fixed.Add(time.Minute), prOpen, notes, ResultFile)

				return Job{Notes: notes}
			},
			worker: core.Worker{Fix: core.Fix{StartedAt: fixed}},
			want:   want,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			git := t.TempDir()
			job := tt.write(t, filepath.Join(t.TempDir(), "notes"), KeptNotes(git, 7))

			w := tt.worker
			w.Issue, w.ID, w.RequestedAt = 7, "w1", requested

			got, found, err := Result(git, &w, job)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.want != core.WorkerFinished{}, found)
		})
	}
}

func TestResult_Unreadable(t *testing.T) {
	git, notes := t.TempDir(), t.TempDir()

	// A directory in the place of the file can be found and not read.
	require.NoError(t, os.Mkdir(filepath.Join(notes, ResultFile), 0o750))

	got, found, err := Result(git, &core.Worker{Issue: 7, ID: "w1"}, Job{Notes: notes})

	require.ErrorContains(t, err, "failed to read the result of session w1: ")
	assert.False(t, found)
	assert.Empty(t, got)
}

func TestNotesDir(t *testing.T) {
	requested := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		keptAt  time.Time
		name    string
		notes   string
		want    string
		gone    bool
		wantErr bool
	}{
		{name: "notes in the job", notes: "job", keptAt: requested, want: "job"},
		{name: "notes in the job that is gone", notes: "job", gone: true, keptAt: requested, want: "job"},
		{name: "job there without notes", keptAt: requested},
		{name: "job gone, nothing kept", gone: true},
		{name: "job gone, kept by the worker", gone: true, keptAt: requested.Add(time.Minute), want: "kept"},
		{name: "job gone, kept within the slack", gone: true, keptAt: requested.Add(-slack), want: "kept"},
		{name: "job gone, kept by an earlier worker", gone: true, keptAt: requested.Add(-time.Minute)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			git := t.TempDir()
			kept := KeptNotes(git, 7)

			if !tt.keptAt.IsZero() {
				writeFileAt(t, tt.keptAt, "log", kept, "sub", "log.md")
			}

			want := tt.want
			if want == "kept" {
				want = kept
			}

			got, err := NotesDir(git, &core.Worker{Issue: 7, RequestedAt: requested}, Job{Notes: tt.notes, Gone: tt.gone})

			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

func TestNotesDir_KeptUnreadable(t *testing.T) {
	git := t.TempDir()

	// A file in the place of a directory above the kept notes can be found and not walked.
	writeFile(t, "x", git, SkillNotes)

	got, err := NotesDir(git, &core.Worker{Issue: 7}, Job{Gone: true})

	require.ErrorContains(t, err, "failed to read the kept notes of issue #7: ")
	assert.Empty(t, got)

	kept, err := Keep(git, core.KeepNotes{Issue: 7, ID: "w1"}, Job{Gone: true}, time.Now())

	require.ErrorContains(t, err, "failed to read the kept notes of issue #7: ")
	assert.Equal(t, core.NotesKept{}, kept)
}

func TestKeep(t *testing.T) {
	now := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	requested := now.Add(-time.Hour)
	cmd := core.KeepNotes{Issue: 7, ID: "w1", RequestedAt: requested}

	tests := []struct {
		// write puts files in the job notes and the kept notes and returns the job.
		write    func(t *testing.T, notes, kept string) Job
		name     string
		outcome  core.NotesOutcome
		wantKept string
		wantPrev []string
		fromJob  bool
	}{
		{
			name:    "no notes",
			write:   func(*testing.T, string, string) Job { return Job{} },
			outcome: core.NotesNone,
		},
		{
			name: "job gone, kept by an earlier worker",
			write: func(t *testing.T, _, kept string) Job {
				t.Helper()

				writeFileAt(t, requested.Add(-time.Minute), "old", kept, "log.md")

				return Job{Gone: true}
			},
			outcome:  core.NotesNone,
			wantKept: "old",
		},
		{
			name: "job gone, notes in the kept place",
			write: func(t *testing.T, _, kept string) Job {
				t.Helper()

				writeFileAt(t, requested.Add(time.Minute), "mine", kept, "log.md")

				return Job{Gone: true}
			},
			outcome:  core.NotesAlreadyKept,
			wantKept: "mine",
		},
		{
			name: "kept place holds the same tree",
			write: func(t *testing.T, notes, kept string) Job {
				t.Helper()

				writeFile(t, "mine", notes, "log.md")
				writeFile(t, "mine", kept, "log.md")
				writeFile(t, "more", kept, "extra.md")

				return Job{Notes: notes}
			},
			outcome:  core.NotesAlreadyKept,
			wantKept: "mine",
		},
		{
			name: "copied to a new place",
			write: func(t *testing.T, notes, _ string) Job {
				t.Helper()

				writeFile(t, "mine", notes, "log.md")

				return Job{Notes: notes}
			},
			outcome:  core.NotesCopied,
			wantKept: "mine",
			fromJob:  true,
		},
		{
			name: "copied over the notes of an earlier worker",
			write: func(t *testing.T, notes, kept string) Job {
				t.Helper()

				writeFile(t, "mine", notes, "log.md")
				writeFile(t, "old", kept, "log.md")

				return Job{Notes: notes}
			},
			outcome:  core.NotesCopied,
			wantKept: "mine",
			wantPrev: []string{"7.prev-20261222T110000Z"},
			fromJob:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			git, notes := t.TempDir(), filepath.Join(t.TempDir(), "notes")
			dest := KeptNotes(git, 7)
			job := tt.write(t, notes, dest)

			want := core.NotesKept{Issue: 7, ID: "w1", Outcome: tt.outcome}
			if tt.outcome != core.NotesNone {
				want.Dir = dest
			}

			if tt.fromJob {
				want.From = notes
			}

			got, err := Keep(git, cmd, job, now)

			require.NoError(t, err)
			assert.Equal(t, want, got)

			if tt.wantKept == "" {
				assert.NoDirExists(t, dest)
			} else {
				data, err := os.ReadFile(filepath.Join(dest, "log.md"))
				require.NoError(t, err)
				assert.Equal(t, tt.wantKept, string(data))
			}

			var prev []string

			entries, _ := os.ReadDir(filepath.Dir(dest))
			for _, e := range entries {
				if e.Name() != "7" {
					prev = append(prev, e.Name())
				}
			}

			assert.Equal(t, tt.wantPrev, prev)

			if tt.fromJob {
				assert.FileExists(t, filepath.Join(notes, "log.md"), "the notes in the job are never deleted")
			}
		})
	}
}

func TestKeep_CopyFails(t *testing.T) {
	git, notes := t.TempDir(), t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")

	writeFile(t, "x", outside)
	require.NoError(t, os.Symlink(outside, filepath.Join(notes, "link")))

	got, err := Keep(git, core.KeepNotes{Issue: 7, ID: "w1"}, Job{Notes: notes}, time.Now())

	require.ErrorIs(t, err, ErrLinkOutside)
	assert.Equal(t, core.NotesKept{}, got)
	assert.NoDirExists(t, KeptNotes(git, 7))
}
