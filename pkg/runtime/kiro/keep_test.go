package kiro

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestRuntime_KeepNotes(t *testing.T) {
	tests := []struct {
		name     string
		earlier  string
		wantPrev bool
	}{
		{name: "copied"},
		{name: "earlier notes set aside", earlier: "an earlier worker's log", wantPrev: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			t.Setenv("FAKE_RESULT", "status: pr-open https://github.com/o/repo/pull/40")
			t.Setenv("FAKE_ISSUE", "7")

			requested := time.Now().Add(-time.Minute)
			ref := tr.start(t, "done", "0")
			notes := tr.r.JobNotes("issue-7", 7)
			writeFile(t, "## Phase 7: PR\n", notes, "log.md")

			kept := filepath.Join(tr.gitDir, "implement-issue", "7")
			if tt.earlier != "" {
				writeFile(t, tt.earlier, kept, "log.md")
			}

			cmd := core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: requested}

			got, err := tr.r.KeepNotes(t.Context(), cmd)

			require.NoError(t, err)
			assert.Equal(t, core.NotesKept{Issue: 7, ID: ref.ID, Outcome: core.NotesCopied, Dir: kept, From: notes}, got)
			assert.Equal(t, "## Phase 7: PR\n", readOr(filepath.Join(kept, "log.md")))
			assert.FileExists(t, filepath.Join(kept, "result.md"))

			prev, err := filepath.Glob(kept + ".prev-*")
			require.NoError(t, err)

			if tt.wantPrev {
				require.Len(t, prev, 1)
				assert.Equal(t, tt.earlier, readOr(filepath.Join(prev[0], "log.md")), "earlier notes are never deleted")
			} else {
				assert.Empty(t, prev)
			}

			// It is safe to repeat, also once the job directory is gone.
			got, err = tr.r.KeepNotes(t.Context(), cmd)
			require.NoError(t, err)
			assert.Equal(t, core.NotesAlreadyKept, got.Outcome)

			require.NoError(t, os.RemoveAll(tr.r.jobDir("issue-7")))

			got, err = tr.r.KeepNotes(t.Context(), cmd)
			require.NoError(t, err)
			assert.Equal(t, core.NotesKept{Issue: 7, ID: ref.ID, Outcome: core.NotesAlreadyKept, Dir: kept}, got)
		})
	}
}

func TestRuntime_KeepNotes_None(t *testing.T) {
	tr := newTestRepo(t)
	ref := tr.start(t, "done", "0")

	got, err := tr.r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: time.Now()})

	require.NoError(t, err)
	assert.Equal(t, core.NotesNone, got.Outcome)
}

func TestRuntime_KeepNotes_Refused(t *testing.T) {
	tests := []struct {
		want   error
		name   string
		stream string
		sleep  string
	}{
		{name: "still working", stream: "working", sleep: "30", want: ErrStillWorking},
		{name: "asks a question", stream: "question", sleep: "0", want: ErrAsksQuestion},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			tr.r.endWait = 100 * time.Millisecond
			ref := tr.start(t, tt.stream, tt.sleep)
			writeFile(t, "x", tr.r.JobNotes("issue-7", 7), "log.md")

			_, err := tr.r.KeepNotes(t.Context(),
				core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: time.Now().Add(-time.Minute)})

			require.ErrorIs(t, err, tt.want)
			assert.NoDirExists(t, filepath.Join(tr.gitDir, "implement-issue", "7"), "nothing is copied")
		})
	}
}

// A question at the end of the stream is answered when the result is newer: the user answered in the resumed session,
// which writes no stream, and the worker finished there.
func TestRuntime_KeepNotes_QuestionAnswered(t *testing.T) {
	tr := newTestRepo(t)
	ref := tr.start(t, "question", "0")
	tr.awaitExit(t)

	stream := filepath.Join(tr.r.jobDir("issue-7"), streamFile)
	asked := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(stream, asked, asked))

	notes := tr.r.JobNotes("issue-7", 7)
	writeFile(t, "status: pr-open https://github.com/o/repo/pull/40", notes, "result.md")

	got, err := tr.r.KeepNotes(t.Context(),
		core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: time.Now().Add(-2 * time.Hour)})

	require.NoError(t, err)
	assert.Equal(t, core.NotesCopied, got.Outcome)
	assert.FileExists(t, filepath.Join(tr.gitDir, "implement-issue", "7", "result.md"))
}

