package core

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// story reduces events one after the other, each at a time after startTime.
type story struct {
	t     *testing.T
	state State
}

// do applies an event and returns the ids of the commands that follow.
func (s *story) do(at time.Duration, typ EventType, payload any) []string {
	s.t.Helper()

	raw, err := json.Marshal(payload)
	require.NoError(s.t, err)

	next, cmds, err := Reduce(s.state, Event{Type: typ, Time: startTime.Add(at), Payload: raw})
	require.NoError(s.t, err)

	s.state = next

	ids := make([]string, 0, len(cmds))
	for _, cmd := range cmds {
		ids = append(ids, cmd.ID)
	}

	return ids
}

// sees looks at the pull request of issue 1 like the engine does: what is no news is not recorded.
func (s *story) sees(at time.Duration, change func(o *GateObserved)) []string {
	s.t.Helper()

	o := passing(change)
	if !GateNews(&s.state, &o, startTime.Add(at)) {
		return nil
	}

	return s.do(at, EventGateObserved, o)
}

// merging is a run that merges, whose worker for issue 1 reported a pull request and that has nothing else to do.
func merging(t *testing.T) *story {
	t.Helper()

	s := queueState(TaskObserved{Number: 1})
	s.Workers = map[int]Worker{1: withPR(1, "")}

	return &story{t: t, state: s}
}

var (
	merge        = []string{"merge_pull_request/1"}
	settle       = []string{"delete_branch/1", "keep_notes/1"}
	queued       = func(o *GateObserved) { o.Queued = true }
	red          = func(o *GateObserved) { o.Checks[0].State = CheckFailed }
	mergedByUser = func(o *GateObserved) { o.State = PullRequestMerged }
)

func TestMerge_Done(t *testing.T) {
	s := merging(t)

	assert.Empty(t, s.sees(0, red))
	assert.Equal(t, Verdict{Kind: VerdictRed, Detail: "test"}, s.state.Workers[1].Gate)
	assert.Equal(t, merge, s.sees(time.Minute, nil))
	assert.Empty(t, s.do(time.Minute, EventMergeStarted, MergeStarted{Issue: 1, Head: "abc"}))
	assert.Equal(t, settle, s.do(2*time.Minute, EventMergeFinished, MergeFinished{Issue: 1, State: MergeDone, Method: "squash"}))

	w := s.state.Workers[1]
	assert.Equal(t, PullRequestMerged, w.PullRequest)
	assert.Equal(t, startTime.Add(2*time.Minute), w.MergedAt)
	assert.True(t, s.state.Backlog.Stale, "the backlog is read again")

	assert.Empty(t, s.do(2*time.Minute, EventBranchDeleted, BranchDeleted{Issue: 1}))
	assert.Equal(t, []string{"remove_worker/1"}, s.do(2*time.Minute, EventNotesKept, NotesKept{Issue: 1, ID: "aaaa", Outcome: NotesNone}))
	s.do(2*time.Minute, EventWorkerRemoved, WorkerRemoved{Issue: 1, ID: "aaaa"})
	assert.Equal(t, CleanupDone, s.state.Workers[1].Cleanup)
}

func TestMerge_ByUser(t *testing.T) {
	s := merging(t)

	assert.Equal(t, []string{"keep_notes/1"}, s.sees(0, mergedByUser), "the branch is the user's")
	assert.Equal(t, PullRequestMerged, s.state.Workers[1].PullRequest)
}

func TestMerge_LeftAlone(t *testing.T) {
	tests := []struct {
		change func(o *GateObserved)
		name   string
	}{
		{name: "pending", change: func(o *GateObserved) { o.Checks[0].State = CheckPending }},
		{name: "draft", change: func(o *GateObserved) { o.Draft = true }},
		{name: "unknown", change: func(o *GateObserved) { o.Reason = "no network" }},
		{name: "red", change: red},
		{name: "conflict", change: func(o *GateObserved) { o.Mergeable = MergeableConflicting }},
		{name: "behind", change: func(o *GateObserved) { o.MergeStatus = MergeStatusBehind }},
		{name: "changes requested", change: func(o *GateObserved) { o.ReviewDecision = ReviewChangesRequested }},
		{name: "auto-merge turned on by the user", change: queued},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := merging(t)

			assert.Empty(t, s.sees(0, tt.change))
			assert.NotEmpty(t, s.state.Workers[1].Gate.Kind)
			assert.Equal(t, ActivityPullRequest, Remaining(&s.state))

			before := s.state
			assert.Empty(t, s.sees(time.Minute, tt.change))
			assert.Equal(t, before, s.state, "the same verdict is no news")

			assert.Equal(t, merge, s.sees(2*time.Minute, nil), "it is merged once it passes")
		})
	}
}

