package kiro

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// doneID is the session id of the done fixture.
const doneID = "sess_aaaa0001-0000-4000-8000-000000000001"

// prOpen is the result of a worker that opened a pull request.
const prOpen = "status: pr-open https://github.com/o/repo/pull/40"

// finishedWorker starts the worker for issue 7 with the done fixture and a result, and waits until it has exited.
func (tr *testRepo) finishedWorker(t *testing.T) {
	t.Helper()

	t.Setenv("FAKE_RESULT", prOpen)
	t.Setenv("FAKE_ISSUE", "7")
	tr.start(t, "done", "0")
	tr.awaitExit(t)
}

// prepareCmd is the command that prepares the first fix of the worker for issue 7.
func prepareCmd() core.PrepareFix {
	return core.PrepareFix{
		ID: doneID, Worktree: "issue-7", Issue: 7, File: "merge-fix-1.md", Aside: "result-1.md", Details: "CI failed: lint",
	}
}

func TestRuntime_PrepareFix(t *testing.T) {
	tr := newTestRepo(t)
	tr.finishedWorker(t)
	notes := tr.r.JobNotes("issue-7", 7)

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker(doneID, time.Now())})
	require.NoError(t, err)
	require.Len(t, obs, 1)
	require.NotNil(t, obs[0].Finished, "the worker has a result before")

	for range 2 {
		path, err := tr.r.PrepareFix(t.Context(), prepareCmd())
		require.NoError(t, err, "it is safe to repeat")
		assert.Equal(t, filepath.Join(notes, "merge-fix-1.md"), path)
		assert.True(t, filepath.IsAbs(path))

		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "CI failed: lint", string(data))

		data, err = os.ReadFile(filepath.Join(notes, "result-1.md"))
		require.NoError(t, err)
		assert.Equal(t, prOpen+"\n", string(data))
		assert.NoFileExists(t, filepath.Join(notes, "result.md"))
	}

	obs, err = tr.r.ObserveWorkers(t.Context(), []core.Worker{worker(doneID, time.Now())})
	require.NoError(t, err)
	require.Len(t, obs, 1)
	assert.Nil(t, obs[0].Finished, "the result is set aside")
}

func TestRuntime_PrepareFix_AsideTaken(t *testing.T) {
	tr := newTestRepo(t)
	tr.finishedWorker(t)
	notes := tr.r.JobNotes("issue-7", 7)
	writeFile(t, "earlier\n", notes, "result-1.md")

	_, err := tr.r.PrepareFix(t.Context(), prepareCmd())
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(notes, "result-1.md"))
	require.NoError(t, err)
	assert.Equal(t, prOpen+"\n", string(data))

	prev, err := filepath.Glob(filepath.Join(notes, "result-1.md.prev-*"))
	require.NoError(t, err)
	require.Len(t, prev, 1, "what was there is set aside")

	data, err = os.ReadFile(prev[0])
	require.NoError(t, err)
	assert.Equal(t, "earlier\n", string(data))
}

