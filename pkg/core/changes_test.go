package core

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBacklogChanges(t *testing.T) {
	labelled := func(issue int, label string) TaskObserved {
		return TaskObserved{Number: issue, Labels: []string{label}}
	}
	active := Worker{Issue: 1, ID: "aaaa0001", Phase: PhaseWorking}

	tests := []struct {
		seen   map[int]Status
		worker *Worker // of issue 1
		name   string
		tasks  []TaskObserved
		want   []IssueChanged
	}{
		{name: "first read", tasks: []TaskObserved{{Number: 1}}},
		{name: "nothing new", seen: map[int]Status{1: StatusReady}, tasks: []TaskObserved{{Number: 1, Title: "Other"}}},
		{
			name: "new", seen: map[int]Status{}, tasks: []TaskObserved{blockedBy(3, 2, 1), {Number: 2}, labelled(1, "needs-triage")},
			want: []IssueChanged{
				{Kind: ChangeNew, Issue: 1, Status: StatusNeedsTriage}, {Kind: ChangeNew, Issue: 2, Status: StatusReady},
				{Kind: ChangeNew, Issue: 3, Status: StatusBlocked, Detail: "#1,#2"},
			},
		},
		{
			name: "label removed", seen: map[int]Status{1: StatusNeedsReview}, tasks: []TaskObserved{{Number: 1}},
			want: []IssueChanged{{Kind: ChangeStatus, Issue: 1, Status: StatusReady}},
		},
		{
			name: "blocker added", seen: map[int]Status{1: StatusReady, 2: StatusReady}, tasks: []TaskObserved{{Number: 1}, blockedBy(2, 1)},
			want: []IssueChanged{{Kind: ChangeStatus, Issue: 2, Status: StatusBlocked, Detail: "#1"}},
		},
		{
			name: "one of two blockers gone", seen: map[int]Status{1: StatusReady, 2: StatusBlocked},
			tasks: []TaskObserved{{Number: 1}, blockedBy(2, 1)},
		},
		{
			name: "gone", seen: map[int]Status{1: StatusReady, 2: StatusBlocked},
			want: []IssueChanged{{Kind: ChangeGone, Issue: 1}, {Kind: ChangeGone, Issue: 2}},
		},
		{
			name: "gone while its worker is active", seen: map[int]Status{1: StatusReady}, worker: &active,
			want: []IssueChanged{{Kind: ChangeGone, Issue: 1, Worker: "aaaa0001"}},
		},
		{
			name: "gone while its worker is being started", seen: map[int]Status{1: StatusReady},
			worker: &Worker{Issue: 1, Phase: PhaseStarting},
		},
		{
			name: "gone after its worker ended", seen: map[int]Status{1: StatusReady},
			worker: &Worker{Issue: 1, ID: "aaaa0001", Phase: PhaseEnded},
		},
		{
			name: "changed with a worker", seen: map[int]Status{1: StatusReady}, worker: &active,
			tasks: []TaskObserved{labelled(1, "needs-review")},
		},
		{
			name: "changed after it could not be started", seen: map[int]Status{1: StatusReady},
			worker: &Worker{Issue: 1, Phase: PhaseStartFailed, StartFailure: StartFailedWorktreeExists},
			tasks:  []TaskObserved{labelled(1, "needs-review")},
		},
		{name: "back while its worker is active", seen: map[int]Status{}, worker: &active, tasks: []TaskObserved{{Number: 1}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := queueState(tt.tasks...)
			s.Seen = tt.seen

			if tt.worker != nil {
				s.Workers = map[int]Worker{1: *tt.worker}
			}

			got := BacklogChanges(&s)
			assert.Equal(t, tt.want, got)

			// Recording them leaves nothing to tell.
			s = record(t, s, EventIssueChanged, got)
			assert.Empty(t, BacklogChanges(&s))

			s.Backlog.Observed = false
			s.Seen = map[int]Status{9: StatusReady}
			assert.Empty(t, BacklogChanges(&s), "the backlog is not known")
		})
	}
}