func TestMerge_NoMerge(t *testing.T) {
	s := merging(t)
	s.state.Run.Config.NoMerge = true

	assert.Empty(t, s.sees(0, nil))
	assert.False(t, s.state.Workers[1].Merge.Wanted)
}

func TestMerge_Closed(t *testing.T) {
	s := merging(t)

	s.sees(0, func(o *GateObserved) { o.State = PullRequestClosed })

	w := s.state.Workers[1]
	assert.Equal(t, PullRequestClosed, w.PullRequest)
	assert.Empty(t, w.Cleanup, "the worker stays")
	assert.True(t, s.state.Backlog.Stale)
}

// A pull request that is not the worker's is never merged, also when it could not be read before.
func TestMerge_NotTheWorkers(t *testing.T) {
	s := merging(t)

	s.sees(0, func(o *GateObserved) { o.Reason = "no network" })
	assert.False(t, WaitingPRs(&s.state)[0].ByUser)

	assert.Empty(t, s.sees(time.Minute, func(o *GateObserved) { o.OtherAuthor = true }))
	assert.True(t, s.state.Workers[1].Gate.ByUser)
	assert.True(t, WaitingPRs(&s.state)[0].ByUser)
}

// After a refused start the run still merges the pull requests that it has.
func TestMerge_AfterRefusedStart(t *testing.T) {
	s := merging(t)
	s.state.Workers[2] = Worker{Issue: 2, Phase: PhaseStartFailed, StartFailure: StartFailedRefused}

	assert.Empty(t, s.sees(0, red), "the run goes on")
	assert.Equal(t, merge, s.sees(time.Minute, nil))
	s.do(time.Minute, EventMergeStarted, MergeStarted{Issue: 1, Head: "abc"})
	s.do(time.Minute, EventMergeFinished, MergeFinished{Issue: 1, State: MergeDone})
	s.do(time.Minute, EventNotesKept, NotesKept{Issue: 1, ID: "aaaa", Outcome: NotesNone})
	assert.Equal(t, []string{"finish_run"}, s.do(time.Minute, EventWorkerRemoved, WorkerRemoved{Issue: 1, ID: "aaaa"}))

	s = merging(t)
	s.state.Workers[2] = Worker{Issue: 2, Phase: PhaseStartFailed, StartFailure: StartFailedRefused}
	assert.Equal(t, []string{"finish_run"}, s.sees(0, func(o *GateObserved) { o.OtherAuthor = true }), "nothing to wait for")
}

func TestMerge_Failed(t *testing.T) {
	s := merging(t)

	require.Equal(t, merge, s.sees(0, nil))
	s.do(0, EventMergeStarted, MergeStarted{Issue: 1, Head: "abc"})
	assert.Empty(t, s.do(0, EventMergeFinished, MergeFinished{Issue: 1, State: MergeFailed, Reason: "refused"}))
	assert.Equal(t, "refused", s.state.Workers[1].Merge.Reason)

	assert.Empty(t, s.sees(9*time.Minute, nil))
	assert.Equal(t, merge, s.sees(10*time.Minute, nil), "tried again after 10 minutes")

	s.do(10*time.Minute, EventMergeStarted, MergeStarted{Issue: 1, Head: "abc"})
	s.do(10*time.Minute, EventMergeFinished, MergeFinished{Issue: 1, State: MergeFailed, Reason: "refused"})
	assert.Empty(t, s.sees(11*time.Minute, red))
	assert.Equal(t, merge, s.sees(12*time.Minute, func(o *GateObserved) { o.Head = "def" }), "at once when it passes anew")
	assert.Equal(t, []string{"keep_notes/1"}, s.sees(13*time.Minute, mergedByUser), "the branch is the user's")
}

