package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failing returns s with call failing since since, once, with "no login".
func failing(s State, call string, since time.Time) State { //nolint:gocritic // hugeParam: a copy is what is changed
	provider := ProviderGitHub
	if call == CallAgents {
		provider = ProviderAgent
	}

	degraded := maps.Clone(s.Degraded)
	if degraded == nil {
		degraded = make(map[string]Degradation, 1)
	}

	degraded[call] = Degradation{Since: since, Provider: provider, Call: call, Error: "no login", Failures: 1}
	s.Degraded = degraded

	return s
}

func TestReduce_ProviderEvents(t *testing.T) {
	retry := finishTime.Add(time.Minute)
	backlogDown := failing(startedState(), CallBacklog, startTime)
	bothDown := failing(backlogDown, CallAgents, startTime)

	tests := []struct {
		want    map[string]Degradation
		name    string
		typ     EventType
		payload string
		wantErr string
		in      State
	}{
		{
			name: "first failure", in: startedState(), typ: EventProviderDegraded,
			payload: `{"provider":"gh","call":"gh backlog","error":"boom","retry_at":"2026-12-17T11:31:00Z"}`,
			want: map[string]Degradation{
				CallBacklog: {Since: finishTime, RetryAt: retry, Provider: ProviderGitHub, Call: CallBacklog, Error: "boom", Failures: 1},
			},
		},
		{
			name: "another failure of the streak", in: backlogDown, typ: EventProviderDegraded,
			payload: `{"provider":"gh","call":"gh backlog","error":"limited","retry_at":"2026-12-17T11:31:00Z","rate_limited":true}`,
			want: map[string]Degradation{CallBacklog: {
				Since: startTime, RetryAt: retry, Provider: ProviderGitHub, Call: CallBacklog, Error: "limited", Failures: 2, RateLimited: true,
			}},
		},
		{
			name: "another call", in: backlogDown, typ: EventProviderDegraded, payload: `{"provider":"agent","call":"agent sessions","error":"x"}`,
			want: map[string]Degradation{
				CallBacklog: backlogDown.Degraded[CallBacklog],
				CallAgents:  {Since: finishTime, Provider: ProviderAgent, Call: CallAgents, Error: "x", Failures: 1},
			},
		},
		{
			name: "another call, old names", in: backlogDown, typ: EventProviderDegraded,
			payload: `{"provider":"claude","call":"claude agents","error":"x"}`,
			want: map[string]Degradation{
				CallBacklog: backlogDown.Degraded[CallBacklog],
				CallAgents:  {Since: finishTime, Provider: ProviderAgent, Call: CallAgents, Error: "x", Failures: 1},
			},
		},
		{name: "no provider", typ: EventProviderDegraded, payload: `{"call":"gh backlog"}`, wantErr: "provider and call must be given"},
		{name: "no call", typ: EventProviderDegraded, payload: `{"provider":"gh"}`, wantErr: "provider and call must be given"},
		{name: "bad failure", typ: EventProviderDegraded, payload: `{"provider":1}`, wantErr: "bad payload"},
		{name: "recovered", in: backlogDown, typ: EventProviderRecovered, payload: `{"provider":"gh","call":"gh backlog"}`},
		{
			name: "one of two recovered", in: bothDown, typ: EventProviderRecovered, payload: `{"provider":"gh","call":"gh backlog"}`,
			want: map[string]Degradation{CallAgents: bothDown.Degraded[CallAgents]},
		},
		{
			name: "recovered, old names", in: bothDown, typ: EventProviderRecovered, payload: `{"provider":"claude","call":"claude agents"}`,
			want: map[string]Degradation{CallBacklog: bothDown.Degraded[CallBacklog]},
		},
		{
			name: "recovered but not failing", in: backlogDown, typ: EventProviderRecovered, payload: `{"provider":"claude","call":"claude agents"}`,
			wantErr: `"claude agents" is not failing`,
		},
		{name: "bad recovery", typ: EventProviderRecovered, payload: `{"call":1}`, wantErr: "bad payload"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, cmds, err := Reduce(tt.in, event(9, tt.typ, finishTime, tt.payload))
			if tt.wantErr != "" {
				require.ErrorIs(t, err, ErrInvalidEvent)
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Empty(t, cmds)
			assert.Equal(t, tt.want, s.Degraded)
		})
	}

	assert.Len(t, backlogDown.Degraded, 1, "the input is not changed")
	assert.Len(t, bothDown.Degraded, 2, "the input is not changed")
}

