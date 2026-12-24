package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

const testID = "aaaa0001"

var startTime = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

type fixedClock struct{}

func (fixedClock) Now() time.Time { return startTime }

// tickingClock starts at startTime and moves on a millisecond each time it is read, so that a call that failed is made
// again after a few looks.
type tickingClock struct{ ticks atomic.Int64 }

func (c *tickingClock) Now() time.Time {
	return startTime.Add(time.Duration(c.ticks.Add(1)) * time.Millisecond)
}

// testConfig is the configuration of every run in these tests.
func testConfig() core.RunConfig {
	return core.RunConfig{Repo: "o/r", PermissionMode: "auto", Parallel: 1, NoMerge: true}
}

// fixture is an engine on mocks and the events it reported.
type fixture struct {
	store   core.Store
	tracker *mocks.MockTracker
	runtime *mocks.MockRuntime
	forge   *mocks.MockForge
	events  []core.Event
	// batches holds the state after each batch of events that OnBatch was told of.
	batches []core.State
	state   core.State
}

// newFixture returns a fixture on s.
func newFixture(t *testing.T, s core.Store) *fixture {
	t.Helper()

	return &fixture{store: s, tracker: mocks.NewMockTracker(t), runtime: mocks.NewMockRuntime(t), forge: mocks.NewMockForge(t)}
}

// backlog makes the tracker report ready issues with these numbers, for one read.
func (f *fixture) backlog(numbers ...int) {
	read := core.BacklogRead{Backlog: core.BacklogObserved{Repo: "o/r", Viewer: "me", OpenIssues: numbers, Tasks: numbers}}
	for _, n := range numbers {
		read.Tasks = append(read.Tasks, core.TaskObserved{Number: n, Title: "Issue"})
	}

	f.tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(read, nil).Once()
}

// starts expects one start of a worker for issue.
func (f *fixture) starts(issue int, ref core.WorkerRef, err error) {
	f.runtime.EXPECT().StartWorker(mock.Anything, forIssue(issue)).Return(ref, err).Once()
}

// observes expects one look at the worker of issue.
func (f *fixture) observes(issue int, err error, obs ...core.Observation) {
	f.runtime.EXPECT().ObserveWorkers(mock.Anything, mock.MatchedBy(func(ws []core.Worker) bool {
		return len(ws) == 1 && ws[0].Issue == issue && ws[0].ID == testID
	})).Return(obs, err).Once()
}

// cleansUp expects the cleanup of the worker of issue, which goes well. The user merges the pull request after it, and
// then no issue is open any more.
func (f *fixture) cleansUp(issue int) {
	f.pullRequest(core.PullRequestOpen, nil)
	f.keepsNotes(issue, nil)
	f.removes(issue, nil)
	f.merged()
}

// merged expects the pull request to be merged at the next look, and the backlog to be empty then.
func (f *fixture) merged() {
	f.pullRequest(core.PullRequestMerged, nil)
	f.backlog()
}

// interrupts calls cancel at the next look at the pull request.
func (f *fixture) interrupts(cancel func()) {
	f.forge.EXPECT().PullRequestState(mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(ctx context.Context, _, _ string) (core.PullRequestState, error) {
			cancel()

			return "", ctx.Err()
		}).Once()
}

// pullRequest expects one look at the pull request.
func (f *fixture) pullRequest(state core.PullRequestState, err error) {
	f.forge.EXPECT().PullRequestState(mock.Anything, "o/r", "https://x/1").Return(state, err).Once()
}

// keepsNotes expects the notes of the worker of issue to be kept once.
func (f *fixture) keepsNotes(issue int, err error) {
	f.runtime.EXPECT().KeepNotes(mock.Anything, core.KeepNotes{
		Issue: issue, ID: testID, Worktree: fmt.Sprintf("issue-%d", issue), RequestedAt: startTime,
	}).Return(core.NotesKept{Outcome: core.NotesCopied, Dir: "/git/notes", From: "/job/notes"}, err).Once()
}

// removes expects the worker of issue to be removed once.
func (f *fixture) removes(issue int, err error) {
	f.runtime.EXPECT().RemoveWorker(mock.Anything, mock.MatchedBy(func(cmd core.RemoveWorker) bool {
		return cmd.Issue == issue && cmd.ID == testID && cmd.Worktree == fmt.Sprintf("issue-%d", issue)
	})).Return(err).Once()
}

// cleaned are the events of a cleanup that goes well.
var cleaned = []core.EventType{core.EventPullRequestObserved, core.EventNotesKept, core.EventWorkerRemoved}

// merged are the events of a cleanup that goes well and of the merge after it.
var merged = append(slices.Clone(cleaned), core.EventPullRequestObserved)

