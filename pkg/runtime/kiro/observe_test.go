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

// The state of a worker for each recorded stream: a kiro-cli that runs, one that ended its turn and one that is gone.
func TestRuntime_ObserveWorkers_Fixtures(t *testing.T) {
	tests := []struct {
		name   string
		stream string
		sleep  string
		log    string
		want   core.WorkerObserved
	}{
		{
			name: "working", stream: "working", sleep: "30", log: "## Phase 4: implement\n",
			want: core.WorkerObserved{State: core.WorkerWorking, Step: "implementing"},
		},
		{name: "died", stream: "died", sleep: "0", want: core.WorkerObserved{State: core.WorkerEnded, EndState: core.EndFailed}},
		{
			name: "done without a result", stream: "done", sleep: "0",
			want: core.WorkerObserved{State: core.WorkerEnded, EndState: core.EndStopped},
		},
		{
			name: "permission denied", stream: "permission-denied", sleep: "0",
			want: core.WorkerObserved{State: core.WorkerEnded, EndState: core.EndStopped},
		},
		{
			name: "question", stream: "question", sleep: "0",
			want: core.WorkerObserved{State: core.WorkerBlocked, BlockedOn: core.BlockedOnQuestion, Ask: "Which color would you like me to use?"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			ref := tr.start(t, tt.stream, tt.sleep)

			if tt.sleep == "0" {
				tr.awaitExit(t)
			}

			if tt.log != "" {
				writeFile(t, tt.log, tr.r.JobNotes("issue-7", 7), "log.md")
			}

			obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker(ref.ID, time.Now().Add(-time.Minute))})

			require.NoError(t, err)
			require.Len(t, obs, 1)
			assert.Nil(t, obs[0].Finished)

			got := obs[0].Observed
			assert.False(t, got.ActiveAt.IsZero() && got.State == core.WorkerWorking, "a working worker has an activity time")
			assert.False(t, got.AskedAt.IsZero() && got.State == core.WorkerBlocked, "a question has a time")
			got.ActiveAt, got.AskedAt = time.Time{}, time.Time{}

			tt.want.Issue, tt.want.ID = 7, ref.ID
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRuntime_ObserveWorkers_Gone(t *testing.T) {
	tr := newTestRepo(t)

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker("sess_x", time.Now())})

	require.NoError(t, err)
	assert.Equal(t, []core.Observation{
		{Observed: core.WorkerObserved{Issue: 7, ID: "sess_x", State: core.WorkerEnded, EndState: core.EndGone}},
	}, obs)
}

// A process that got the id of a kiro-cli that is gone is not taken for it.
func TestRuntime_ObserveWorkers_PIDReused(t *testing.T) {
	tr := newTestRepo(t)
	dir := tr.r.jobDir("issue-7")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, writeJob(dir, &job{Issue: 7, Worktree: "issue-7", SessionID: "sess_1", PID: os.Getpid()}))
	writeFile(t, readOr(fixture(t, "died")), dir, streamFile)

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker("sess_1", time.Now())})

	require.NoError(t, err)
	require.Len(t, obs, 1)
	assert.Equal(t, core.WorkerEnded, obs[0].Observed.State)
	assert.Equal(t, core.EndFailed, obs[0].Observed.EndState)
}

func TestRuntime_ObserveWorkers_Result(t *testing.T) {
	tr := newTestRepo(t)
	t.Setenv("FAKE_RESULT", "status: pr-open https://github.com/o/repo/pull/40 ci=green")
	t.Setenv("FAKE_ISSUE", "7")

	ref := tr.start(t, "done", "0")
	tr.awaitExit(t)

	want := core.WorkerFinished{Issue: 7, ID: ref.ID, Status: core.ResultPROpen, PRURL: "https://github.com/o/repo/pull/40", CI: "green"}
	w := worker(ref.ID, time.Now().Add(-time.Minute))

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{w})
	require.NoError(t, err)
	assert.Equal(t, []core.Observation{{Finished: &want}}, obs)

	results, err := tr.r.ReadResults(t.Context(), []core.Worker{w})
	require.NoError(t, err)
	assert.Equal(t, []core.WorkerFinished{want}, results)

	// A result from before a fix was asked for is the one the fix is for.
	w.Fix.StartedAt = time.Now().Add(time.Hour)

	results, err = tr.r.ReadResults(t.Context(), []core.Worker{w})
	require.NoError(t, err)
	assert.Empty(t, results)
}

// Once the job directory is gone, the result is read from the kept notes, unless they are an earlier worker's.
func TestRuntime_result_KeptNotes(t *testing.T) {
	tr := newTestRepo(t)
	requested := time.Now()
	kept := filepath.Join(tr.gitDir, "implement-issue", "7", "result.md")
	writeFile(t, "status: stopped needs a decision", kept)

	got, found, err := tr.r.result(&core.Worker{ID: "sess_1", Issue: 7, Worktree: "issue-7", RequestedAt: requested.Add(-time.Minute)})
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, core.ResultStopped, got.Status)

	old := requested.Add(-time.Hour)
	require.NoError(t, os.Chtimes(kept, old, old))

	got, found, err = tr.r.result(&core.Worker{ID: "sess_1", Issue: 7, Worktree: "issue-7", RequestedAt: requested})
	require.NoError(t, err)
	assert.False(t, found, "an earlier worker's result")
}