func TestRuntime_PrepareFix_Refused(t *testing.T) {
	tests := []struct {
		change func(t *testing.T, tr *testRepo, cmd *core.PrepareFix)
		name   string
		want   string
		gone   bool
	}{
		{name: "no file", want: `invalid file name ""`, change: func(_ *testing.T, _ *testRepo, cmd *core.PrepareFix) { cmd.File = "" }},
		{
			name: "the result", want: "invalid file name",
			change: func(_ *testing.T, _ *testRepo, cmd *core.PrepareFix) { cmd.Aside = "result.md" },
		},
		{name: "a directory", want: "invalid file name", change: func(_ *testing.T, _ *testRepo, cmd *core.PrepareFix) { cmd.File = "a/b.md" }},
		{name: "outside", want: "invalid file name", change: func(_ *testing.T, _ *testRepo, cmd *core.PrepareFix) { cmd.Aside = ".." }},
		{
			name: "no job", want: "no job of session sess_other", gone: true,
			change: func(_ *testing.T, _ *testRepo, cmd *core.PrepareFix) { cmd.ID = "sess_other" },
		},
		{
			name: "the worktree is gone", want: "is gone", gone: true,
			change: func(t *testing.T, tr *testRepo, _ *core.PrepareFix) {
				t.Helper()
				require.NoError(t, os.RemoveAll(tr.r.worktreePath("issue-7")))
			},
		},
		{
			name: "the job names a path that is not there", want: "names the worktree", gone: true,
			change: func(t *testing.T, tr *testRepo, _ *core.PrepareFix) {
				t.Helper()
				tr.renameWorktree(t, "issue-7", filepath.Join(tr.dir, "moved", "issue-7"))
			},
		},
		{
			name: "the job names the worktree of another worker", want: "names the worktree", gone: true,
			change: func(t *testing.T, tr *testRepo, _ *core.PrepareFix) {
				t.Helper()
				require.NoError(t, os.MkdirAll(tr.r.worktreePath("issue-10"), 0o750))
				tr.renameWorktree(t, "issue-10", tr.r.worktreePath("issue-10"))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			tr.finishedWorker(t)

			cmd := prepareCmd()
			tt.change(t, tr, &cmd)

			path, err := tr.r.PrepareFix(t.Context(), cmd)

			assert.Empty(t, path)
			require.ErrorIs(t, err, core.ErrNotSent)
			require.ErrorContains(t, err, tt.want)
			assert.Equal(t, tt.gone, errors.Is(err, core.ErrWorkerGone))
			assertNotesUntouched(t, tr)
		})
	}
}

// renameWorktree makes the job of the worker for issue 7 name another worktree, called name at path.
func (tr *testRepo) renameWorktree(t *testing.T, name, path string) {
	t.Helper()

	dir := tr.r.jobDir("issue-7")
	j, err := readJob(dir)
	require.NoError(t, err)

	j.Worktree, j.WorktreePath = name, path
	require.NoError(t, writeJob(dir, &j))
}

func TestRuntime_PrepareFix_Busy(t *testing.T) {
	tr := newTestRepo(t)
	tr.r.endWait = 200 * time.Millisecond

	t.Setenv("FAKE_RESULT", prOpen)
	t.Setenv("FAKE_ISSUE", "7")
	tr.start(t, "done", "30")
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(tr.r.JobNotes("issue-7", 7), "result.md"))
		return err == nil
	}, 10*time.Second, 10*time.Millisecond)

	path, err := tr.r.PrepareFix(t.Context(), prepareCmd())

	assert.Empty(t, path)
	require.ErrorIs(t, err, core.ErrNotSent)
	require.ErrorIs(t, err, ErrBusy)
	require.NotErrorIs(t, err, core.ErrWorkerGone, "the worker may get a fix later")
	assertNotesUntouched(t, tr)
}

func TestRuntime_PrepareFix_Unsure(t *testing.T) {
	t.Run("the processes cannot be listed", func(t *testing.T) {
		tr := newTestRepo(t)
		tr.r.endWait = 200 * time.Millisecond
		tr.finishedWorker(t)
		t.Setenv("PATH", t.TempDir())

		path, err := tr.r.PrepareFix(t.Context(), prepareCmd())

		assert.Empty(t, path)
		require.ErrorIs(t, err, core.ErrNotSent)
		require.ErrorIs(t, err, ErrBusy)
		require.ErrorContains(t, err, "cannot list the processes")
		assertNotesUntouched(t, tr)
	})

	t.Run("canceled", func(t *testing.T) {
		tr := newTestRepo(t)
		tr.finishedWorker(t)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		path, err := tr.r.PrepareFix(ctx, prepareCmd())

		assert.Empty(t, path)
		require.ErrorIs(t, err, core.ErrNotSent)
		require.ErrorIs(t, err, context.Canceled)
		assertNotesUntouched(t, tr)
	})
}

// assertNotesUntouched checks that the notes of the worker for issue 7 have its result and nothing else.
func assertNotesUntouched(t *testing.T, tr *testRepo) {
	t.Helper()

	entries, err := os.ReadDir(tr.r.JobNotes("issue-7", 7))
	require.NoError(t, err)
	require.Len(t, entries, 1, "nothing is written")
	assert.Equal(t, "result.md", entries[0].Name())
}