// run runs a new engine, as a new muster process would.
func (f *fixture) run(ctx context.Context) error {
	return New(Config{
		Store: f.store, Tracker: f.tracker, Forge: f.forge, Runtime: f.runtime, PollInterval: time.Millisecond,
		PullRequestInterval: time.Nanosecond, Clock: &tickingClock{}, Hints: claude.Hints{}, inline: true,
		OnEvent: func(e core.Event, s *core.State) {
			f.events = append(f.events, e)
			f.state = *s
		},
		OnBatch: func(s *core.State) { f.batches = append(f.batches, *s) },
	}).Run(ctx, testConfig())
}

// types returns the types of the reported events without those of the backlog.
func (f *fixture) types() []core.EventType {
	var types []core.EventType

	for _, e := range f.events {
		if e.Type != core.EventTaskObserved && e.Type != core.EventBacklogObserved {
			types = append(types, e.Type)
		}
	}

	return types
}

// replayed checks that the whole log can be replayed and returns the state it gives.
func (f *fixture) replayed(t *testing.T) core.State {
	t.Helper()

	events, err := f.store.ReadFrom(t.Context(), 0)
	require.NoError(t, err)

	var s core.State

	for _, e := range events {
		s, _, err = core.Reduce(s, e)
		require.NoError(t, err)
	}

	return s
}

func forIssue(issue int) any {
	return mock.MatchedBy(func(cmd core.StartWorker) bool { return cmd.Issue == issue })
}

// state is issue 7's worker observed in state s.
func state(s core.WorkerState) core.Observation {
	return core.Observation{Observed: core.WorkerObserved{Issue: 7, ID: testID, State: s}}
}

// progress is issue 7's worker working at the step step, which it last did something at at.
func progress(step string, at time.Time) core.Observation {
	return core.Observation{Observed: core.WorkerObserved{Issue: 7, ID: testID, State: core.WorkerWorking, Step: step, ActiveAt: at}}
}

func finished(issue int, status core.ResultStatus) core.Observation {
	return core.Observation{Finished: &core.WorkerFinished{Issue: issue, ID: testID, Status: status, PRURL: "https://x/1", Reason: "why"}}
}

