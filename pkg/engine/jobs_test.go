package engine

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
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

	tracker := core.NewMockTracker(t)
	tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(read, nil).Maybe()

	var (
		looksAtOther  atomic.Int64
		looksWhenKept atomic.Int64
	)

	runtime := core.NewMockRuntime(t)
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

	forge := core.NewMockForge(t)
	forge.EXPECT().PullRequestState(mock.Anything, "o/r", "https://x/7").Return(core.PullRequestOpen, nil).Maybe()

	var kept core.NotesKept

	e := New(Config{
		Store: store.NewMemory(fixedClock{}), Tracker: tracker, Runtime: runtime, Forge: forge,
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

	runtime := core.NewMockRuntime(t)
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
	tracker := core.NewMockTracker(t)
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
