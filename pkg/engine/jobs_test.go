package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/core/mocks"
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/store"
)

// Keeping the notes of a worker takes minutes at worst. The other workers are looked at meanwhile.
func TestEngine_Run_KeepNotesDoesNotHoldUpTheLoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	read := core.BacklogRead{Backlog: core.BacklogObserved{Repo: "o/r", Viewer: "me", OpenIssues: []int{7, 8}, Tasks: []int{7, 8}}}
	for _, n := range []int{7, 8} {
		read.Tasks = append(read.Tasks, core.TaskObserved{Number: n, Title: "Issue"})
	}

	tracker := mocks.NewMockTracker(t)
	tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(read, nil).Maybe()

	var (
		looksAtOther  atomic.Int64
		looksWhenKept atomic.Int64
	)

	runtime := mocks.NewMockRuntime(t)
	runtime.EXPECT().StartWorker(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, cmd core.StartWorker) (core.WorkerRef, error) {
			return core.WorkerRef{ID: map[int]string{7: "id-7", 8: "id-8"}[cmd.Issue]}, nil
		})
	runtime.EXPECT().ReadResults(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	runtime.EXPECT().ObserveWorkers(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, workers []core.Worker) ([]core.Observation, error) {
			var obs []core.Observation

			for i := range workers {
				switch workers[i].Issue {
				case 7:
					obs = append(obs, core.Observation{Finished: &core.WorkerFinished{
						Issue: 7, ID: "id-7", Status: core.ResultPROpen, PRURL: "https://x/7", Reason: "why",
					}})
				default:
					looksAtOther.Add(1)

					obs = append(obs, core.Observation{Observed: core.WorkerObserved{Issue: 8, ID: "id-8", State: core.WorkerWorking}})
				}
			}

			return obs, nil
		})
	runtime.EXPECT().KeepNotes(mock.Anything, mock.Anything).RunAndReturn(
		func(ctx context.Context, _ core.KeepNotes) (core.NotesKept, error) {
			// The notes are ready once the other worker was looked at 3 times, which the loop does only when it is not held up.
			deadline := time.After(10 * time.Second)

			for looksAtOther.Load() < 3 {
				select {
				case <-deadline:
					return core.NotesKept{}, errors.New("the loop was held up")
				case <-ctx.Done():
					return core.NotesKept{}, ctx.Err()
				case <-time.After(time.Millisecond):
				}
			}

			looksWhenKept.Store(looksAtOther.Load())

			return core.NotesKept{Outcome: core.NotesCopied, Dir: "/git/notes", From: "/job/notes"}, nil
		})

	forge := mocks.NewMockForge(t)
	forge.EXPECT().PullRequestState(mock.Anything, "o/r", "https://x/7").Return(core.PullRequestOpen, nil).Maybe()

	var kept core.NotesKept

	e := New(Config{
		Store: store.NewMemory(fixedClock{}), Tracker: tracker, Runtime: runtime, Forge: forge, Hints: claude.Hints{},
		PollInterval: time.Millisecond, PullRequestInterval: time.Nanosecond,
		OnEvent: func(ev core.Event, _ *core.State) {
			if ev.Type == core.EventNotesKept {
				kept = decodeNotesKept(t, &ev)

				cancel()
			}
		},
	})

	cfg := testConfig()
	cfg.Parallel = 2

	require.NoError(t, e.Run(ctx, cfg))
	assert.Equal(t, core.NotesCopied, kept.Outcome, kept.Reason)
	assert.GreaterOrEqual(t, looksWhenKept.Load(), int64(3))
}

// A look for a session that takes long does not hold up the loop either, and is not made twice at once.
func TestEngine_Run_FindWorkerDoesNotHoldUpTheLoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	starting := core.Worker{Issue: 7, Name: "o-7", Worktree: "issue-7", Phase: core.PhaseStarting, RequestedAt: startTime}
	working := core.Worker{Issue: 8, ID: testID, Name: "o-8", Worktree: "issue-8", Phase: core.PhaseWorking, RequestedAt: startTime}

	var (
		finds        atomic.Int64
		looksAtOther atomic.Int64
	)

	runtime := mocks.NewMockRuntime(t)
	runtime.EXPECT().ReadResults(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	runtime.EXPECT().ObserveWorkers(mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, []core.Worker) ([]core.Observation, error) {
			looksAtOther.Add(1)

			return nil, nil
		})
	runtime.EXPECT().FindWorker(mock.Anything, mock.Anything).RunAndReturn(
		func(ctx context.Context, _ core.FindWorker) (core.WorkerRef, bool, error) {
			finds.Add(1)

			for looksAtOther.Load() < 3 {
				select {
				case <-ctx.Done():
					return core.WorkerRef{}, false, ctx.Err()
				case <-time.After(time.Millisecond):
				}
			}

			return core.WorkerRef{ID: "id-7"}, true, nil
		})

	e, log := engineWith(t, runtime, nil, starting, working)
	tracker := mocks.NewMockTracker(t)
	tracker.EXPECT().ReadBacklog(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(core.BacklogRead{Backlog: core.BacklogObserved{Repo: "o/r", Viewer: "me"}}, nil).Maybe()

	e.cfg.Tracker, e.cfg.PollInterval = tracker, time.Millisecond
	e.cfg.OnEvent = func(ev core.Event, _ *core.State) {
		if ev.Type == core.EventWorkerStarted {
			cancel()
		}
	}

	require.ErrorIs(t, e.work(ctx), context.Canceled, "the run is interrupted when the session is found")

	assert.Equal(t, core.PhaseStarted, e.state.Workers[7].Phase)
	assert.Equal(t, int64(1), finds.Load(), "one look at a time")
	assert.GreaterOrEqual(t, looksAtOther.Load(), int64(3))
	assert.Contains(t, types(t, log), core.EventWorkerStarted)
}