func TestEngine_Run_OneWorker(t *testing.T) {
	ref := core.WorkerRef{ID: testID}
	blocked := core.Observation{Observed: core.WorkerObserved{
		Issue: 7, ID: testID, State: core.WorkerBlocked, BlockedOn: core.BlockedOnPermission, AskedAt: startTime,
	}}
	ended := core.Observation{Observed: core.WorkerObserved{Issue: 7, ID: testID, State: core.WorkerEnded, EndState: core.EndStopped}}

	tests := []struct {
		setup  func(f *fixture)
		name   string
		reason string
		phase  core.WorkerPhase // of issue 7
		want   []core.EventType
	}{
		{
			name: "pull request opened",
			setup: func(f *fixture) {
				f.backlog(7)
				f.starts(7, ref, nil)
				f.observes(7, nil, state(core.WorkerWorking))
				f.observes(7, nil, state(core.WorkerWorking)) // nothing new, so no event
				f.observes(7, nil, finished(7, core.ResultPROpen))
				f.cleansUp(7)
			},
			want: append([]core.EventType{
				core.EventWorkerStarting, core.EventWorkerStarted, core.EventWorkerObserved, core.EventWorkerFinished,
			}, merged...),
			reason: core.ReasonDone, phase: core.PhaseFinished,
		},
		{
			name: "progress is recorded when it is news",
			setup: func(f *fixture) {
				f.backlog(7)
				f.starts(7, ref, nil)
				f.observes(7, nil, progress("planning", startTime))
				f.observes(7, nil, progress("planning", startTime.Add(time.Minute))) // the same step, a little later
				f.observes(7, nil, progress("planning", startTime.Add(core.ProgressEvery)))
				f.observes(7, nil, progress("implementing", startTime.Add(core.ProgressEvery)))
				f.observes(7, nil, finished(7, core.ResultStopped))
				f.backlog(7)
			},
			want: []core.EventType{
				core.EventWorkerStarting, core.EventWorkerStarted, core.EventWorkerObserved, core.EventWorkerObserved,
				core.EventWorkerObserved, core.EventWorkerFinished,
			},
			reason: core.ReasonDone, phase: core.PhaseFinished,
		},
		{
			name: "stopped",
			setup: func(f *fixture) {
				f.backlog(7)
				f.starts(7, ref, nil)
				f.observes(7, nil, finished(7, core.ResultStopped))
				f.backlog(7)
			},
			want:   []core.EventType{core.EventWorkerStarting, core.EventWorkerStarted, core.EventWorkerFinished},
			reason: core.ReasonDone, phase: core.PhaseFinished,
		},
		{
			name: "failed",
			setup: func(f *fixture) {
				f.backlog(7)
				f.starts(7, ref, nil)
				f.observes(7, nil, finished(7, core.ResultFailed))
				f.backlog(7)
			},
			want:   []core.EventType{core.EventWorkerStarting, core.EventWorkerStarted, core.EventWorkerFinished},
			reason: core.ReasonDone, phase: core.PhaseFinished,
		},
		{
			name: "blocked, then finished",
			setup: func(f *fixture) {
				f.backlog(7)
				f.starts(7, ref, nil)
				f.observes(7, nil, blocked)
				f.observes(7, nil, blocked)
				f.observes(7, nil, state(core.WorkerWorking))
				f.observes(7, nil, finished(7, core.ResultPROpen))
				f.cleansUp(7)
			},
			want: append([]core.EventType{
				core.EventWorkerStarting, core.EventWorkerStarted, core.EventWorkerObserved, core.EventAttentionOpened,
				core.EventWorkerObserved, core.EventAttentionResolved, core.EventWorkerFinished,
			}, merged...),
			reason: core.ReasonDone, phase: core.PhaseFinished,
		},
		{
			name: "ended without a result",
			setup: func(f *fixture) {
				f.backlog(7)
				f.starts(7, ref, nil)
				f.observes(7, nil, state(core.WorkerIdle))
				f.observes(7, nil, ended)
				f.observes(7, nil, ended)
				f.backlog(7)
			},
			want:   []core.EventType{core.EventWorkerStarting, core.EventWorkerStarted, core.EventWorkerObserved, core.EventWorkerObserved},
			reason: core.ReasonDone, phase: core.PhaseEnded,
		},
		{
			name: "an end has to be seen twice in a row",
			setup: func(f *fixture) {
				f.backlog(7)
				f.starts(7, ref, nil)
				f.observes(7, nil, ended)
				f.observes(7, nil, state(core.WorkerWorking))
				f.observes(7, nil, ended)
				f.observes(7, fmt.Errorf("%w: no list", core.ErrWorkersUnreadable))
				f.observes(7, nil, ended)
				f.observes(7, nil, state(core.WorkerWorking))
				f.observes(7, nil, finished(7, core.ResultPROpen))
				f.cleansUp(7)
			},
			want: append([]core.EventType{
				core.EventWorkerStarting, core.EventWorkerStarted, core.EventWorkerObserved, core.EventProviderDegraded,
				core.EventProviderRecovered, core.EventWorkerFinished,
			}, merged...),
			reason: core.ReasonDone, phase: core.PhaseFinished,
		},
		{
			name: "worktree exists, so the next issue",
			setup: func(f *fixture) {
				f.backlog(7, 8)
				f.starts(7, core.WorkerRef{}, core.NewWorktreeExistsError("/w/issue-7"))
				f.starts(8, ref, nil)
				f.observes(8, nil, finished(8, core.ResultPROpen))
				f.cleansUp(8)
			},
			want: append([]core.EventType{
				core.EventWorkerStarting, core.EventWorkerStartFailed, core.EventWorkerStarting, core.EventWorkerStarted,
				core.EventWorkerFinished,
			}, merged...),
			reason: core.ReasonDone, phase: core.PhaseStartFailed,
		},
		{
			name: "no worktree free",
			setup: func(f *fixture) {
				f.backlog(7, 8)
				f.starts(7, core.WorkerRef{}, core.NewWorktreeExistsError("/w/issue-7"))
				f.starts(8, core.WorkerRef{}, core.NewWorktreeExistsError("/w/issue-8"))
			},
			want: []core.EventType{
				core.EventWorkerStarting, core.EventWorkerStartFailed, core.EventWorkerStarting, core.EventWorkerStartFailed,
			},
			reason: core.ReasonNothingReady, phase: core.PhaseStartFailed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, store.NewMemory(fixedClock{}))
			tt.setup(f)

			require.NoError(t, f.run(t.Context()))

			want := append([]core.EventType{core.EventRunStarted}, tt.want...)
			assert.Equal(t, append(want, core.EventRunFinished), f.types())
			assert.Equal(t, tt.reason, f.state.Run.FinishReason)
			assert.Equal(t, tt.phase, f.state.Workers[7].Phase)
			assert.Equal(t, f.state, f.replayed(t))
		})
	}
}

func TestEngine_Run_NothingReady(t *testing.T) {
	f := newFixture(t, store.NewMemory(fixedClock{}))
	f.backlog()

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, []core.EventType{core.EventRunStarted, core.EventRunFinished}, f.types())
	assert.Equal(t, core.ReasonDone, f.state.Run.FinishReason)
}

