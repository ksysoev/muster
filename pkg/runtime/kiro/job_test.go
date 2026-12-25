package kiro

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// claimSession makes the job directory and the worktree of a worker for issue 10 whose job claims the session id of
// the worker for issue 7, asks a question and has a result about issue 7. Its name sorts before issue-7. It returns a
// function that checks that nothing in either directory was changed.
func (tr *testRepo) claimSession(t *testing.T) (untouched func(t *testing.T)) {
	t.Helper()

	dir, worktree := tr.r.jobDir("issue-10"), tr.r.worktreePath("issue-10")
	writeFile(t, "work\n", worktree, "work.txt")
	writeFile(t, strings.ReplaceAll(readOr(fixture(t, "question")), questionID, doneID), dir, streamFile)
	writeFile(t, "status: pr-open https://github.com/o/repo/pull/99\n", jobNotes(dir, 7), "result.md")
	writeFile(t, "log of issue 10\n", jobNotes(dir, 10), "log.md")
	require.NoError(t, writeJob(dir, &job{
		Issue: 10, Worktree: "issue-10", WorktreePath: worktree, SessionID: doneID, TrustFlag: "--trust-all-tools",
	}))

	jobBefore, worktreeBefore := files(t, dir), files(t, worktree)

	return func(t *testing.T) {
		t.Helper()

		require.DirExists(t, dir)
		require.DirExists(t, worktree)
		assert.Equal(t, jobBefore, files(t, dir), "the other job directory is left as it is")
		assert.Equal(t, worktreeBefore, files(t, worktree), "the other worktree is left as it is")
	}
}

// PrepareFix does its work in the job directory of the worker's own worktree and does not wait for the kiro-cli of
// another worker whose job claims the session id.
func TestRuntime_PrepareFix_TwoJobs(t *testing.T) {
	tr := newTestRepo(t)
	tr.r.endWait = 200 * time.Millisecond
	tr.finishedWorker(t)
	untouched := tr.claimSession(t)
	tr.runFake(t, tr.r.worktreePath("issue-10"), "chat", "Keep your notes in "+jobNotes(tr.r.jobDir("issue-10"), 10)+".")

	path, err := tr.r.PrepareFix(t.Context(), prepareCmd())

	require.NoError(t, err)

	notes := tr.r.JobNotes("issue-7", 7)
	assert.Equal(t, filepath.Join(notes, "merge-fix-1.md"), path)
	assert.Equal(t, "CI failed: lint", readOr(path))
	assert.Equal(t, prOpen+"\n", readOr(filepath.Join(notes, "result-1.md")))
	assert.NoFileExists(t, filepath.Join(notes, "result.md"))
	untouched(t)
}