// A streak of failures of the agent's sessions recorded under the names of older logs is the streak of CallAgents: it
// grows, its item is the one of unreadable workers, and the recovery under the old names ends it.
func TestReduce_ProviderEvents_LegacyNames(t *testing.T) {
	const (
		degraded  = `{"provider":"claude","call":"claude agents","error":"no login"}`
		recovered = `{"provider":"claude","call":"claude agents"}`
	)

	tests := []struct {
		want   map[string]Degradation
		name   string
		events []Event
	}{
		{
			name:   "old failure",
			events: []Event{event(9, EventProviderDegraded, startTime, degraded)},
			want: map[string]Degradation{
				CallAgents: {Since: startTime, Provider: ProviderAgent, Call: CallAgents, Error: "no login", Failures: 1},
			},
		},
		{
			name: "old and new failures make one streak",
			events: []Event{
				event(9, EventProviderDegraded, startTime, degraded),
				event(10, EventProviderDegraded, finishTime, `{"provider":"agent","call":"agent sessions","error":"still"}`),
			},
			want: map[string]Degradation{
				CallAgents: {Since: startTime, Provider: ProviderAgent, Call: CallAgents, Error: "still", Failures: 2},
			},
		},
		{
			name: "old failure and recovery",
			events: []Event{
				event(9, EventProviderDegraded, startTime, degraded),
				event(10, EventProviderRecovered, finishTime, recovered),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := startedState()

			for _, e := range tt.events {
				var err error

				s, _, err = Reduce(s, e)
				require.NoError(t, err)
			}

			assert.Equal(t, tt.want, s.Degraded)

			for _, d := range s.Degraded {
				assert.Equal(t, AttentionUnreadable, degradedKind(d.Provider))
			}
		})
	}
}

// A streak of failures goes on after a pause only when the user was told of it.
func TestReduce_RunResumed_Degraded(t *testing.T) {
	down := failing(failing(startedState(), CallAgents, startTime), CallBacklog, startTime)
	down = failing(down, CallPullRequests, startTime)

	tests := []struct {
		name  string
		items []AttentionKind
		want  []string
	}{
		{name: "nobody told"},
		{name: "claude item open", items: []AttentionKind{AttentionUnreadable}, want: []string{CallAgents}},
		{name: "github item open", items: []AttentionKind{AttentionGitHubUnreadable}, want: []string{CallBacklog, CallPullRequests}},
		{
			name: "both open", items: []AttentionKind{AttentionUnreadable, AttentionGitHubUnreadable},
			want: []string{CallAgents, CallBacklog, CallPullRequests},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := down
			for i, kind := range tt.items {
				s.Attention = append(s.Attention, Attention{ID: uint64(i + 1), AttentionOpened: AttentionOpened{Kind: kind, Since: startTime}})
			}

			got, _, err := Reduce(s, event(9, EventRunResumed, finishTime, `{"config":{"repo":"o/r"}}`))
			require.NoError(t, err)

			assert.ElementsMatch(t, tt.want, slices.Collect(maps.Keys(got.Degraded)))
			assert.Len(t, down.Degraded, 3, "the input is not changed")
		})
	}
}

func TestAttentionChanges_GitHub(t *testing.T) {
	backlogDown := failing(startedState(), CallBacklog, startTime)
	item := AttentionOpened{Kind: AttentionGitHubUnreadable, Since: startTime, Text: "gh backlog: no login"}
	finished := backlogDown
	finished.Run.Finished = true

	tests := []struct {
		now      time.Time
		name     string
		opened   []AttentionOpened
		state    State
		resolved bool
	}{
		{name: "failing for a moment", state: backlogDown, now: startTime.Add(UnreadableAfter - 1)},
		{name: "failing", state: backlogDown, now: startTime.Add(UnreadableAfter), opened: []AttentionOpened{item}},
		{name: "still failing", state: withItem(backlogDown, item), now: startTime.Add(time.Hour)},
		{
			name: "the first failure counts", now: startTime.Add(UnreadableAfter),
			state:  failing(failing(startedState(), CallPullRequests, startTime.Add(time.Minute)), CallBacklog, startTime),
			opened: []AttentionOpened{item},
		},
		{
			name: "one call recovers while another fails", now: startTime.Add(time.Hour),
			state: withItem(failing(startedState(), CallPullRequests, startTime.Add(time.Minute)), item),
		},
		{name: "works again", state: withItem(startedState(), item), now: startTime.Add(time.Hour), resolved: true},
		{name: "claude does not count", state: failing(startedState(), CallAgents, startTime), now: startTime.Add(time.Hour)},
		{name: "run finished", state: finished, now: startTime.Add(time.Hour)},
		{name: "run finished with an item", state: withItem(finished, item), now: startTime.Add(time.Hour), resolved: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opened, resolved := AttentionChanges(&tt.state, tt.now)
			assert.Equal(t, tt.opened, opened)

			if tt.resolved {
				assert.Equal(t, []AttentionResolved{{ID: 5, Kind: AttentionGitHubUnreadable}}, resolved)
			} else {
				assert.Empty(t, resolved)
			}

			// Once they are recorded, nothing is left to do.
			s := tt.state

			for i, r := range resolved {
				raw, err := json.Marshal(r)
				require.NoError(t, err)

				s, _, err = Reduce(s, event(uint64(100+i), EventAttentionResolved, tt.now, string(raw)))
				require.NoError(t, err)
			}

			for i, o := range opened {
				raw, err := json.Marshal(o)
				require.NoError(t, err)

				s, _, err = Reduce(s, event(uint64(200+i), EventAttentionOpened, tt.now, string(raw)))
				require.NoError(t, err)
			}

			opened, resolved = AttentionChanges(&s, tt.now)
			assert.Empty(t, opened)
			assert.Empty(t, resolved)
		})
	}
}