// The backlog of a milestone is read by the title and the number the run recorded, so that it goes on after the
// milestone is renamed.
func TestEngine_Run_ReadsMilestoneByRecordedNumber(t *testing.T) {
	f := newFixture(t, store.NewMemory(fixedClock{}))
	f.tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "A", 7).
		Return(core.BacklogRead{Backlog: core.BacklogObserved{Repo: "o/r", Milestone: "B", Viewer: "me"}}, nil).Once()

	cfg := testConfig()
	cfg.Milestone, cfg.MilestoneNumber, cfg.RepoID = "A", 7, "42"

	err := New(Config{
		Store: f.store, Tracker: f.tracker, Forge: f.forge, Runtime: f.runtime, PollInterval: time.Millisecond,
		PullRequestInterval: time.Nanosecond, Clock: &tickingClock{}, Hints: claude.Hints{}, inline: true,
	}).Run(t.Context(), cfg)

	require.NoError(t, err)
	assert.Equal(t, "B", f.replayed(t).Backlog.Milestone)
}

// A refused start would hit the next issue as well, so the run ends; the next run may try the same issue again.
func TestEngine_Run_Refused(t *testing.T) {
	s := store.NewMemory(fixedClock{})

	f := newFixture(t, s)
	f.backlog(7, 8)
	f.starts(7, core.WorkerRef{}, errors.New("workspace not trusted"))

	require.ErrorContains(t, f.run(t.Context()), "failed to start a worker for issue #7: workspace not trusted")
	assert.Equal(t, core.ReasonNotStarted, f.state.Run.FinishReason)

	f = newFixture(t, s)
	f.backlog(7)
	f.starts(7, core.WorkerRef{ID: testID}, nil)
	f.observes(7, nil, finished(7, core.ResultPROpen))
	f.cleansUp(7)

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, core.PhaseFinished, f.replayed(t).Workers[7].Phase)
}

// openLog opens the run's log on disk and closes it with the test or when the returned function is called.
func openLog(t *testing.T, dir string) (l *store.Log, closeLog func()) {
	t.Helper()

	l, err := store.Open(dir, fixedClock{})
	require.NoError(t, err)

	closeLog = func() { require.NoError(t, l.Close()) }
	t.Cleanup(closeLog)

	return l, closeLog
}

// The worker keeps going when muster is interrupted, and later runs never start its issue again.
func TestEngine_Run_InterruptAndResume(t *testing.T) {
	dir := t.TempDir()
	log, closeLog := openLog(t, dir)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	f := newFixture(t, log)
	f.backlog(7, 8)
	f.starts(7, core.WorkerRef{ID: testID}, nil)
	f.runtime.EXPECT().ObserveWorkers(mock.Anything, mock.Anything).
		RunAndReturn(func(context.Context, []core.Worker) ([]core.Observation, error) {
			cancel()

			return []core.Observation{state(core.WorkerWorking)}, nil
		})

	require.NoError(t, f.run(ctx))
	assert.Equal(t, core.ReasonInterrupted, f.state.Run.FinishReason)
	assert.Equal(t, core.PhaseWorking, f.state.Workers[7].Phase)
	closeLog()

	// The second run watches the same session, also while GitHub cannot be reached. Once it can, the handled issue is
	// left alone and the next one is taken, although both are ready.
	log, _ = openLog(t, dir)
	f = newFixture(t, log)
	f.observes(7, nil, state(core.WorkerWorking))
	f.tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(core.BacklogRead{}, errors.New("no network")).Once()
	f.observes(7, nil, finished(7, core.ResultStopped))
	f.backlog(7, 8)
	f.starts(8, core.WorkerRef{ID: testID}, nil)
	f.observes(8, nil, finished(8, core.ResultPROpen))
	f.cleansUp(8)

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, core.ResultStopped, f.replayed(t).Workers[7].Result.Status)
	assert.Equal(t, core.ResultPROpen, f.replayed(t).Workers[8].Result.Status)
}

