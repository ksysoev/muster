package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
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

// manualClock is a clock that moves only when a test moves it.
type manualClock struct{ now time.Time }

func (c *manualClock) Now() time.Time { return c.now }

// degradations returns the provider_degraded events in s, each with the time it was recorded.
func degradations(t *testing.T, s core.Store) (failures []core.ProviderDegraded, at []time.Time) {
	t.Helper()

	events, err := s.ReadFrom(t.Context(), 0)
	require.NoError(t, err)

	for _, e := range events {
		if e.Type != core.EventProviderDegraded {
			continue
		}

		var p core.ProviderDegraded

		require.NoError(t, json.Unmarshal(e.Payload, &p))

		failures, at = append(failures, p), append(at, e.Time)
	}

	return failures, at
}

// types returns the types of the events in s.
func types(t *testing.T, s core.Store) []core.EventType {
	t.Helper()

	events, err := s.ReadFrom(t.Context(), 0)
	require.NoError(t, err)

	out := make([]core.EventType, 0, len(events))
	for _, e := range events {
		out = append(out, e.Type)
	}

	return out
}

func TestEngine_Degraded(t *testing.T) {
	base := 30 * time.Second
	failed := errors.New("HTTP 502\n\nbad gateway  \n") //nolint:revive // error-strings: what gh writes, with its line ends

	tests := []struct {
		err      error
		name     string
		wantErr  string
		failures int // before this one
		want     time.Duration
		limited  bool
	}{
		{name: "first failure", err: failed, want: base, wantErr: "bad gateway"},
		{name: "second failure", err: failed, failures: 1, want: 2 * base, wantErr: "bad gateway"},
		{name: "fourth failure", err: failed, failures: 3, want: 8 * base, wantErr: "bad gateway"},
		{name: "capped", err: failed, failures: 4, want: core.MaxRetryDelay, wantErr: "bad gateway"},
		{name: "long streak", err: failed, failures: 40, want: core.MaxRetryDelay, wantErr: "bad gateway"},
		{
			name: "rate limit until its reset", err: fmt.Errorf("read: %w", &core.RateLimitError{Reset: startTime.Add(time.Hour), Err: failed}),
			want: time.Hour, limited: true, wantErr: "bad gateway",
		},
		{
			name: "rate limit without a reset", err: &core.RateLimitError{Err: errors.New("API rate limit exceeded")},
			want: core.MaxRetryDelay, limited: true, wantErr: "GitHub rate limit exceeded: API rate limit exceeded",
		},
		{
			name: "rate limit that is over already", err: &core.RateLimitError{Reset: startTime.Add(-time.Minute), Err: failed},
			want: core.MaxRetryDelay, limited: true, wantErr: "bad gateway",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := &manualClock{now: startTime}
			log := store.NewMemory(clock)
			e := New(Config{Store: log, Clock: clock, PollInterval: base})

			for range tt.failures {
				require.NoError(t, e.degraded(t.Context(), core.ProviderGitHub, core.CallBacklog, startTime, failed))
			}

			require.NoError(t, e.degraded(t.Context(), core.ProviderGitHub, core.CallBacklog, startTime, tt.err))

			got := e.state.Degraded[core.CallBacklog]
			assert.Equal(t, tt.failures+1, got.Failures)
			assert.Equal(t, startTime.Add(tt.want), got.RetryAt)
			assert.Equal(t, tt.limited, got.RateLimited)
			assert.Equal(t, tt.wantErr, got.Error)
		})
	}
}