// What is seen outlives a pause, and issues with a worker are followed silently.
func TestReduce_Seen(t *testing.T) {
	read := func(s State, payload string) State {
		s.Backlog.Pending = pendingOf(s.Backlog.Tasks, 1, 2, 3)
		next, _, err := Reduce(s, event(9, EventBacklogObserved, finishTime, payload))
		require.NoError(t, err)

		return next
	}

	s := queueState(TaskObserved{Number: 1}, TaskObserved{Number: 2}, TaskObserved{Number: 3})
	s.Run.Started = false

	assert.Nil(t, read(s, `{"repo":"o/r","tasks":[1,2,3]}`).Seen, "there is no run")

	s.Run.Started = true

	empty := read(s, `{"repo":"o/r","tasks":[]}`)
	assert.Equal(t, map[int]Status{}, empty.Seen)
	assert.Empty(t, BacklogChanges(&empty))

	s = read(s, `{"repo":"o/r","tasks":[1,2,3]}`)
	assert.Equal(t, map[int]Status{1: StatusReady, 2: StatusReady, 3: StatusReady}, s.Seen)

	s.Workers = map[int]Worker{1: {Issue: 1, ID: "a", Phase: PhaseEnded}, 2: {Issue: 2, ID: "b", Phase: PhaseWorking}}

	s, _, err := Reduce(s, event(9, EventRunResumed, finishTime, `{"config":{"repo":"o/r"}}`))
	require.NoError(t, err)

	s = read(s, `{"repo":"o/r","tasks":[]}`)
	assert.Equal(t, map[int]Status{2: StatusReady, 3: StatusReady}, s.Seen)
	assert.Equal(t, []IssueChanged{{Kind: ChangeGone, Issue: 2, Worker: "b"}, {Kind: ChangeGone, Issue: 3}}, BacklogChanges(&s))
}

func TestReduce_IssueChanged(t *testing.T) {
	seen := startedState()
	seen.Seen = map[int]Status{1: StatusReady}

	tests := []struct {
		name    string
		payload string
		wantErr string
		want    map[int]Status
		in      State
	}{
		{name: "new", in: seen, payload: `{"kind":"new","issue":2,"status":"blocked"}`, want: map[int]Status{1: StatusReady, 2: StatusBlocked}},
		{name: "changed", in: seen, payload: `{"kind":"changed","issue":1,"status":"blocked"}`, want: map[int]Status{1: StatusBlocked}},
		{name: "gone", in: seen, payload: `{"kind":"gone","issue":1}`, want: map[int]Status{}},
		{
			name: "before the first read", in: startedState(), payload: `{"kind":"new","issue":1,"status":"ready"}`,
			wantErr: "no backlog was read yet",
		},
		{name: "new twice", in: seen, payload: `{"kind":"new","issue":1,"status":"ready"}`, wantErr: "issue #1 cannot be new"},
		{name: "changed but not seen", in: seen, payload: `{"kind":"changed","issue":2,"status":"ready"}`, wantErr: "issue #2 cannot be changed"},
		{name: "gone but not seen", in: seen, payload: `{"kind":"gone","issue":2}`, wantErr: "issue #2 cannot be gone"},
		{name: "unknown kind", in: seen, payload: `{"kind":"x","issue":1}`, wantErr: `unknown kind "x"`},
		{name: "unknown status", in: seen, payload: `{"kind":"changed","issue":1,"status":"x"}`, wantErr: `unknown status "x"`},
		{name: "bad payload", in: seen, payload: `{"kind":1}`, wantErr: "bad payload"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, cmds, err := Reduce(tt.in, event(9, EventIssueChanged, finishTime, tt.payload))
			assert.Empty(t, cmds)
			assert.Equal(t, map[int]Status{1: StatusReady}, seen.Seen, "the state before is not changed")

			if tt.wantErr != "" {
				require.ErrorIs(t, err, ErrInvalidEvent)
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Seen)
		})
	}
}