func TestEngine_Run_InterruptedEarly(t *testing.T) {
	t.Run("while reading the backlog", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		f := newFixture(t, store.NewMemory(fixedClock{}))
		f.tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).
			RunAndReturn(func(ctx context.Context, _, _ string, _ int) (core.BacklogRead, error) {
				cancel()

				return core.BacklogRead{}, ctx.Err()
			})

		require.NoError(t, f.run(ctx))
		assert.Equal(t, core.ReasonInterrupted, f.state.Run.FinishReason)
	})

	t.Run("before a start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		f := newFixture(t, store.NewMemory(fixedClock{}))
		f.backlog(7)

		e := New(Config{
			Store: f.store, Tracker: f.tracker, Runtime: f.runtime, Hints: claude.Hints{},
			OnEvent: func(ev core.Event, _ *core.State) {
				if ev.Type == core.EventBacklogObserved {
					cancel()
				}
			},
		})

		require.NoError(t, e.Run(ctx, testConfig()))

		s := f.replayed(t)
		assert.Equal(t, core.ReasonInterrupted, s.Run.FinishReason)
		assert.Empty(t, s.Workers)
	})

	t.Run("during a start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		f := newFixture(t, store.NewMemory(fixedClock{}))
		f.backlog(7)
		f.runtime.EXPECT().StartWorker(mock.Anything, forIssue(7)).
			RunAndReturn(func(startCtx context.Context, _ core.StartWorker) (core.WorkerRef, error) {
				cancel()

				return core.WorkerRef{ID: testID}, startCtx.Err()
			}).Once()
		f.runtime.EXPECT().ObserveWorkers(mock.Anything, mock.Anything).Return(nil, context.Canceled).Maybe()

		require.NoError(t, f.run(ctx))
		assert.Equal(t, core.ReasonInterrupted, f.state.Run.FinishReason)
		assert.Equal(t, testID, f.state.Workers[7].ID, "the session is in the log")
	})
}

// crashed returns a log that ends right after worker_starting.
func crashed(t *testing.T) core.Store {
	t.Helper()

	s := store.NewMemory(fixedClock{})

	for _, e := range []struct {
		payload any
		typ     core.EventType
	}{
		{typ: core.EventRunStarted, payload: core.RunStarted{Config: testConfig()}},
		{typ: core.EventWorkerStarting, payload: core.WorkerStarting{Issue: 7, Name: "r-7", Worktree: "issue-7"}},
	} {
		raw, err := json.Marshal(e.payload)
		require.NoError(t, err)

		_, err = s.Append(t.Context(), e.typ, raw)
		require.NoError(t, err)
	}

	return s
}

func TestEngine_Run_ResumeAfterCrashDuringStart(t *testing.T) {
	want := core.FindWorker{Issue: 7, Name: "r-7", Worktree: "issue-7", RequestedAt: startTime}
	ref := core.WorkerRef{ID: testID, SessionID: "full"}

	t.Run("session found", func(t *testing.T) {
		f := newFixture(t, crashed(t))
		f.runtime.EXPECT().FindWorker(mock.Anything, want).Return(ref, true, nil).Once()
		f.observes(7, nil, finished(7, core.ResultPROpen))
		f.cleansUp(7)

		require.NoError(t, f.run(t.Context()))
		assert.Equal(t, []core.EventType{
			core.EventRunResumed, core.EventWorkerStarted, core.EventWorkerFinished, core.EventPullRequestObserved,
			core.EventNotesKept, core.EventWorkerRemoved, core.EventPullRequestObserved, core.EventRunFinished,
		}, f.types())
	})

	t.Run("no session, issue still ready", func(t *testing.T) {
		f := newFixture(t, crashed(t))
		f.backlog(7)
		f.runtime.EXPECT().FindWorker(mock.Anything, want).Return(core.WorkerRef{}, false, nil).Once()
		f.starts(7, ref, nil)
		f.observes(7, nil, finished(7, core.ResultPROpen))
		f.cleansUp(7)

		require.NoError(t, f.run(t.Context()))
		assert.Equal(t, []core.EventType{
			core.EventRunResumed, core.EventWorkerStartFailed, core.EventWorkerStarting, core.EventWorkerStarted,
			core.EventWorkerFinished, core.EventPullRequestObserved, core.EventNotesKept, core.EventWorkerRemoved,
			core.EventPullRequestObserved, core.EventRunFinished,
		}, f.types())
	})

	t.Run("no session, issue closed since", func(t *testing.T) {
		f := newFixture(t, crashed(t))
		f.backlog(8)
		f.runtime.EXPECT().FindWorker(mock.Anything, want).Return(core.WorkerRef{}, false, nil).Once()
		f.starts(8, ref, nil)
		f.observes(8, nil, finished(8, core.ResultPROpen))
		f.cleansUp(8)

		require.NoError(t, f.run(t.Context()))
		assert.NotContains(t, f.replayed(t).Workers, 7)
	})

	t.Run("not known, so nothing is started", func(t *testing.T) {
		f := newFixture(t, crashed(t))
		f.runtime.EXPECT().FindWorker(mock.Anything, want).Return(core.WorkerRef{}, false, errors.New("no list")).Once()

		require.ErrorContains(t, f.run(t.Context()), "whether the worker for issue #7 was started: no list")
		assert.Equal(t, core.ReasonError, f.state.Run.FinishReason)
		assert.Equal(t, core.PhaseStarting, f.replayed(t).Workers[7].Phase, "the next run looks again")
	})

	t.Run("interrupted while looking", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		f := newFixture(t, crashed(t))
		f.runtime.EXPECT().FindWorker(mock.Anything, want).
			RunAndReturn(func(ctx context.Context, _ core.FindWorker) (core.WorkerRef, bool, error) {
				cancel()

				return core.WorkerRef{}, false, ctx.Err()
			}).Once()

		require.NoError(t, f.run(ctx))
		assert.Equal(t, core.ReasonInterrupted, f.state.Run.FinishReason)
		assert.Equal(t, core.PhaseStarting, f.replayed(t).Workers[7].Phase)
	})
}