// A worker whose own job.json is missing, names another session or is damaged is never given the job of another worker
// that claims its session id: nothing is read from that job directory, and it and its worktree are left as they are.
func TestRuntime_OwnJobNotFound(t *testing.T) {
	const (
		missing      = "missing"
		otherSession = "another session"
		damaged      = "damaged"
	)

	spoil := func(t *testing.T, dir, how string) {
		t.Helper()

		switch how {
		case missing:
			require.NoError(t, os.Remove(filepath.Join(dir, jobFile)))
		case otherSession:
			j, err := readJob(dir)
			require.NoError(t, err)

			j.SessionID = "sess_other"
			require.NoError(t, writeJob(dir, &j))
		case damaged:
			writeFile(t, "{", dir, jobFile)
		}
	}

	// notSent checks the error of a call that sends a worker something.
	notSent := func(t *testing.T, err error, how string) {
		t.Helper()
		require.ErrorIs(t, err, core.ErrNotSent)

		if how == damaged {
			require.ErrorContains(t, err, "failed to read the job of")
		} else {
			require.ErrorContains(t, err, "no job of session "+doneID)
		}
	}

	calls := []struct {
		check func(t *testing.T, tr *testRepo, how string)
		name  string
	}{
		{name: "ObserveWorkers", check: func(t *testing.T, tr *testRepo, how string) {
			t.Helper()

			obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker(doneID, time.Now().Add(-time.Minute))})

			if how == damaged {
				require.ErrorIs(t, err, core.ErrWorkersUnreadable)
				assert.Empty(t, obs)

				return
			}

			require.NoError(t, err)
			require.Len(t, obs, 1)
			assert.Nil(t, obs[0].Finished)
			assert.Equal(t, core.WorkerObserved{Issue: 7, ID: doneID, State: core.WorkerEnded, EndState: core.EndGone}, obs[0].Observed)
		}},
		{name: "ReadResults", check: func(t *testing.T, tr *testRepo, how string) {
			t.Helper()

			results, err := tr.r.ReadResults(t.Context(), []core.Worker{worker(doneID, time.Now().Add(-time.Minute))})

			assert.Equal(t, how == damaged, err != nil, err)
			assert.Empty(t, results)
		}},
		{name: "SendMessage", check: func(t *testing.T, tr *testRepo, how string) {
			t.Helper()

			err := tr.r.SendMessage(t.Context(), core.SendMessage{ID: doneID, Worktree: "issue-7", Issue: 7, Text: "blue"})
			notSent(t, err, how)
		}},
		{name: "SendFix", check: func(t *testing.T, tr *testRepo, how string) {
			t.Helper()

			err := tr.r.SendFix(t.Context(), core.DeliverFix{ID: doneID, Worktree: "issue-7", Issue: 7, Text: "failed CI"})
			notSent(t, err, how)
		}},
		{name: "PrepareFix", check: func(t *testing.T, tr *testRepo, how string) {
			t.Helper()

			_, err := tr.r.PrepareFix(t.Context(), prepareCmd())
			notSent(t, err, how)
			assertNotesUntouched(t, tr)
		}},
		{name: "KeepNotes", check: func(t *testing.T, tr *testRepo, how string) {
			t.Helper()

			kept := filepath.Join(tr.gitDir, "implement-issue", "7")

			got, err := tr.r.KeepNotes(t.Context(),
				core.KeepNotes{Issue: 7, ID: doneID, Worktree: "issue-7", RequestedAt: time.Now().Add(-time.Minute)})

			if how == damaged {
				require.ErrorContains(t, err, "failed to read the job of")
				assert.NoDirExists(t, kept)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, core.NotesCopied, got.Outcome)
			assert.Equal(t, tr.r.JobNotes("issue-7", 7), got.From)
			assert.Equal(t, prOpen+"\n", readOr(filepath.Join(kept, "result.md")))
		}},
		{name: "RemoveWorker", check: func(t *testing.T, tr *testRepo, how string) {
			t.Helper()

			err := tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: doneID, Worktree: "issue-7"})

			if how == damaged {
				require.ErrorContains(t, err, "failed to read the job of")
				assert.DirExists(t, tr.r.jobDir("issue-7"))
				assert.DirExists(t, tr.r.worktreePath("issue-7"))

				return
			}

			require.NoError(t, err)
			assert.NoDirExists(t, tr.r.jobDir("issue-7"))
			assert.NoDirExists(t, tr.r.worktreePath("issue-7"))
		}},
		{name: "RemoveWorker without a job directory", check: func(t *testing.T, tr *testRepo, _ string) {
			t.Helper()
			require.NoError(t, os.RemoveAll(tr.r.jobDir("issue-7")))

			require.NoError(t, tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: doneID, Worktree: "issue-7"}))
			assert.NoDirExists(t, tr.r.worktreePath("issue-7"))
		}},
	}

	for _, c := range calls {
		for _, how := range []string{missing, otherSession, damaged} {
			t.Run(c.name+"/"+how, func(t *testing.T) {
				tr := newTestRepo(t)
				tr.finishedWorker(t)
				spoil(t, tr.r.jobDir("issue-7"), how)

				untouched := tr.claimSession(t)
				t.Setenv("FAKE_RESULT", "")
				log := resumeWith(t, resumedFor(t, doneID), "0", "0")

				c.check(t, tr, how)

				assert.NoFileExists(t, log, "nothing is started")
				untouched(t)
			})
		}
	}
}