// A worker's item opens once in a streak of failures of claude agents, and is resolved when the call works again.
func TestAttentionChanges_AgentsStreak(t *testing.T) {
	s := workerState(PhaseWorking)
	apply := func(seq uint64, typ EventType, at time.Time, payload any) {
		raw, err := json.Marshal(payload)
		require.NoError(t, err)

		s, _, err = Reduce(s, event(seq, typ, at, string(raw)))
		require.NoError(t, err)
	}
	failure := ProviderDegraded{Provider: ProviderAgent, Call: CallAgents, Error: "no login"}

	var opened []AttentionKind

	for i := range 10 {
		now := askedTime.Add(time.Duration(i) * time.Minute)
		apply(uint64(10+2*i), EventProviderDegraded, now, failure)

		items, resolved := AttentionChanges(&s, now)
		assert.Empty(t, resolved)

		for _, o := range items {
			opened = append(opened, o.Kind)
			apply(uint64(11+2*i), EventAttentionOpened, now, o)
		}
	}

	assert.Equal(t, []AttentionKind{AttentionUnreadable}, opened)
	assert.Equal(t, 10, s.Degraded[CallAgents].Failures)

	apply(100, EventProviderRecovered, askedTime.Add(time.Hour), ProviderRecovered{Provider: ProviderAgent, Call: CallAgents})

	items, resolved := AttentionChanges(&s, askedTime.Add(time.Hour))
	assert.Empty(t, items)
	require.Len(t, resolved, 1)
	assert.Equal(t, AttentionUnreadable, resolved[0].Kind)
}

func TestRetryDelay(t *testing.T) {
	const base = 10 * time.Second

	tests := []struct {
		name     string
		failures int
		max      time.Duration
		want     time.Duration
	}{
		{name: "no failure", failures: 0, max: MaxRetryDelay, want: base},
		{name: "first failure", failures: 1, max: MaxRetryDelay, want: base},
		{name: "second failure", failures: 2, max: MaxRetryDelay, want: 2 * base},
		{name: "fifth failure", failures: 5, max: MaxRetryDelay, want: 16 * base},
		{name: "capped", failures: 6, max: MaxRetryDelay, want: MaxRetryDelay},
		{name: "many failures", failures: 1000, max: MaxRetryDelay, want: MaxRetryDelay},
		{name: "base above the cap", failures: 1, max: base / 2, want: base / 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, RetryDelay(tt.failures, base, tt.max))
		})
	}
}

func TestLastLine(t *testing.T) {
	long := strings.Repeat("é", 250)

	tests := []struct {
		err  error
		name string
		want string
	}{
		{name: "one line", err: errors.New("  boom "), want: "boom"},
		{
			name: "last line that is not blank",
			//nolint:revive // error-strings: what gh writes, with its line ends
			err:  errors.New("gh failed:\nHTTP 502\n  bad gateway \n\n  \n"),
			want: "bad gateway",
		},
		{name: "wrapped", err: fmt.Errorf("read: %w", errors.New("x")), want: "read: x"},
		{name: "blank", err: errors.New(" \n "), want: "unknown error"},
		{name: "nil", want: "unknown error"},
		{name: "long", err: errors.New(long), want: "…" + long[:398]},
		{
			name: "long keeps the end",
			err:  errors.New(strings.Repeat("wrap: ", 40) + "gh: API rate limit exceeded"),
			want: "…" + (strings.Repeat("wrap: ", 40) + "gh: API rate limit exceeded")[240+27-199:],
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, LastLine(tt.err))
		})
	}
}

func TestRateLimitError(t *testing.T) {
	cause := errors.New("gh: API rate limit exceeded")
	reset := time.Date(2026, 12, 17, 11, 0, 0, 0, time.FixedZone("x", 3600))

	err := fmt.Errorf("failed to read the backlog: %w", &RateLimitError{Reset: reset, Err: cause})

	var limited *RateLimitError

	require.ErrorAs(t, err, &limited)
	assert.Equal(t, reset, limited.Reset)
	require.ErrorIs(t, err, cause)
	require.EqualError(t, limited, "GitHub rate limit exceeded until 2026-12-17T10:00:00Z: gh: API rate limit exceeded")
	assert.EqualError(t, &RateLimitError{}, "GitHub rate limit exceeded")
}