func TestMerge_Queued(t *testing.T) {
	// ask is a run whose request was queued at startTime.
	ask := func(t *testing.T) *story {
		t.Helper()

		s := merging(t)
		require.Equal(t, merge, s.sees(0, nil))
		s.do(0, EventMergeStarted, MergeStarted{Issue: 1, Head: "abc"})
		assert.Empty(t, s.do(0, EventMergeFinished, MergeFinished{Issue: 1, State: MergeQueued}))

		return s
	}

	t.Run("merged by the queue", func(t *testing.T) {
		s := ask(t)

		assert.Empty(t, s.sees(time.Hour, queued), "not asked again")
		assert.Equal(t, settle, s.sees(time.Hour, mergedByUser))
	})

	t.Run("off the queue for a moment", func(t *testing.T) {
		s := ask(t)

		assert.Empty(t, s.sees(time.Minute, nil))
		assert.Empty(t, s.sees(2*time.Minute, queued))
		assert.Empty(t, s.sees(4*time.Minute, nil))
		assert.Equal(t, MergeQueued, s.state.Workers[1].Merge.State)
	})

	t.Run("dropped", func(t *testing.T) {
		s := ask(t)

		assert.Empty(t, s.sees(time.Minute, nil))
		assert.Empty(t, s.sees(3*time.Minute, nil))
		assert.Equal(t, MergeDropped, s.state.Workers[1].Merge.State)
		assert.Empty(t, s.sees(time.Hour, nil), "never asked again")

		opened, _ := AttentionChanges(&s.state, startTime)
		require.Len(t, opened, 1)
		assert.Equal(t, AttentionMergeDropped, opened[0].Kind)
		assert.True(t, WaitingPRs(&s.state)[0].ByUser)
	})

	t.Run("failed but queued nevertheless", func(t *testing.T) {
		s := merging(t)
		s.sees(0, nil)
		s.do(0, EventMergeStarted, MergeStarted{Issue: 1, Head: "abc"})
		s.do(0, EventMergeFinished, MergeFinished{Issue: 1, State: MergeFailed, Reason: "timeout"})

		assert.Empty(t, s.sees(time.Hour, queued))
		assert.Equal(t, MergeQueued, s.state.Workers[1].Merge.State)
	})
}

// A process that dies while it merges leaves the outcome open. The next one looks at the pull request first.
func TestMerge_Resumed(t *testing.T) {
	tests := []struct {
		change func(o *GateObserved)
		name   string
		want   []string
	}{
		{name: "merged meanwhile", change: mergedByUser, want: settle},
		{name: "not merged", want: merge},
		{name: "queued", change: queued, want: []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := merging(t)
			s.sees(0, nil)
			s.do(0, EventMergeStarted, MergeStarted{Issue: 1, Head: "abc"})

			assert.Empty(t, s.do(time.Hour, EventRunResumed, RunResumed{Config: s.state.Run.Config}), "nothing is merged unseen")
			assert.Equal(t, tt.want, s.sees(time.Hour, tt.change))
		})
	}

	t.Run("the request did not arrive", func(t *testing.T) {
		s := merging(t)
		s.sees(0, nil)
		s.do(0, EventMergeStarted, MergeStarted{Issue: 1, Head: "abc"})
		s.do(time.Hour, EventRunResumed, RunResumed{Config: s.state.Run.Config})

		assert.Empty(t, s.sees(time.Hour, red))
		assert.Zero(t, s.state.Workers[1].Merge)
		assert.Equal(t, []string{"keep_notes/1"}, s.sees(2*time.Hour, mergedByUser), "the branch is the user's")
	})

	t.Run("without merging", func(t *testing.T) {
		s := merging(t)
		s.sees(0, nil)
		s.do(0, EventMergeStarted, MergeStarted{Issue: 1, Head: "abc"})

		cfg := s.state.Run.Config
		cfg.NoMerge = true
		s.do(time.Hour, EventRunResumed, RunResumed{Config: cfg})

		assert.NotContains(t, s.do(time.Hour, EventPullRequestObserved, PullRequestObserved{Issue: 1, State: PullRequestMerged}),
			"delete_branch/1")
	})

	t.Run("before the request", func(t *testing.T) {
		s := merging(t)
		s.sees(0, nil)

		assert.Empty(t, s.do(time.Hour, EventRunResumed, RunResumed{Config: s.state.Run.Config}))
		assert.Equal(t, merge, s.sees(time.Hour, nil))
	})

	t.Run("merged, nothing put away", func(t *testing.T) {
		s := merging(t)
		s.sees(0, nil)
		s.do(0, EventMergeStarted, MergeStarted{Issue: 1, Head: "abc"})
		s.do(0, EventMergeFinished, MergeFinished{Issue: 1, State: MergeDone})

		assert.Equal(t, settle, s.do(time.Hour, EventRunResumed, RunResumed{Config: s.state.Run.Config}))
	})
}

