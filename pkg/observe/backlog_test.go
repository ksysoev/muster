package observe

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/core/mocks"
	"github.com/ksysoev/muster/pkg/store"
)

// fixedClock always returns the same time.
type fixedClock struct{}

func (fixedClock) Now() time.Time { return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC) }

func TestBacklog(t *testing.T) {
	read := core.BacklogRead{
		Tasks: []core.TaskObserved{
			{Number: 9, Title: "Nine", Labels: []string{"bug"}},
			{Number: 2, Title: "Two", Body: "Blocked by: #9"},
		},
		Backlog: core.BacklogObserved{Repo: "o/r", Milestone: "v1", Viewer: "me", OpenIssues: []int{2, 5, 9}, Tasks: []int{2, 9}},
	}

	tracker := mocks.NewMockTracker(t)
	tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "1", 0).Return(read, nil)

	s := store.NewMemory(fixedClock{})

	require.NoError(t, Backlog(context.Background(), tracker, s, &core.Backlog{}, "o/r", "1", 0))

	events, err := s.ReadFrom(context.Background(), 0)
	require.NoError(t, err)
	require.Len(t, events, 3)

	assert.Equal(t, []core.EventType{core.EventTaskObserved, core.EventTaskObserved, core.EventBacklogObserved},
		[]core.EventType{events[0].Type, events[1].Type, events[2].Type})

	var first, second core.TaskObserved

	require.NoError(t, json.Unmarshal(events[0].Payload, &first))
	require.NoError(t, json.Unmarshal(events[1].Payload, &second))
	assert.Equal(t, read.Tasks[1], first, "tasks are recorded in ascending number")
	assert.Equal(t, read.Tasks[0], second)

	var backlog core.BacklogObserved

	require.NoError(t, json.Unmarshal(events[2].Payload, &backlog))
	assert.Equal(t, read.Backlog, backlog)

	// The recorded events replay into the backlog that was read.
	var state core.State

	for _, e := range events {
		state, _, err = core.Reduce(state, e)
		require.NoError(t, err)
	}

	assert.Equal(t, []int{2, 9}, state.Backlog.Scope)
	assert.Equal(t, read.Tasks[0], state.Backlog.Tasks[9])
}

// A second read records only what changed, and the log replays into what was read.
func TestBacklog_Unchanged(t *testing.T) {
	due := time.Date(2027, 1, 1, 0, 0, 0, 0, time.FixedZone("", 3600))
	same := core.TaskObserved{Number: 1, Title: "One", Labels: []string{}, Milestone: &core.Milestone{Title: "v1", DueOn: &due}}
	closing := func(tasks ...int) core.BacklogObserved {
		return core.BacklogObserved{Repo: "o/r", Viewer: "me", OpenIssues: tasks, Tasks: tasks}
	}

	tracker := mocks.NewMockTracker(t)
	tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(core.BacklogRead{
		Tasks: []core.TaskObserved{same, {Number: 2, Title: "Two"}, {Number: 3, Title: "Three"}}, Backlog: closing(1, 2, 3),
	}, nil).Once()
	tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(core.BacklogRead{
		Tasks: []core.TaskObserved{same, {Number: 2, Title: "Two", Body: "new"}, {Number: 4}}, Backlog: closing(1, 2, 4),
	}, nil).Once()

	s := store.NewMemory(fixedClock{})

	var state core.State

	replay := func(from uint64) []core.EventType {
		events, err := s.ReadFrom(t.Context(), from)
		require.NoError(t, err)

		types := make([]core.EventType, 0, len(events))

		for _, e := range events {
			state, _, err = core.Reduce(state, e)
			require.NoError(t, err)

			types = append(types, e.Type)
		}

		return types
	}

	require.NoError(t, Backlog(t.Context(), tracker, s, &state.Backlog, "o/r", "", 0))
	assert.Len(t, replay(1), 4)

	require.NoError(t, Backlog(t.Context(), tracker, s, &state.Backlog, "o/r", "", 0))
	assert.Equal(t, []core.EventType{core.EventTaskObserved, core.EventTaskObserved, core.EventBacklogObserved}, replay(5))

	assert.Equal(t, []int{1, 2, 4}, state.Backlog.Scope)
	assert.Len(t, state.Backlog.Tasks, 3)
	assert.Equal(t, "One", state.Backlog.Tasks[1].Title)
	assert.Equal(t, "new", state.Backlog.Tasks[2].Body)
}

func TestBacklog_Errors(t *testing.T) {
	trackerErr := errors.New("gh is not logged in: run gh auth login")

	tests := []struct {
		readErr   error
		name      string
		wantErr   string
		cancelCtx bool
	}{
		{
			name: "tracker fails", readErr: trackerErr,
			wantErr: "failed to read the backlog of o/r: gh is not logged in: run gh auth login",
		},
		{name: "store fails", cancelCtx: true, wantErr: "failed to record task_observed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tracker := mocks.NewMockTracker(t)
			tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(core.BacklogRead{
				Tasks:   []core.TaskObserved{{Number: 1}},
				Backlog: core.BacklogObserved{Repo: "o/r", Tasks: []int{1}},
			}, tt.readErr)

			ctx, cancel := context.WithCancel(context.Background())
			if tt.cancelCtx {
				cancel()
			}

			defer cancel()

			s := store.NewMemory(fixedClock{})

			err := Backlog(ctx, tracker, s, &core.Backlog{}, "o/r", "", 0)

			require.ErrorContains(t, err, tt.wantErr)

			if tt.readErr != nil {
				require.ErrorIs(t, err, tt.readErr)
			}

			assert.Equal(t, tt.readErr != nil, errors.Is(err, ErrUnreadable))

			events, rerr := s.ReadFrom(context.Background(), 0)
			require.NoError(t, rerr)
			assert.Empty(t, events, "nothing is recorded")
		})
	}
}

// failingStore fails every Append after the first ok ones.
type failingStore struct {
	core.Store
	ok int
}

func (s *failingStore) Append(ctx context.Context, typ core.EventType, payload json.RawMessage) (core.Event, error) {
	if s.ok == 0 {
		return core.Event{}, errors.New("disk full")
	}

	s.ok--

	return s.Store.Append(ctx, typ, payload)
}

func TestBacklog_StoreFailsPartWay(t *testing.T) {
	tracker := mocks.NewMockTracker(t)
	tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(core.BacklogRead{
		Tasks:   []core.TaskObserved{{Number: 1}, {Number: 2}},
		Backlog: core.BacklogObserved{Repo: "o/r", Tasks: []int{1, 2}},
	}, nil)

	mem := store.NewMemory(fixedClock{})

	err := Backlog(context.Background(), tracker, &failingStore{Store: mem, ok: 1}, &core.Backlog{}, "o/r", "", 0)

	require.ErrorContains(t, err, "failed to record task_observed: disk full")

	events, rerr := mem.ReadFrom(context.Background(), 0)
	require.NoError(t, rerr)
	require.Len(t, events, 1, "the task recorded before the failure stays")
	assert.Equal(t, core.EventTaskObserved, events[0].Type, "the read is never closed")
}