// When nobody knows whether the session exists, the worker stays starting and the next run adopts it.
func TestEngine_Run_StartUnknown(t *testing.T) {
	s := store.NewMemory(fixedClock{})

	f := newFixture(t, s)
	f.backlog(7, 8)
	f.starts(7, core.WorkerRef{}, fmt.Errorf("%w: no list", core.ErrStartUnknown))

	require.ErrorIs(t, f.run(t.Context()), core.ErrStartUnknown)
	assert.Equal(t, core.ReasonError, f.state.Run.FinishReason)
	assert.Equal(t, []core.EventType{core.EventRunStarted, core.EventWorkerStarting, core.EventRunFinished}, f.types())

	f = newFixture(t, s)
	f.runtime.EXPECT().FindWorker(mock.Anything, mock.MatchedBy(func(cmd core.FindWorker) bool { return cmd.Issue == 7 })).
		Return(core.WorkerRef{ID: testID}, true, nil).Once()
	f.observes(7, nil, finished(7, core.ResultPROpen))
	f.cleansUp(7)

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, core.PhaseFinished, f.replayed(t).Workers[7].Phase)
}

func TestEngine_Run_WorkersUnreadable(t *testing.T) {
	var logs bytes.Buffer

	prev := slog.Default()

	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	broken := fmt.Errorf("%w: no list", core.ErrWorkersUnreadable)
	f := newFixture(t, store.NewMemory(fixedClock{}))
	f.backlog(7)
	f.starts(7, core.WorkerRef{ID: testID}, nil)
	f.observes(7, broken)
	f.observes(7, broken)
	f.observes(7, nil, state(core.WorkerWorking))
	// A result is used even when the list is broken again.
	f.observes(7, broken, finished(7, core.ResultPROpen))
	f.cleansUp(7)

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, core.PhaseFinished, f.state.Workers[7].Phase)
	assert.Empty(t, logs.String(), "the failures are events, which the user is told of")

	var calls []string

	for _, e := range f.events {
		switch e.Type {
		case core.EventProviderDegraded:
			var p core.ProviderDegraded

			require.NoError(t, json.Unmarshal(e.Payload, &p))
			assert.Equal(t, core.ProviderAgent, p.Provider)
			assert.Equal(t, core.CallAgents, p.Call)
			assert.Equal(t, "no list", p.Error)

			calls = append(calls, "failed")
		case core.EventProviderRecovered:
			calls = append(calls, "works")
		default:
		}
	}

	assert.Equal(t, []string{"failed", "failed", "works", "failed"}, calls)
}

func TestEngine_Run_BacklogFails(t *testing.T) {
	f := newFixture(t, store.NewMemory(fixedClock{}))
	f.tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(core.BacklogRead{}, errors.New("gh broke"))

	require.ErrorContains(t, f.run(t.Context()), "gh broke")
	assert.True(t, f.replayed(t).Run.Finished, "the run must not look like it is still going")
}

// An event that does not fit the state would make the log impossible to replay.
func TestEngine_Run_InvalidEventIsNotRecorded(t *testing.T) {
	f := newFixture(t, store.NewMemory(fixedClock{}))
	f.backlog(7)
	f.starts(7, core.WorkerRef{}, nil)

	require.ErrorIs(t, f.run(t.Context()), core.ErrInvalidEvent)
	assert.Equal(t, core.PhaseStarting, f.replayed(t).Workers[7].Phase)
}