func decodeNotesKept(t *testing.T, ev *core.Event) core.NotesKept {
	t.Helper()

	var kept core.NotesKept

	require.NoError(t, json.Unmarshal(ev.Payload, &kept))

	return kept
}

// settleJobs waits for n jobs of e to end and records what they found.
func settleJobs(t *testing.T, e *Engine, n int) {
	t.Helper()

	for range n {
		select {
		case d := <-e.done:
			require.NoError(t, e.settleJob(t.Context(), d))
		case <-time.After(10 * time.Second):
			require.FailNow(t, "a job did not end")
		}
	}
}

// keepNotesCommand is the command that keeps the notes of the worker of issue 7.
func keepNotesCommand(t *testing.T) *core.Command {
	t.Helper()

	raw, err := json.Marshal(core.KeepNotes{Issue: 7, ID: testID, RequestedAt: startTime})
	require.NoError(t, err)

	return &core.Command{ID: "keep_notes/7", Type: core.CommandKeepNotes, Payload: raw}
}

// What became of the notes is recorded when the job ends, a failure too, and is dropped when the cleanup is over by
// then, for example because the pull request was closed meanwhile. One job at a time keeps them.
func TestEngine_KeepNotesBesideTheLoop(t *testing.T) {
	tests := []struct {
		error error
		name  string
		phase core.CleanupPhase
		want  []core.EventType
		over  bool
	}{
		{name: "kept", want: []core.EventType{core.EventNotesKept}, phase: core.CleanupRemove},
		{name: "failed", error: errors.New("disk full"), want: []core.EventType{core.EventNotesKept}, phase: core.CleanupFailed},
		{name: "cleanup over meanwhile", over: true, want: []core.EventType{}, phase: core.CleanupSkipped},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			release := make(chan struct{})

			runtime := mocks.NewMockRuntime(t)
			runtime.EXPECT().KeepNotes(mock.Anything, core.KeepNotes{Issue: 7, ID: testID, RequestedAt: startTime}).
				RunAndReturn(func(context.Context, core.KeepNotes) (core.NotesKept, error) {
					<-release

					return core.NotesKept{Outcome: core.NotesCopied, Dir: "/git/notes", From: "/job/notes"}, tt.error
				}).Once()

			w := core.Worker{Issue: 7, ID: testID, Phase: core.PhaseFinished, Cleanup: core.CleanupKeepNotes, RequestedAt: startTime}
			e, log := engineWith(t, runtime, nil, w)
			e.jobCtx = e.startJobs(t.Context())

			defer e.stopJobs()

			require.NoError(t, e.keepNotes(t.Context(), keepNotesCommand(t)))
			require.NoError(t, e.keepNotes(t.Context(), keepNotesCommand(t)), "asked for again while the notes are kept")

			if tt.over {
				w.Cleanup = core.CleanupSkipped
				e.state.Workers[7] = w
			}

			close(release)
			settleJobs(t, e, 1)

			assert.Equal(t, tt.want, types(t, log))

			assert.Equal(t, tt.phase, e.state.Workers[7].Cleanup)
		})
	}
}

// The looks for sessions of one round are recorded as one call of claude agents, and a start that is not known is
// logged once for each issue, also when the look for another issue finds its session.
func TestEngine_FindsOfOneRound(t *testing.T) {
	var logs bytes.Buffer

	prev := slog.Default()

	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	workers := make([]core.Worker, 0, 3)
	for _, n := range []int{7, 8, 9} {
		workers = append(workers, core.Worker{
			Issue: n, Name: "o-" + strconv.Itoa(n), Worktree: "issue-" + strconv.Itoa(n), Phase: core.PhaseStarting, RequestedAt: startTime,
		})
	}

	round := 1
	runtime := mocks.NewMockRuntime(t)
	runtime.EXPECT().FindWorker(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, p core.FindWorker) (core.WorkerRef, bool, error) {
			if round == 2 && p.Issue == 8 {
				return core.WorkerRef{ID: "id-8"}, true, nil
			}

			return core.WorkerRef{}, false, errors.New("no list")
		})

	e, log := engineWith(t, runtime, nil, workers...)
	// The run waits for new work, so a start that is not known does not end it.
	e.state.Idle = &core.Idle{StartedAt: startTime, Until: startTime.Add(time.Hour)}
	e.jobCtx = e.startJobs(t.Context())

	defer e.stopJobs()

	require.NoError(t, e.observeAgents(t.Context()))
	settleJobs(t, e, 3)

	failures, _ := degradations(t, log)
	assert.Len(t, failures, 1, "one round, one failure")

	round = 2
	clock, ok := e.cfg.Clock.(*manualClock)
	require.True(t, ok)

	clock.now = e.state.Degraded[core.CallAgents].RetryAt

	require.NoError(t, e.observeAgents(t.Context()))
	settleJobs(t, e, 3)

	assert.Equal(t, core.PhaseStarted, e.state.Workers[8].Phase)
	assert.Equal(t, 3, strings.Count(logs.String(), "Looking for a session again later"), logs.String())
}