func TestEngine_Due(t *testing.T) {
	later := startTime.Add(time.Minute)

	tests := []struct {
		degraded map[string]core.Degradation
		name     string
		call     string
		want     bool
	}{
		{name: "nothing fails", call: core.CallBacklog, want: true},
		{
			name: "before the retry", call: core.CallBacklog,
			degraded: map[string]core.Degradation{core.CallBacklog: {Provider: core.ProviderGitHub, RetryAt: later}},
		},
		{
			name: "at the retry", call: core.CallBacklog, want: true,
			degraded: map[string]core.Degradation{core.CallBacklog: {Provider: core.ProviderGitHub, RetryAt: startTime}},
		},
		{
			name: "another call fails", call: core.CallPullRequests, want: true,
			degraded: map[string]core.Degradation{core.CallBacklog: {Provider: core.ProviderGitHub, RetryAt: later}},
		},
		{
			name: "GitHub's rate limit is hit by another call", call: core.CallPullRequests,
			degraded: map[string]core.Degradation{core.CallBacklog: {Provider: core.ProviderGitHub, RetryAt: later, RateLimited: true}},
		},
		{
			name: "GitHub's rate limit does not hold Claude", call: core.CallAgents, want: true,
			degraded: map[string]core.Degradation{core.CallBacklog: {Provider: core.ProviderGitHub, RetryAt: later, RateLimited: true}},
		},
		{
			name: "GitHub's rate limit is reset", call: core.CallPullRequests, want: true,
			degraded: map[string]core.Degradation{core.CallBacklog: {Provider: core.ProviderGitHub, RetryAt: startTime, RateLimited: true}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := New(Config{})
			e.state.Degraded = tt.degraded

			assert.Equal(t, tt.want, e.due(tt.call, startTime))
		})
	}
}

// A backlog that cannot be read, or whose read hangs until it times out, is recorded as a failure of gh backlog with the
// last line of the error. It is never taken for an empty one: no issue is gone and nothing is started until it is read
// again, which is recorded too.
func TestEngine_Run_BacklogDegraded(t *testing.T) {
	tests := []struct {
		fail    func(ctx context.Context) error
		name    string
		wantErr string
	}{
		{
			name: "fails", wantErr: "no network",
			//nolint:revive // error-strings: what gh writes, with its line ends
			fail: func(context.Context) error { return errors.New("gh: exit status 1\nno network\n") },
		},
		{
			name: "hangs", wantErr: "context deadline exceeded",
			fail: func(ctx context.Context) error {
				// As the gh runner's own time limit does.
				ctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
				defer cancel()

				<-ctx.Done()

				return ctx.Err()
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(map[int][]int{1: nil, 2: nil})
			w.works[1] = 3
			// From the read after the end of the first worker until well after.
			failing := 0
			w.onBacklog = func(int) error {
				if _, running := w.looks[1]; (!running && len(w.started) == 1) && failing < 4 {
					failing++

					return tt.fail(t.Context())
				}

				return nil
			}

			s := store.NewMemory(fixedClock{})

			require.NoError(t, w.run(t.Context(), s, 1))
			assert.Equal(t, []int{1, 2}, w.started)
			require.Equal(t, 4, failing)

			failures, _ := degradations(t, s)
			require.Len(t, failures, 4)

			for _, p := range failures {
				assert.Equal(t, core.ProviderGitHub, p.Provider)
				assert.Equal(t, core.CallBacklog, p.Call)
				assert.Equal(t, tt.wantErr, p.Error)
			}

			all := types(t, s)
			first := slices.Index(all, core.EventProviderDegraded)
			back := slices.Index(all, core.EventProviderRecovered)

			require.Positive(t, first)
			require.Greater(t, back, first)
			assert.NotContains(t, all[first:back], core.EventWorkerStarting, "nothing is started without a backlog")
			assert.NotContains(t, all[first:back], core.EventIssueChanged, "an unread backlog changes nothing")
			assert.Contains(t, all[back:], core.EventWorkerStarting)

			events, err := s.ReadFrom(t.Context(), 0)
			require.NoError(t, err)

			for _, e := range events {
				if e.Type == core.EventIssueChanged {
					var change core.IssueChanged

					require.NoError(t, json.Unmarshal(e.Payload, &change))
					assert.NotEqual(t, core.ChangeGone, change.Kind)
				}
			}
		})
	}
}

