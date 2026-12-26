package core

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// record reduces one event of type typ for each of payloads.
func record[T any](t *testing.T, s State, typ EventType, payloads []T) State { //nolint:gocritic // hugeParam: a copy is what is changed
	t.Helper()

	for i := range payloads {
		raw, err := json.Marshal(payloads[i])
		require.NoError(t, err)

		s, _, err = Reduce(s, event(9, typ, finishTime, string(raw)))
		require.NoError(t, err)
	}

	return s
}

// waiting is a run that waits for new work from finishTime on for half an hour.
func waiting(expired bool) State {
	s := queueState()
	s.Run.Config.IdleExit = 30
	s.Idle = &Idle{StartedAt: finishTime, Until: finishTime.Add(30 * time.Minute), Expired: expired}

	return s
}

func TestDecide_Idle(t *testing.T) {
	fresh := waiting(false)
	fresh.Idle = nil

	off := fresh
	off.Run.Config.IdleExit = 0

	with := func(s State, tasks ...TaskObserved) State {
		s.Backlog = queueState(tasks...).Backlog

		return s
	}

	tests := []struct {
		name string
		want string // the command, with its payload
		in   State
	}{
		{name: "no wait", in: off, want: `finish_run {"reason":"done"}`},
		{name: "a wait begins", in: fresh, want: `wait_for_work {"minutes":30}`},
		{name: "a wait begins with issues left", in: with(fresh, blockedBy(2, 2)), want: `wait_for_work {"minutes":30}`},
		{name: "a wait goes on", in: waiting(false)},
		{name: "time ran out", in: waiting(true), want: `finish_run {"reason":"done"}`},
		{name: "time ran out with issues left", in: with(waiting(true), blockedBy(2, 2)), want: `finish_run {"reason":"nothing ready"}`},
		{
			name: "ready during a wait", in: with(waiting(false), TaskObserved{Number: 1}),
			want: `start_worker {"repo":"o/r","name":"r-1","worktree":"issue-1","permission_mode":"","issue":1}`,
		},
		{
			name: "ready at the last moment", in: with(waiting(true), TaskObserved{Number: 1}),
			want: `start_worker {"repo":"o/r","name":"r-1","worktree":"issue-1","permission_mode":"","issue":1}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmds, err := decide(&tt.in)
			require.NoError(t, err)

			var got strings.Builder
			for _, cmd := range cmds {
				got.WriteString(string(cmd.Type) + " " + string(cmd.Payload))
			}

			assert.Equal(t, tt.want, got.String())
		})
	}
}

func TestReduce_Idle(t *testing.T) {
	const started = `{"until":"2026-12-17T12:00:00Z"}`

	starting := waiting(true)
	starting.Workers = map[int]Worker{1: {Issue: 1, Phase: PhaseStarting}}

	withWork := waiting(false)
	withWork.Workers = map[int]Worker{1: {Issue: 1, ID: "a", Phase: PhaseEnded}}
	withWork.Backlog = queueState(TaskObserved{Number: 1, ClosingPRs: []PullRef{{Number: 9, Open: true}}}, TaskObserved{Number: 2}).Backlog
	withWork.Backlog.Pending = pendingOf(withWork.Backlog.Tasks, 1, 2)

	givenUp := waiting(false)
	left := withPR(1, PullRequestOpen)
	left.Fix.GaveUp = VerdictRed
	givenUp.Workers = map[int]Worker{1: left}
	givenUp.Backlog = queueState(TaskObserved{Number: 1}, followUpOf(2, 1)).Backlog
	givenUp.Backlog.Pending = pendingOf(givenUp.Backlog.Tasks, 1, 2)

	ended := func(reason string) State {
		s := waiting(false)
		s.Run.Finished, s.Run.FinishReason = true, reason

		return s
	}

	same := waiting(false).Idle

	tests := []struct {
		want    *Idle
		name    string
		typ     EventType
		payload string
		wantErr string
		in      State
	}{
		{
			name: "begins", in: queueState(), typ: EventIdleStarted, payload: started,
			want: &Idle{StartedAt: finishTime, Until: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)},
		},
		{name: "begins twice", in: waiting(false), typ: EventIdleStarted, payload: started, wantErr: "already waits"},
		{name: "begins without a run", typ: EventIdleStarted, payload: started, wantErr: "run not active"},
		{name: "no end", in: queueState(), typ: EventIdleStarted, payload: `{}`, wantErr: "no end of the wait"},
		{name: "bad end", in: queueState(), typ: EventIdleStarted, payload: `{"until":1}`, wantErr: "bad payload"},
		{name: "runs out", in: waiting(false), typ: EventIdleExpired, payload: `{}`, want: waiting(true).Idle},
		{name: "runs out twice", in: waiting(true), typ: EventIdleExpired, payload: `{}`, wantErr: "does not wait"},
		{name: "runs out without a wait", in: queueState(), typ: EventIdleExpired, payload: `{}`, wantErr: "does not wait"},

		{name: "a worker started", in: starting, typ: EventWorkerStarted, payload: `{"issue":1,"id":"a"}`},
		{
			name: "a worker did not start", in: starting, typ: EventWorkerStartFailed,
			payload: `{"issue":1,"kind":"worktree_exists"}`, want: starting.Idle,
		},
		{name: "a pull request to wait for", in: withWork, typ: EventBacklogObserved, payload: `{"repo":"o/r","tasks":[1]}`},
		{
			name: "a follow-up to hold back", in: givenUp, typ: EventBacklogObserved, payload: `{"repo":"o/r","tasks":[1,2]}`, want: same,
		},
		{name: "a ready issue", in: withWork, typ: EventBacklogObserved, payload: `{"repo":"o/r","tasks":[2]}`, want: same},
		{name: "an empty backlog", in: withWork, typ: EventBacklogObserved, payload: `{"repo":"o/r","tasks":[]}`, want: same},

		{name: "resumed after a crash", in: waiting(false), typ: EventRunResumed, payload: `{"config":{"idle_exit":30}}`, want: same},
		{name: "resumed after Ctrl-C", in: ended(ReasonInterrupted), typ: EventRunResumed, payload: `{"config":{"idle_exit":30}}`, want: same},
		{name: "resumed after an error", in: ended(ReasonError), typ: EventRunResumed, payload: `{"config":{"idle_exit":30}}`, want: same},
		{name: "resumed after it was done", in: ended(ReasonDone), typ: EventRunResumed, payload: `{"config":{"idle_exit":30}}`},
		{name: "resumed with another time", in: waiting(false), typ: EventRunResumed, payload: `{"config":{"idle_exit":60}}`},
		{name: "resumed without a wait", in: waiting(false), typ: EventRunResumed, payload: `{"config":{"idle_exit":0}}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := Reduce(tt.in, event(9, tt.typ, finishTime, tt.payload))

			if tt.wantErr != "" {
				require.ErrorIs(t, err, ErrInvalidEvent)
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Idle)

			if tt.typ == EventIdleExpired {
				assert.True(t, got.Backlog.Stale, "the backlog is read once more")
				assert.False(t, tt.in.Idle.Expired, "the state before is not changed")
			}
		})
	}
}