func TestReduce_MergeInvalid(t *testing.T) {
	tests := []struct {
		name    string
		typ     EventType
		payload string
		wantErr string
	}{
		{name: "gate of another issue", typ: EventGateObserved, payload: `{"issue":2,"state":"open"}`, wantErr: "waits for no pull request"},
		{name: "gate without a state", typ: EventGateObserved, payload: `{"issue":1}`, wantErr: `unknown state ""`},
		{name: "merge that the gate did not allow", typ: EventMergeStarted, payload: `{"issue":1,"head":"abc"}`, wantErr: `not to be merged at "abc"`},
		{name: "outcome without a request", typ: EventMergeFinished, payload: `{"issue":1,"state":"merged"}`, wantErr: "is not being merged"},
		{name: "branch of an open pull request", typ: EventBranchDeleted, payload: `{"issue":1}`, wantErr: "not to be deleted"},
		{name: "bad payload", typ: EventGateObserved, payload: `[]`, wantErr: "bad payload"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := Reduce(merging(t).state, Event{Type: tt.typ, Payload: json.RawMessage(tt.payload)})

			require.ErrorIs(t, err, ErrInvalidEvent)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestUnblocks(t *testing.T) {
	closed := blockedBy(5, 1)
	closed.BlockedBy[0].Open = false

	triage := blockedBy(6, 1)
	triage.Labels = []string{"needs-triage"}

	s := queueState(TaskObserved{Number: 1}, blockedBy(2, 1), blockedBy(3, 1, 2), TaskObserved{Number: 4, Body: "Blocked by: #1"},
		closed, triage, TaskObserved{Number: 7})

	assert.Equal(t, []int{2, 4, 5}, Unblocks(&s, 1))
	assert.Empty(t, Unblocks(&s, 7))
}

// A merged pull request that did not close its issue needs the user, and the run does not end before that is known.
func TestAttentionChanges_NotClosed(t *testing.T) {
	s := queueState(TaskObserved{Number: 1}, blockedBy(2, 1))
	w := withPR(1, PullRequestMerged)
	w.MergedAt = finishTime.Add(-closeGrace + time.Second)
	s.Workers = map[int]Worker{1: w}

	opened, _ := AttentionChanges(&s, finishTime)
	assert.Empty(t, opened, "GitHub may yet close it")
	assert.Equal(t, ActivityBlocked, Remaining(&s))

	w.MergedAt = finishTime.Add(-closeGrace)
	s.Workers = map[int]Worker{1: w}

	opened, _ = AttentionChanges(&s, finishTime)
	require.Len(t, opened, 1)
	assert.Equal(t, AttentionOpened{Kind: AttentionNotClosed, Issue: 1, Since: w.MergedAt, Text: "https://x/1"}, opened[0])
	assert.Equal(t, ActivityNone, Remaining(&s), "what it blocks stays blocked")

	s.Attention = []Attention{{AttentionOpened: opened[0], ID: 3}}
	s.Backlog.Observed = false
	opened, resolved := AttentionChanges(&s, finishTime)
	assert.Empty(t, opened)
	assert.Empty(t, resolved, "nobody knows before the backlog is read")

	s.Backlog.Observed, s.Backlog.OpenIssues = true, []int{2}
	_, resolved = AttentionChanges(&s, finishTime)
	assert.Len(t, resolved, 1)
}