// A job directory that does not name the worker's session is the one RemoveWorker deletes by the name of the worktree,
// so its notes are kept first.
func TestRuntime_KeepNotes_ByWorktree(t *testing.T) {
	tests := []struct {
		damage func(t *testing.T, dir string)
		name   string
	}{
		{
			name: "no session id",
			damage: func(t *testing.T, dir string) {
				t.Helper()

				j, err := readJob(dir)
				require.NoError(t, err)

				j.SessionID = ""
				require.NoError(t, writeJob(dir, &j))
				require.NoError(t, os.WriteFile(filepath.Join(dir, streamFile), nil, 0o600))
			},
		},
		{
			name: "no job",
			damage: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(dir, jobFile)))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			ref := tr.start(t, "done", "0")
			tr.awaitExit(t)

			dir := tr.r.jobDir("issue-7")
			notes := tr.r.JobNotes("issue-7", 7)
			writeFile(t, "## Phase 7: PR\n", notes, "log.md")
			tt.damage(t, dir)

			kept := filepath.Join(tr.gitDir, "implement-issue", "7")
			cmd := core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: time.Now().Add(-time.Minute)}

			got, err := tr.r.KeepNotes(t.Context(), cmd)

			require.NoError(t, err)
			assert.Equal(t, core.NotesKept{Issue: 7, ID: ref.ID, Outcome: core.NotesCopied, Dir: kept, From: notes}, got)
			assert.Equal(t, "## Phase 7: PR\n", readOr(filepath.Join(kept, "log.md")))

			// What RemoveWorker deletes then is kept.
			require.NoError(t, tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"}))
			assert.NoDirExists(t, dir)
			assert.Equal(t, "## Phase 7: PR\n", readOr(filepath.Join(kept, "log.md")))

			got, err = tr.r.KeepNotes(t.Context(), cmd)
			require.NoError(t, err)
			assert.Equal(t, core.NotesAlreadyKept, got.Outcome)
		})
	}
}

// The wait for the end of the turn is made for a job directory found by the name of the worktree too.
func TestRuntime_KeepNotes_ByWorktree_StillWorking(t *testing.T) {
	tr := newTestRepo(t)
	tr.r.endWait = 100 * time.Millisecond
	ref := tr.start(t, "working", "30")

	dir := tr.r.jobDir("issue-7")
	writeFile(t, "x", tr.r.JobNotes("issue-7", 7), "log.md")
	require.NoError(t, os.Remove(filepath.Join(dir, jobFile)))

	cmd := core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: time.Now().Add(-time.Minute)}

	_, err := tr.r.KeepNotes(t.Context(), cmd)

	require.ErrorIs(t, err, ErrStillWorking)
	assert.NoDirExists(t, filepath.Join(tr.gitDir, "implement-issue", "7"), "nothing is copied")
}

// A job directory of the worktree whose job names another session is deleted by RemoveWorker all the same, so its
// notes are kept too.
func TestRuntime_KeepNotes_ByWorktree_OtherSession(t *testing.T) {
	tr := newTestRepo(t)
	tr.start(t, "done", "0")
	tr.awaitExit(t)

	notes := tr.r.JobNotes("issue-7", 7)
	writeFile(t, "## Phase 7: PR\n", notes, "log.md")

	kept := filepath.Join(tr.gitDir, "implement-issue", "7")
	cmd := core.KeepNotes{Issue: 7, ID: "another", Worktree: "issue-7", RequestedAt: time.Now().Add(-time.Minute)}

	got, err := tr.r.KeepNotes(t.Context(), cmd)

	require.NoError(t, err)
	assert.Equal(t, core.NotesKept{Issue: 7, ID: "another", Outcome: core.NotesCopied, Dir: kept, From: notes}, got)

	require.NoError(t, tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: "another", Worktree: "issue-7"}))
	assert.NoDirExists(t, tr.r.jobDir("issue-7"))
	assert.Equal(t, "## Phase 7: PR\n", readOr(filepath.Join(kept, "log.md")))
}

// A removal that was cut short leaves a job directory without a job and without notes: the notes kept before it are
// still found, also when the stream that is left ends with a question, which was answered before the notes were kept.
func TestRuntime_KeepNotes_ByWorktree_RemovalCutShort(t *testing.T) {
	for _, stream := range []string{"done", "question"} {
		t.Run(stream, func(t *testing.T) {
			tr := newTestRepo(t)
			ref := tr.start(t, stream, "0")
			tr.awaitExit(t)

			dir := tr.r.jobDir("issue-7")
			asked := time.Now().Add(-time.Hour)
			require.NoError(t, os.Chtimes(filepath.Join(dir, streamFile), asked, asked))
			writeFile(t, "status: pr-open https://github.com/o/repo/pull/40", tr.r.JobNotes("issue-7", 7), "result.md")

			kept := filepath.Join(tr.gitDir, "implement-issue", "7")
			cmd := core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: time.Now().Add(-2 * time.Hour)}

			got, err := tr.r.KeepNotes(t.Context(), cmd)
			require.NoError(t, err)
			require.Equal(t, core.NotesCopied, got.Outcome)

			require.NoError(t, os.Remove(filepath.Join(dir, jobFile)))
			require.NoError(t, os.RemoveAll(filepath.Join(dir, "implement-issue")))

			got, err = tr.r.KeepNotes(t.Context(), cmd)

			require.NoError(t, err)
			assert.Equal(t, core.NotesKept{Issue: 7, ID: ref.ID, Outcome: core.NotesAlreadyKept, Dir: kept}, got)
		})
	}
}

// A question that was not answered still stops the notes of a job directory found by the name of the worktree.
func TestRuntime_KeepNotes_ByWorktree_AsksQuestion(t *testing.T) {
	tr := newTestRepo(t)
	ref := tr.start(t, "question", "0")
	tr.awaitExit(t)

	require.NoError(t, os.Remove(filepath.Join(tr.r.jobDir("issue-7"), jobFile)))

	cmd := core.KeepNotes{Issue: 7, ID: ref.ID, Worktree: "issue-7", RequestedAt: time.Now().Add(-time.Minute)}

	_, err := tr.r.KeepNotes(t.Context(), cmd)

	require.ErrorIs(t, err, ErrAsksQuestion)
}