// An older version started the follow-up at once and went on waiting when that failed. Its log still replays, also when the
// run was resumed, which forgets the failed start.
func TestReduce_IdleExpiredInOldLog(t *testing.T) {
	for name, resumed := range map[string]bool{"same process": false, "resumed": true} {
		t.Run(name, func(t *testing.T) {
			left := withPR(1, PullRequestOpen)
			left.Fix.GaveUp = VerdictRed

			s := &story{t: t, state: waiting(false)}
			s.state.Workers = map[int]Worker{1: left}

			s.reads(time.Hour, TaskObserved{Number: 1}, followUpOf(2, 1))
			s.do(time.Hour, EventWorkerStarting, WorkerStarting{Issue: 2, Name: "r-2", Worktree: "issue-2"})
			s.do(time.Hour, EventWorkerStartFailed, WorkerStartFailed{Issue: 2, Kind: StartFailedWorktreeExists, Reason: "exists"})

			if resumed {
				s.do(2*time.Hour, EventRunResumed, RunResumed{Config: s.state.Run.Config})
			}

			s.do(2*time.Hour, EventIdleExpired, struct{}{})
			assert.True(t, s.state.Backlog.Stale, "the backlog is read once more")
		})
	}
}

// A run whose wait for new work is over does not end while a follow-up waits for its source.
func TestDecide_IdleExpiredWhileAFollowUpWaits(t *testing.T) {
	left := withPR(1, PullRequestOpen)
	left.Fix.GaveUp = VerdictRed

	s := &story{t: t, state: waiting(true)}
	s.state.Workers = map[int]Worker{1: left}

	assert.Empty(t, s.reads(time.Hour, TaskObserved{Number: 1}, followUpOf(2, 1)))
	s.do(2*time.Hour, EventPullRequestObserved, PullRequestObserved{Issue: 1, State: PullRequestMerged})
	assert.Equal(t, []string{"start_worker/2"}, s.reads(2*time.Hour, followUpOf(2, 1)))
}