// claude agents failing makes no worker look ended, and is recorded with the last line of the error until it works.
func TestEngine_Run_AgentsDegraded(t *testing.T) {
	s := &scene{now: startTime, looks: join(sees(1, working), fails(3), sees(1, working))}
	log := store.NewMemory(s)

	require.NoError(t, New(s.config(log)).Run(t.Context(), testConfig()))

	failures, _ := degradations(t, log)
	require.Len(t, failures, 3)

	for _, p := range failures {
		assert.Equal(t, core.ProviderDegraded{Provider: core.ProviderAgent, Call: core.CallAgents, Error: "no login", RetryAt: p.RetryAt}, p)
	}

	_, _, state := replayStarts(t, log)
	assert.Equal(t, core.ResultStopped, state.Workers[7].Result.Status, "the worker's own result, not an end")
	assert.Empty(t, state.Degraded)

	events, err := log.ReadFrom(t.Context(), 0)
	require.NoError(t, err)

	for _, e := range events {
		if e.Type == core.EventWorkerObserved {
			var o core.WorkerObserved

			require.NoError(t, json.Unmarshal(e.Payload, &o))
			assert.NotEqual(t, core.WorkerEnded, o.State)
		}
	}
}

// GitHub failing for 5 minutes needs the user once; the item is resolved when it works again.
func TestEngine_Run_GitHubUnreadable(t *testing.T) {
	tests := []struct {
		name  string
		want  []string
		until int // the first read that works again
	}{
		{name: "for a moment", until: 5, want: slices.Concat(degradedTimes(3), []string{"provider_recovered"})},
		{
			name: "for long", until: 10,
			want: slices.Concat(degradedTimes(5), []string{"+github_unreadable"}, degradedTimes(3),
				[]string{"provider_recovered", "-github_unreadable"}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &scene{now: startTime, looks: sees(15, working)}
			s.backlogErr = func(read int) error {
				if read > 1 && read < tt.until {
					return errors.New("no network")
				}

				return nil
			}
			log := store.NewMemory(s)

			require.NoError(t, New(s.config(log)).Run(t.Context(), testConfig()))
			assert.Equal(t, tt.want, marks(t, log))

			events, err := log.ReadFrom(t.Context(), 0)
			require.NoError(t, err)

			for _, e := range events {
				if e.Type == core.EventAttentionOpened {
					assert.Contains(t, string(e.Payload), `"text":"gh backlog: no network"`)
				}
			}
		})
	}
}

// A call that keeps failing is made again after the poll interval, and after twice as long each time it fails again.
func TestEngine_Run_Backoff(t *testing.T) {
	// A look at the worker takes as long as the poll interval.
	s := &scene{now: startTime, looks: sees(80, working), step: time.Millisecond}
	s.backlogErr = func(read int) error {
		if read > 1 && read < 8 {
			return errors.New("no network")
		}

		return nil
	}
	log := store.NewMemory(s)

	require.NoError(t, New(s.config(log)).Run(t.Context(), testConfig()))

	failures, at := degradations(t, log)
	require.Len(t, failures, 6)
	require.Greater(t, len(s.readAt), 8)

	for i := range failures {
		delay := time.Millisecond << i
		assert.Equal(t, at[i].Add(delay), failures[i].RetryAt, "failure %d", i+1)
		// The reads are the first (which works), the failing ones and the one that works again.
		assert.Equal(t, delay, s.readAt[i+2].Sub(s.readAt[i+1]), "time before read %d", i+3)
	}
}

// While GitHub's rate limit is hit, nothing is read from GitHub until it is reset.
func TestEngine_Run_RateLimited(t *testing.T) {
	var reset time.Time

	s := &scene{now: startTime, looks: sees(20, working)}
	s.backlogErr = func(read int) error {
		if read == 2 {
			reset = s.now.Add(10 * time.Minute)

			return &core.RateLimitError{Reset: reset, Err: errors.New("gh: API rate limit exceeded")}
		}

		return nil
	}
	log := store.NewMemory(s)

	require.NoError(t, New(s.config(log)).Run(t.Context(), testConfig()))

	failures, _ := degradations(t, log)
	require.Len(t, failures, 1)
	assert.True(t, failures[0].RateLimited)
	assert.Equal(t, reset, failures[0].RetryAt)

	require.Greater(t, len(s.readAt), 3)
	assert.Equal(t, reset, s.readAt[2], "the next read is at the reset, and not before")
}

