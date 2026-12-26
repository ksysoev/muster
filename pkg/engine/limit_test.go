package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/observe"
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/store"
)

// strideClock starts at startTime and moves on a minute each time it is read.
type strideClock struct{ minutes atomic.Int64 }

func (c *strideClock) Now() time.Time {
	return startTime.Add(time.Duration(c.minutes.Add(1)) * time.Minute)
}

// limitFixture is a triageFixture whose engine and log share a clock that moves on, so that hours pass in a moment.
type limitFixture struct {
	*triageFixture
	clock *strideClock
	reads int
}

// newLimitFixture returns a limitFixture whose issue 7 has the triage label until a verdict was applied. The read of the
// backlog with a number from 1 for which fails returns true fails.
func newLimitFixture(t *testing.T, fails func(read int) bool) *limitFixture {
	t.Helper()

	f := &limitFixture{triageFixture: newTriageFixture(t), clock: &strideClock{}}
	f.store = store.NewMemory(f.clock)

	f.tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).
		RunAndReturn(func(context.Context, string, string, int) (core.BacklogRead, error) {
			f.reads++
			if fails(f.reads) {
				return core.BacklogRead{}, errors.New("HTTP 502")
			}

			label := "needs-triage"
			if len(f.state.Triage.Verdicts) > 0 {
				label = "needs-review"
			}

			return core.BacklogRead{
				Backlog: core.BacklogObserved{Repo: "o/r", Viewer: "me", OpenIssues: []int{7}, Tasks: []int{7}},
				Tasks:   []core.TaskObserved{{Number: 7, Title: "Issue", Labels: []string{label}}},
			}, nil
		})
	f.changes.EXPECT().ReadTriageFacts(mock.Anything, mock.Anything).Return(core.TriageFacts{}, nil).Maybe()

	return f
}

// session expects one session, which returns verdicts and the error that fail makes at the time it ends.
func (f *limitFixture) session(fail func(now time.Time) error, verdicts ...core.TriageVerdict) {
	f.advisor.EXPECT().Triage(mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(context.Context, core.RunTriage, *core.TriageFacts) ([]core.TriageVerdict, error) {
			return verdicts, fail(f.clock.Now())
		}).Once()
}

// run runs a new engine that triages and reads the backlog as often as every says.
func (f *limitFixture) run(t *testing.T, every time.Duration) {
	t.Helper()
	require.NoError(t, f.tryRun(t, every))
}

// tryRun is run for one that may fail, and returns why.
func (f *limitFixture) tryRun(t *testing.T, every time.Duration) error {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	cfg := testConfig()
	cfg.Triage = true

	err := New(Config{
		Store: f.store, Tracker: f.tracker, Forge: f.forge, Runtime: f.runtime, Advisor: f.advisor, TriageTracker: f.changes,
		PollInterval: time.Millisecond, PullRequestInterval: time.Nanosecond, BacklogInterval: every,
		Clock: f.clock, Hints: claude.Hints{}, inline: true,
		OnEvent: func(e core.Event, s *core.State) {
			f.events = append(f.events, e)
			f.state = *s
		},
	}).Run(ctx, cfg)
	require.NoError(t, ctx.Err(), "the run did not end by itself")

	return err
}

// at returns when the events of type typ were recorded.
func (f *limitFixture) at(typ core.EventType) []time.Time {
	var times []time.Time

	for i := range f.events {
		if f.events[i].Type == typ {
			times = append(times, f.events[i].Time)
		}
	}

	return times
}

// limitIn returns what makes the error for a limit called name that resets after d, or at a time that is not known when d
// is 0. The adapter may wrap it.
func limitIn(name string, d time.Duration) func(now time.Time) error {
	return func(now time.Time) error {
		limit := core.UsageLimit{Name: name}
		if d != 0 {
			limit.ResetsAt = now.Add(d)
		}

		return fmt.Errorf("triage: %w", &core.UsageLimitError{Limit: limit, Err: errors.New("You've hit your " + name)})
	}
}

func noFailure(time.Time) error { return nil }

func never(int) bool { return false }

// reviewed expects that the verdict reviewSeven is applied.
func (f *limitFixture) reviewed() {
	f.looks(&waitsForTriage, nil)
	f.changes.EXPECT().CommentIssue(mock.Anything, "o/r", 7, mock.Anything).Return(nil).Once()
	f.changes.EXPECT().AddLabel(mock.Anything, "o/r", 7, mock.Anything).Return(nil).Once()
	f.changes.EXPECT().RemoveLabel(mock.Anything, "o/r", 7, "needs-triage").Return(nil).Once()
}