// Whatever goes wrong in a cleanup, the worker is not removed, the run goes on and the next run tries again, except
// when the pull request is not open any more.
func TestEngine_Run_CleanupFails(t *testing.T) {
	broken := errors.New("broken")

	tests := []struct {
		setup  func(f *fixture)
		name   string
		reason string // in the last event of the cleanup
		phase  core.CleanupPhase
		want   []core.EventType
	}{
		{
			name: "pull request not read", setup: func(f *fixture) { f.pullRequest("", broken) },
			want: cleaned[:1], phase: core.CleanupFailed, reason: "broken",
		},
		{
			name: "pull request closed", setup: func(f *fixture) { f.pullRequest(core.PullRequestClosed, nil) },
			want: cleaned[:1], phase: core.CleanupSkipped,
		},
		{
			name: "notes not kept",
			setup: func(f *fixture) {
				f.pullRequest(core.PullRequestOpen, nil)
				f.keepsNotes(7, broken)
			},
			want: cleaned[:2], phase: core.CleanupFailed, reason: "broken",
		},
		{
			name: "not removed",
			setup: func(f *fixture) {
				f.pullRequest(core.PullRequestOpen, nil)
				f.keepsNotes(7, nil)
				f.removes(7, broken)
			},
			want:  []core.EventType{core.EventPullRequestObserved, core.EventNotesKept, core.EventWorkerRemoveFailed},
			phase: core.CleanupFailed, reason: "broken",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := store.NewMemory(fixedClock{})

			f := newFixture(t, s)
			f.backlog(7)
			f.starts(7, core.WorkerRef{ID: testID}, nil)
			f.observes(7, nil, finished(7, core.ResultPROpen))
			tt.setup(f)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			reason := core.ReasonDone

			if tt.phase == core.CleanupFailed {
				// The pull request still waits.
				f.interrupts(cancel)

				reason = core.ReasonInterrupted
			} else {
				f.backlog(7)
			}

			require.NoError(t, f.run(ctx))

			types := f.types()
			assert.Equal(t, append(slices.Clone(tt.want), core.EventRunFinished), types[4:])
			assert.Equal(t, reason, f.state.Run.FinishReason)
			assert.Equal(t, tt.phase, f.replayed(t).Workers[7].Cleanup)

			var p struct {
				Reason string `json:"reason"`
			}

			last := slices.IndexFunc(f.events, func(e core.Event) bool { return e.Type == types[len(types)-2] })
			require.NoError(t, json.Unmarshal(f.events[last].Payload, &p))
			assert.Equal(t, tt.reason, p.Reason)

			f = newFixture(t, s)

			want := tt.phase
			if tt.phase == core.CleanupFailed {
				f.cleansUp(7)

				want = core.CleanupDone
			} else {
				f.backlog()
			}

			require.NoError(t, f.run(t.Context()))
			assert.Equal(t, want, f.replayed(t).Workers[7].Cleanup)
			assert.Equal(t, core.ReasonDone, f.state.Run.FinishReason)

			// Nothing is left to do: the mocks expect no call.
			f = newFixture(t, s)
			f.backlog()

			require.NoError(t, f.run(t.Context()))
			assert.Equal(t, []core.EventType{core.EventRunResumed, core.EventRunFinished}, f.types())
		})
	}
}

// An interrupt stops the cleanup between two steps, never within one, and the next run starts it again.
func TestEngine_Run_InterruptedCleanup(t *testing.T) {
	tests := []struct {
		setup func(f *fixture, cancel func())
		name  string
		want  []core.EventType
	}{
		{
			name:  "while reading the pull request",
			setup: func(f *fixture, cancel func()) { f.interrupts(cancel) },
		},
		{
			name: "while waiting to keep the notes",
			setup: func(f *fixture, cancel func()) {
				f.pullRequest(core.PullRequestOpen, nil)
				f.runtime.EXPECT().KeepNotes(mock.Anything, mock.Anything).
					RunAndReturn(func(ctx context.Context, _ core.KeepNotes) (core.NotesKept, error) {
						cancel()

						return core.NotesKept{}, ctx.Err()
					}).Once()
			},
			want: cleaned[:1],
		},
		{
			name: "while keeping the notes",
			setup: func(f *fixture, cancel func()) {
				f.pullRequest(core.PullRequestOpen, nil)
				f.runtime.EXPECT().KeepNotes(mock.Anything, mock.Anything).
					RunAndReturn(func(context.Context, core.KeepNotes) (core.NotesKept, error) {
						cancel()

						return core.NotesKept{Outcome: core.NotesCopied}, nil
					}).Once()
			},
			want: cleaned[:2],
		},
		{
			name: "while removing",
			setup: func(f *fixture, cancel func()) {
				f.pullRequest(core.PullRequestOpen, nil)
				f.keepsNotes(7, nil)
				f.runtime.EXPECT().RemoveWorker(mock.Anything, mock.Anything).
					RunAndReturn(func(ctx context.Context, _ core.RemoveWorker) error {
						cancel()

						return ctx.Err()
					}).Once()
			},
			want: cleaned,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			s := store.NewMemory(fixedClock{})

			f := newFixture(t, s)
			f.backlog(7)
			f.starts(7, core.WorkerRef{ID: testID}, nil)
			f.observes(7, nil, finished(7, core.ResultPROpen))
			tt.setup(f, cancel)

			require.NoError(t, f.run(ctx))
			assert.Equal(t, append(slices.Clone(tt.want), core.EventRunFinished), f.types()[4:])

			f = newFixture(t, s)

			if len(tt.want) < len(cleaned) {
				f.cleansUp(7)
			} else {
				f.merged()
			}

			require.NoError(t, f.run(t.Context()))
			assert.Equal(t, core.CleanupDone, f.replayed(t).Workers[7].Cleanup)
		})
	}
}