// A pull request whose gate cannot be read is not merged before it can be read again.
func TestEngine_Run_GateDegraded(t *testing.T) {
	m := newMerger(map[int][]int{1: nil})
	m.gate[1] = func(look int, _ *core.GateObserved) error {
		if look <= 3 {
			return errors.New("HTTP 502\nno network")
		}

		return nil
	}

	s := store.NewMemory(m)

	require.NoError(t, m.work(t.Context(), s))

	failures, _ := degradations(t, s)
	require.Len(t, failures, 3)

	for _, p := range failures {
		assert.Equal(t, core.ProviderGitHub, p.Provider)
		assert.Equal(t, core.CallPullRequests, p.Call)
		assert.Equal(t, "no network", p.Error)
	}

	all := types(t, s)
	back := slices.Index(all, core.EventProviderRecovered)

	require.Positive(t, back)
	assert.NotContains(t, all[:back], core.EventMergeStarted, "no merge without a fresh verdict")
	assert.Contains(t, all[back:], core.EventMergeStarted)
}

// A look that runs out of time ends at the read that did, and calls GitHub no more with the time that is over. It is a
// failure only when no read in it worked.
func TestEngine_Run_PullRequestsOutOfTime(t *testing.T) {
	tests := []struct {
		name     string
		hang     int // the issue whose first read lasts until the look's time is over
		degraded int
	}{
		{name: "after a read that worked", hang: 2, degraded: 0},
		{name: "before any read worked", hang: 1, degraded: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(map[int][]int{1: nil, 2: nil, 3: nil})
			s := store.NewMemory(fixedClock{})
			forge := &hanging{world: w, issue: tt.hang}
			engine := w.config(s)
			engine.PullRequestsTimeout = 30 * time.Millisecond
			engine.Forge = forge
			cfg := testConfig()
			cfg.Parallel = 3

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			require.NoError(t, New(engine).Run(ctx, cfg))

			assert.True(t, forge.hung)
			assert.Zero(t, forge.late, "no read after the time of the look is over")

			failures, _ := degradations(t, s)
			assert.Len(t, failures, tt.degraded)

			_, _, state := replayStarts(t, s)
			assert.Equal(t, core.ReasonDone, state.Run.FinishReason)
		})
	}
}

// hanging is a forge whose first read of the pull request of issue in a look at the pull requests, which is the read
// with little time left, lasts until the time of the look is over.
type hanging struct {
	*world
	issue int
	// late counts the reads made after the time of the look was over.
	late int
	hung bool
}

func (f *hanging) PullRequestState(ctx context.Context, repo, url string) (core.PullRequestState, error) {
	if ctx.Err() != nil {
		f.late++

		return "", ctx.Err()
	}

	deadline, ok := ctx.Deadline()
	if !f.hung && ok && time.Until(deadline) < time.Second && strings.HasSuffix(url, "/"+strconv.Itoa(f.issue)) {
		f.hung = true

		<-ctx.Done()

		return "", ctx.Err()
	}

	return f.world.PullRequestState(ctx, repo, url)
}

// A pull request that cannot be read does not make GitHub fail while others can be read: the merge they allow is not
// put off, and the reason is still recorded for the gate.
func TestEngine_Run_OnePullRequestUnreadable(t *testing.T) {
	m := newMerger(map[int][]int{1: nil, 2: nil})
	m.gate[1] = func(look int, _ *core.GateObserved) error {
		if look == 1 {
			return errors.New("no such pull request")
		}

		return nil
	}

	s := store.NewMemory(m)

	require.NoError(t, m.work(t.Context(), s))

	failures, _ := degradations(t, s)
	assert.Empty(t, failures)
	assert.Contains(t, mergeStory(t, s), "3: #1 unknown no such pull request")
	assert.Contains(t, mergeStory(t, s), "3: #2 merging")
}

// GitHub's rate limit hit by the read of one pull request ends the look: no other is read before the reset, and the
// next look begins with it.
func TestEngine_Run_PullRequestsRateLimited(t *testing.T) {
	m := &limitedGate{merger: newMerger(map[int][]int{1: nil, 2: nil}), limited: 1}
	s := store.NewMemory(m)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	cfg := testConfig()
	cfg.NoMerge, cfg.Parallel = false, 2

	engine := m.config(s)
	engine.Tracker, engine.Forge, engine.Clock = m, m, m

	require.NoError(t, New(engine).Run(ctx, cfg))

	failures, _ := degradations(t, s)
	require.Len(t, failures, 1)
	assert.True(t, failures[0].RateLimited)
	assert.Equal(t, m.reset, failures[0].RetryAt)

	require.NotEmpty(t, m.read)
	assert.Equal(t, 1, m.read[0], "the next look begins with the pull request that hit the limit")
	assert.Zero(t, m.early, "no read before the reset")
}