// The next session starts right after the reset, although the backlog is not due then, and a second limit has the run wait
// again. GitHub is not taken for failing.
func TestEngine_TriageLimit_WaitsForTheReset(t *testing.T) {
	const reset = 3 * time.Hour

	f := newLimitFixture(t, never)
	f.session(limitIn("session limit", reset))
	f.session(limitIn("session limit", reset))
	f.session(noFailure, reviewSeven)
	f.reviewed()

	f.run(t, time.Hour)

	started, finished := f.at(core.EventTriageStarted), f.at(core.EventTriageFinished)
	require.Len(t, started, 3)
	require.Len(t, finished, 3)

	for i := range 2 {
		waited := started[i+1].Sub(finished[i])
		assert.Greater(t, waited, reset-10*time.Minute)
		assert.Less(t, waited, reset+20*time.Minute)
	}

	assert.Zero(t, f.state.Triage.Issues[7].Tries)
	assert.NotContains(t, f.types(), core.EventProviderDegraded)
	assert.LessOrEqual(t, f.reads, 8, "nothing but the reset has the backlog read")
	assert.Equal(t, f.state.Triage, f.replayed(t).Triage)
}

// The reads of GitHub go on during the wait.
func TestEngine_TriageLimit_ReadsGoOn(t *testing.T) {
	f := newLimitFixture(t, never)
	f.session(limitIn("session limit", 3*time.Hour))
	f.session(noFailure, reviewSeven)
	f.reviewed()

	f.run(t, time.Nanosecond)
	assert.Greater(t, f.reads, 10)
	assert.Len(t, f.at(core.EventTriageStarted), 2)
}

// A run with nothing but the wait outlasts more failures of GitHub than it would without.
func TestEngine_TriageLimit_OutlastsFailedReads(t *testing.T) {
	const failures = 2 * maxBacklogFailures

	f := newLimitFixture(t, func(read int) bool { return read > 2 && read <= 2+failures })
	f.session(limitIn("session limit", 5*time.Hour))
	f.session(noFailure, reviewSeven)
	f.reviewed()

	f.run(t, time.Nanosecond)
	assert.Greater(t, f.reads, 2+failures)
	assert.Contains(t, f.types(), core.EventProviderDegraded)
	assert.Contains(t, f.types(), core.EventVerdictApplied)
}

// A limit that resets too late, or nobody knows when, ends the triage of the run after one session.
func TestEngine_TriageLimit_LeftToTheUser(t *testing.T) {
	for name, reset := range map[string]time.Duration{"late": 48 * time.Hour, "not known": 0} {
		t.Run(name, func(t *testing.T) {
			f := newLimitFixture(t, never)
			f.session(limitIn("weekly limit", reset))

			f.run(t, time.Nanosecond)
			assert.Equal(t, core.ReasonNothingReady, f.state.Run.FinishReason)
			assert.Contains(t, f.types(), core.EventAttentionOpened)

			l, ok := core.TriageLimited(&f.state)
			require.True(t, ok)
			assert.Equal(t, "weekly limit", l.Name)
			assert.Equal(t, "You've hit your weekly limit", f.state.Triage.Issues[7].Reason[len("triage: "):])
		})
	}
}

// Once the reset is past, a run with nothing else to do gives up as any other, after as many failures.
func TestEngine_TriageLimit_GivesUpAfterTheReset(t *testing.T) {
	const reset = 10 * time.Hour

	f := newLimitFixture(t, func(read int) bool { return read > 2 })
	f.session(limitIn("session limit", 5*time.Hour))

	require.ErrorIs(t, f.tryRun(t, time.Nanosecond), observe.ErrUnreadable)

	l, ok := core.TriageLimited(&f.state)
	require.True(t, ok)

	after := 0

	for _, at := range f.at(core.EventProviderDegraded) {
		if at.After(l.Until) {
			after++
		}

		assert.True(t, at.Before(startTime.Add(reset)), "it does not go on for ever")
	}

	assert.GreaterOrEqual(t, after, maxBacklogFailures-1, "the failures before the reset do not count")
	assert.LessOrEqual(t, after, maxBacklogFailures+1)
}

// A resumed run that waits does not know its issues before the first read, which may fail.
func TestEngine_TriageLimit_ResumedWhileGitHubFails(t *testing.T) {
	f := newLimitFixture(t, func(read int) bool { return read <= 2 })
	f.session(noFailure, reviewSeven)
	f.reviewed()

	for _, e := range []struct {
		payload any
		typ     core.EventType
	}{
		{typ: core.EventRunStarted, payload: core.RunStarted{Config: testConfig()}},
		{typ: core.EventTriageStarted, payload: core.TriageStarted{Issues: []int{7}}},
		{typ: core.EventTriageFinished, payload: core.TriageFinished{
			Reason: "no luck", Limit: &core.UsageLimit{Name: "session limit", ResetsAt: startTime.Add(3 * time.Hour)},
		}},
	} {
		raw, err := json.Marshal(e.payload)
		require.NoError(t, err)

		_, err = f.store.Append(t.Context(), e.typ, raw)
		require.NoError(t, err)
	}

	f.run(t, time.Nanosecond)

	started := f.at(core.EventTriageStarted)
	require.Len(t, started, 1)
	assert.False(t, started[0].Before(startTime.Add(3*time.Hour)), "it goes on waiting")
	assert.Contains(t, f.types(), core.EventVerdictApplied)
}