// A worker whose pull request was merged after its removal failed is removed with the head of the pull request, which
// is read for it as the run knows none. A head that cannot be read is read again by the next run.
func TestEngine_Run_MergedHead(t *testing.T) {
	broken := errors.New("broken")

	// removesAt expects the worker of issue 7 to be removed once with the merged head head.
	removesAt := func(f *fixture, head string, err error) {
		f.runtime.EXPECT().RemoveWorker(mock.Anything, core.RemoveWorker{Issue: 7, ID: testID, Worktree: "issue-7", MergedHead: head}).
			Return(err).Once()
	}

	// readsHead expects one read of the head of the merged pull request.
	readsHead := func(f *fixture, head string, err error) {
		f.forge.EXPECT().ReadGate(mock.Anything, "o/r", "https://x/1").
			Return(core.GateObserved{State: core.PullRequestMerged, Head: head}, err).Once()
	}

	// observedHead returns the head and the reason of the last pull_request_observed event.
	observedHead := func(t *testing.T, f *fixture) (head, reason string) {
		t.Helper()

		var p core.PullRequestObserved

		for _, e := range f.events {
			if e.Type == core.EventPullRequestObserved {
				p = core.PullRequestObserved{}
				require.NoError(t, json.Unmarshal(e.Payload, &p))
			}
		}

		assert.Equal(t, core.PullRequestMerged, p.State)

		return p.Head, p.Reason
	}

	s := store.NewMemory(fixedClock{})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// The removal fails while the pull request is open.
	f := newFixture(t, s)
	f.backlog(7)
	f.starts(7, core.WorkerRef{ID: testID}, nil)
	f.observes(7, nil, finished(7, core.ResultPROpen))
	f.pullRequest(core.PullRequestOpen, nil)
	f.keepsNotes(7, nil)
	f.removes(7, broken)
	f.interrupts(cancel)

	require.NoError(t, f.run(ctx))
	assert.Equal(t, core.CleanupFailed, f.replayed(t).Workers[7].Cleanup)

	// The next run sees it merged, and its head cannot be read: the worker is removed without it, which fails.
	f = newFixture(t, s)
	f.pullRequest(core.PullRequestMerged, nil)
	f.keepsNotes(7, nil)
	readsHead(f, "", broken)
	removesAt(f, "", broken)
	f.backlog()

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, core.CleanupFailed, f.replayed(t).Workers[7].Cleanup)

	head, reason := observedHead(t, f)
	assert.Empty(t, head)
	assert.Equal(t, "broken", reason)

	// The run after it reads the head again and removes the worker with it.
	f = newFixture(t, s)
	f.keepsNotes(7, nil)
	readsHead(f, "abc", nil)
	removesAt(f, "abc", nil)
	f.backlog()

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, core.CleanupDone, f.replayed(t).Workers[7].Cleanup)
	assert.Equal(t, "abc", f.replayed(t).Workers[7].MergedHead)

	head, reason = observedHead(t, f)
	assert.Equal(t, "abc", head)
	assert.Empty(t, reason)
}

// OnBatch is told of every look that recorded events, with the state after them, and not of one that recorded none.
func TestEngine_Run_Batches(t *testing.T) {
	f := newFixture(t, store.NewMemory(&tickingClock{}))
	f.backlog(7)
	f.starts(7, core.WorkerRef{ID: testID}, nil)
	f.observes(7, nil, state(core.WorkerWorking))
	f.observes(7, nil, state(core.WorkerWorking)) // nothing new, so no batch
	f.observes(7, nil, finished(7, core.ResultStopped))
	f.backlog(7)

	require.NoError(t, f.run(t.Context()))
	require.NotEmpty(t, f.batches)

	phases := map[core.WorkerPhase]bool{}

	for i := range f.batches {
		phases[f.batches[i].Workers[7].Phase] = true
	}

	assert.True(t, phases[core.PhaseWorking], "the batch with the observation")
	assert.True(t, phases[core.PhaseFinished], "the batch with the result")
	assert.True(t, f.state.Run.Finished)
}