func TestRuntime_ObserveWorkers_Unreadable(t *testing.T) {
	tr := newTestRepo(t)
	writeFile(t, "{not json", tr.r.jobDir("issue-7"), jobFile)

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker("sess_1", time.Now())})

	require.ErrorIs(t, err, core.ErrWorkersUnreadable)
	assert.Empty(t, obs)

	// Next to a worker that can be read, it is only left out.
	other := core.Worker{ID: "sess_2", Issue: 8, Worktree: "issue-8"}

	obs, err = tr.r.ObserveWorkers(t.Context(), []core.Worker{worker("sess_1", time.Now()), other})

	require.Error(t, err)
	require.NotErrorIs(t, err, core.ErrWorkersUnreadable)
	require.Len(t, obs, 1)
	assert.Equal(t, core.EndGone, obs[0].Observed.EndState)
}

// Nothing is read from the files of Claude Code.
func TestRuntime_ObserveWorkers_NoClaudeFiles(t *testing.T) {
	tr := newTestRepo(t)
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	writeFile(t, "status: pr-open https://github.com/o/repo/pull/1", config, "jobs", "sess_1", "tmp",
		"implement-issue", "7", "result.md")
	writeFile(t, "status: pr-open https://github.com/o/repo/pull/1", tr.dir, ".claude", "worktrees", "issue-7", "result.md")

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker("sess_1", time.Now())})

	require.NoError(t, err)
	require.Len(t, obs, 1)
	assert.Nil(t, obs[0].Finished)
	assert.Equal(t, core.EndGone, obs[0].Observed.EndState)
}

// A turn that ended with another status than success failed.
func TestRuntime_ObserveWorkers_FailedTurn(t *testing.T) {
	tr := newTestRepo(t)
	dir := tr.r.jobDir("issue-7")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, writeJob(dir, &job{Issue: 7, Worktree: "issue-7", SessionID: "sess_1", PID: 1 << 30}))
	writeFile(t, `{"type":"runFinished","data":{"sessionId":"sess_1",`+
		`"status":"error","stopReason":"max_tokens","finalText":"QUESTION: x"}}`+"\n",
		dir, streamFile)

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker("sess_1", time.Now())})

	require.NoError(t, err)
	require.Len(t, obs, 1)
	assert.Equal(t, core.WorkerBlocked, obs[0].Observed.State, "a question is asked whatever the status")

	writeFile(t, `{"type":"runFinished","data":{"sessionId":"sess_1","status":"error","stopReason":"max_tokens","finalText":"cut"}}`+"\n",
		dir, streamFile)

	obs, err = tr.r.ObserveWorkers(t.Context(), []core.Worker{worker("sess_1", time.Now())})

	require.NoError(t, err)
	require.Len(t, obs, 1)
	assert.Equal(t, core.WorkerObserved{Issue: 7, ID: "sess_1", State: core.WorkerEnded, EndState: core.EndFailed}, obs[0].Observed)
}

// A job that was not written after the session id was read has the id in its stream.
func TestRuntime_ObserveWorkers_NoSessionIDInJob(t *testing.T) {
	tr := newTestRepo(t)
	ref := tr.start(t, "working", "30")

	dir := tr.r.jobDir("issue-7")
	j, err := readJob(dir)
	require.NoError(t, err)

	j.SessionID = ""
	require.NoError(t, writeJob(dir, &j))

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker(ref.ID, time.Now().Add(-time.Minute))})

	require.NoError(t, err)
	require.Len(t, obs, 1)
	assert.Equal(t, core.WorkerWorking, obs[0].Observed.State)

	err = tr.r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: ref.ID, Worktree: "issue-7"})
	require.ErrorIs(t, err, ErrStillRunning)
	assert.DirExists(t, dir)
}

// A worker whose worktree name is empty or invalid, as a damaged log gives, is gone: a job that claims its session id is
// not taken for its own.
func TestRuntime_ObserveWorkers_NoWorktreeName(t *testing.T) {
	for _, name := range []string{"", ".", "../x"} {
		t.Run("worktree "+name, func(t *testing.T) {
			tr := newTestRepo(t)
			ref := tr.start(t, "working", "30")

			w := worker(ref.ID, time.Now().Add(-time.Minute))
			w.Worktree = name

			obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{w})

			require.NoError(t, err)
			require.Len(t, obs, 1)
			assert.Equal(t, core.WorkerObserved{Issue: 7, ID: ref.ID, State: core.WorkerEnded, EndState: core.EndGone}, obs[0].Observed)
		})
	}
}