// limitedGate is a merger whose clock moves on a second each time it is read and whose first read of the gate of issue
// limited hits GitHub's rate limit for a minute.
type limitedGate struct {
	*merger
	reset time.Time
	// read are the issues whose gate was read after the limit was hit, in order.
	read    []int
	limited int
	// early counts the reads of the gate before the reset.
	early int
}

func (l *limitedGate) Now() time.Time {
	l.now = l.now.Add(time.Second)

	return l.now
}

func (l *limitedGate) ReadGate(ctx context.Context, repo, url string) (core.GateObserved, error) {
	issue := l.issue(url)

	switch {
	case l.reset.IsZero() && issue == l.limited:
		l.reset = l.now.Add(time.Minute)

		return core.GateObserved{}, &core.RateLimitError{Reset: l.reset, Err: errors.New("API rate limit exceeded")}
	case l.reset.IsZero():
	case l.now.Before(l.reset):
		l.early++
	default:
		l.read = append(l.read, issue)
	}

	return l.merger.ReadGate(ctx, repo, url)
}

// A worker whose notes cannot be read does not make the list of sessions a failed call.
func TestEngine_Run_OneWorkerUnreadable(t *testing.T) {
	looks := join(sees(1, working), sees(3, working), sees(1, working))
	for i := 1; i < 4; i++ {
		looks[i].err = errors.New("failed to read the result of issue #7: bad json")
	}

	s := &scene{now: startTime, looks: looks}
	log := store.NewMemory(s)

	require.NoError(t, New(s.config(log)).Run(t.Context(), testConfig()))

	failures, _ := degradations(t, log)
	assert.Empty(t, failures)
	assert.NotContains(t, types(t, log), core.EventProviderRecovered)
}

func TestListFailure(t *testing.T) {
	list := fmt.Errorf("%w: no login", core.ErrWorkersUnreadable)
	single := errors.New("failed to read the result of issue #7")

	tests := []struct {
		err  error
		want error
		name string
	}{
		{name: "none", err: nil, want: nil},
		{name: "single worker", err: single, want: nil},
		{name: "list", err: list, want: list},
		{name: "list and single worker", err: errors.Join(list, single), want: list},
		{
			name: "list with its cause",
			err:  fmt.Errorf("%w: %w", core.ErrWorkersUnreadable, errors.New("claude: daemon not running")),
			want: fmt.Errorf("%w: %w", core.ErrWorkersUnreadable, errors.New("claude: daemon not running")),
		},
		{
			name: "list with its cause and single worker",
			err:  errors.Join(fmt.Errorf("%w: %w", core.ErrWorkersUnreadable, errors.New("no daemon")), single),
			want: fmt.Errorf("%w: %w", core.ErrWorkersUnreadable, errors.New("no daemon")),
		},
		{name: "single workers", err: errors.Join(single, single), want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, listFailure(tt.err))
		})
	}
}

// engineWith returns an engine on runtime and forge whose run has workers, at startTime on a clock that does not move.
func engineWith(t *testing.T, runtime core.Runtime, forge core.Forge, workers ...core.Worker) (*Engine, core.Store) {
	t.Helper()

	clock := &manualClock{now: startTime}
	log := store.NewMemory(clock)
	e := New(Config{Store: log, Clock: clock, Runtime: runtime, Forge: forge, Hints: claude.Hints{}, PollInterval: 30 * time.Second})
	e.state.Run.Config = testConfig()
	e.state.Workers = make(map[int]core.Worker)

	for i := range workers {
		e.state.Workers[workers[i].Issue] = workers[i]
	}

	return e, log
}

