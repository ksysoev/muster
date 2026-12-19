package core

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Two events reduced on the same state of a read in progress do not see each other, and the state is not changed.
func TestReduce_ReadIsNotSharedBetweenResults(t *testing.T) {
	in := readingState()

	first, _, err := Reduce(in, event(5, EventTaskObserved, finishTime, `{"number":3,"title":"Three"}`))
	require.NoError(t, err)

	second, _, err := Reduce(in, event(5, EventTaskObserved, finishTime, `{"number":4,"title":"Four"}`))
	require.NoError(t, err)

	assert.Equal(t, []int{1, 2}, in.Backlog.Pending.Numbers(), "the input state must not change")
	assert.Equal(t, readingState(), in)
	assert.Equal(t, []int{1, 2, 3}, first.Backlog.Pending.Numbers())
	assert.Equal(t, []int{1, 2, 4}, second.Backlog.Pending.Numbers())
	assert.Equal(t, observedState().Backlog.Tasks, first.Backlog.Tasks, "tasks wait for the end of the read")
	assert.Equal(t, observedState().Backlog.Tasks, second.Backlog.Tasks)
}

// Two backlog_observed events that close the same read give results that do not share their tasks, and the state is
// not changed.
func TestReduce_ClosingReadDoesNotChangeState(t *testing.T) {
	in := readingState()
	in.Backlog.Pending = in.Backlog.Pending.add(&TaskObserved{Number: 3, Title: "Three"})

	one, _, err := Reduce(in, event(5, EventBacklogObserved, finishTime, `{"repo":"o/r","open_issues":[1,2,3],"tasks":[1,3]}`))
	require.NoError(t, err)

	other, _, err := Reduce(in, event(5, EventBacklogObserved, finishTime, `{"repo":"o/r","open_issues":[1,2,3],"tasks":[2,3]}`))
	require.NoError(t, err)

	want := readingState()
	want.Backlog.Pending = want.Backlog.Pending.add(&TaskObserved{Number: 3, Title: "Three"})

	assert.Equal(t, want, in, "the input state must not change")
	assert.Equal(t, map[int]TaskObserved{1: {Number: 1, Title: "One"}, 3: {Number: 3, Title: "Three"}}, one.Backlog.Tasks)
	assert.Equal(t, map[int]TaskObserved{2: {Number: 2, Title: "Two"}, 3: {Number: 3, Title: "Three"}}, other.Backlog.Tasks)
	assert.Nil(t, one.Backlog.Pending)
	assert.Nil(t, other.Backlog.Pending)
}

// A task observed twice in a read has the facts of its last observation when the read ends.
func TestReduce_ReadKeepsNewestFacts(t *testing.T) {
	s := observedState()

	for i, title := range []string{"first", "second"} {
		var err error

		seq := uint64(i) + 4

		payload := fmt.Sprintf(`{"number":1,"title":%q}`, title)
		s, _, err = Reduce(s, event(seq, EventTaskObserved, finishTime, payload))
		require.NoError(t, err)
	}

	got, _, err := Reduce(s, event(6, EventBacklogObserved, finishTime, `{"repo":"o/r","tasks":[1]}`))
	require.NoError(t, err)

	assert.Equal(t, "second", got.Backlog.Tasks[1].Title)
}

// An issue the closing event lists as unchanged has the facts of the last closed read, even when a read that was cut
// off observed it differently.
func TestReduce_UnchangedBeatsCutOffRead(t *testing.T) {
	in := observedState()
	in.Backlog.Pending = in.Backlog.Pending.add(&TaskObserved{Number: 1, Title: "Cut off"})

	got, _, err := Reduce(in, event(5, EventBacklogObserved, finishTime, `{"repo":"o/r","tasks":[1],"unchanged":[1]}`))

	require.NoError(t, err)
	assert.Equal(t, "One", got.Backlog.Tasks[1].Title)
}

func TestPendingTasks_MarshalJSON(t *testing.T) {
	l := pendingOf(nil, 3, 1, 3)

	got, err := json.Marshal(l)

	require.NoError(t, err)
	assert.JSONEq(t, `[3,1]`, string(got))
}

// readEvents is the events of one read of n new issues.
func readEvents(n int) []Event {
	events := make([]Event, 0, n+1)
	numbers := make([]int, n)

	var seq uint64 = 1

	for i := range n {
		seq++
		numbers[i] = i + 1
		payload := fmt.Sprintf(`{"number":%d,"title":"Issue %d","body":"Blocked by: #%d"}`, i+1, i+1, i)
		events = append(events, event(seq, EventTaskObserved, startTime, payload))
	}

	closing, _ := json.Marshal(BacklogObserved{Repo: "o/r", Viewer: "me", OpenIssues: numbers, Tasks: numbers})

	return append(events, event(seq+1, EventBacklogObserved, startTime, string(closing)))
}

// BenchmarkReduce_Read replays one read of n new issues. Time and allocations should grow about linearly with n.
func BenchmarkReduce_Read(b *testing.B) {
	for _, n := range []int{250, 500, 1000} {
		events := readEvents(n)

		b.Run(fmt.Sprintf("issues=%d", n), func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				s := startedState()

				for i := range events {
					var err error

					if s, _, err = Reduce(s, events[i]); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