// A streak of a call that is no longer made ends: claude agents is called once to find out whether it works again, and
// gh pull requests, when no pull request waits any more, has nothing to fail.
func TestEngine_StreakWithoutCall(t *testing.T) {
	done := core.Worker{Issue: 7, ID: testID, Phase: core.PhaseFinished, Result: &core.WorkerFinished{Issue: 7, Status: core.ResultStopped}}

	tests := []struct {
		look     func(e *Engine, ctx context.Context) error
		setup    func(r *mocks.MockRuntime)
		name     string
		call     string
		provider core.Provider
	}{
		{
			name: "claude agents", provider: core.ProviderAgent, call: core.CallAgents,
			setup: func(r *mocks.MockRuntime) {
				r.EXPECT().ObserveWorkers(mock.Anything, []core.Worker(nil)).Return(nil, nil).Once()
			},
			look: (*Engine).observeAgents,
		},
		{
			name: "gh pull requests", provider: core.ProviderGitHub, call: core.CallPullRequests,
			setup: func(*mocks.MockRuntime) {},
			look:  (*Engine).observePullRequests,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runtime := mocks.NewMockRuntime(t)
			tt.setup(runtime)

			e, log := engineWith(t, runtime, mocks.NewMockForge(t), done)
			require.NoError(t, e.degraded(t.Context(), tt.provider, tt.call, startTime.Add(-time.Hour), errors.New("no network")))

			require.NoError(t, tt.look(e, t.Context()))
			assert.Equal(t, []core.EventType{core.EventProviderDegraded, core.EventProviderRecovered}, types(t, log))
			assert.Empty(t, e.state.Degraded)
		})
	}
}

// While claude agents is not made again yet, the results that workers wrote are still read and recorded.
func TestEngine_ResultsWhileAgentsDegraded(t *testing.T) {
	working := core.Worker{Issue: 7, ID: testID, Name: "issue-7", Worktree: "issue-7", Phase: core.PhaseWorking, RequestedAt: startTime}
	result := core.WorkerFinished{Issue: 7, ID: testID, Status: core.ResultStopped, Reason: "enough"}

	runtime := mocks.NewMockRuntime(t)
	runtime.EXPECT().ReadResults(mock.Anything, []core.Worker{working}).Return([]core.WorkerFinished{result}, nil).Once()

	e, log := engineWith(t, runtime, nil, working)
	require.NoError(t, e.degraded(t.Context(), core.ProviderAgent, core.CallAgents, startTime, errors.New("no login")))
	require.False(t, e.due(core.CallAgents, startTime))

	require.NoError(t, e.observeAgents(t.Context()))
	assert.Equal(t, []core.EventType{core.EventProviderDegraded, core.EventWorkerFinished}, types(t, log))
	assert.Equal(t, core.PhaseFinished, e.state.Workers[7].Phase)
	assert.Contains(t, e.state.Degraded, core.CallAgents, "the list is not read, so the call is still failing")
}

// A start look that keeps failing while the sessions can be listed for the other workers is logged once.
func TestEngine_StartLookFailsWhileListWorks(t *testing.T) {
	var logs bytes.Buffer

	prev := slog.Default()

	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	starting := core.Worker{Issue: 7, Name: "issue-7", Worktree: "issue-7", Phase: core.PhaseStarting, RequestedAt: startTime}
	working := core.Worker{Issue: 8, ID: testID, Name: "issue-8", Worktree: "issue-8", Phase: core.PhaseWorking, RequestedAt: startTime}

	runtime := mocks.NewMockRuntime(t)
	runtime.EXPECT().FindWorker(mock.Anything, mock.Anything).Return(core.WorkerRef{}, false, errors.New("no transcript")).Times(2)
	runtime.EXPECT().ObserveWorkers(mock.Anything, []core.Worker{working}).Return(nil, nil).Times(2)

	e, log := engineWith(t, runtime, nil, starting, working)

	for range 2 {
		require.NoError(t, e.observeAgents(t.Context()))
	}

	assert.Equal(t, core.PhaseStarting, e.state.Workers[7].Phase)
	assert.Empty(t, types(t, log), "the list worked")
	assert.Equal(t, 1, strings.Count(logs.String(), "Looking for a session again later"), logs.String())
	assert.Contains(t, logs.String(), "issue=7")
}
