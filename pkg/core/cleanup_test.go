package core

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cleaningState is a started run without merging whose worker for issue 1 has an open pull request and is in phase of
// its cleanup.
func cleaningState(phase CleanupPhase) State {
	s := workerState(PhaseFinished)
	s.Run.Config.NoMerge = true
	s.Backlog.Stale = true

	w := s.Workers[1]
	w.Result = &WorkerFinished{Issue: 1, ID: w.ID, Status: ResultPROpen, PRURL: "https://x/1"}
	w.Cleanup = phase
	s.Workers[1] = w

	return s
}

func TestReduce_Cleanup(t *testing.T) {
	const (
		check  = `check_pull_request/1 {"repo":"o/r","url":"https://x/1","issue":1}`
		keep   = `keep_notes/1 {"requested_at":"2026-12-17T10:00:00Z","id":"aaaa0001","issue":1}`
		remove = `remove_worker/1 {"id":"aaaa0001","worktree":"issue-1","issue":1}`
	)

	working := workerState(PhaseWorking)
	working.Run.Config.NoMerge = true

	merging := workerState(PhaseWorking)

	// retried is a cleanup that failed because the pull request could not be read.
	retried := cleaningState(CleanupFailed)
	w := retried.Workers[1]
	w.PullRequest = PullRequestUnknown
	retried.Workers[1] = w

	tests := []struct {
		name    string
		typ     EventType
		payload string
		want    CleanupPhase
		wantCmd string
		wantErr string // empty means valid
		in      State
	}{
		{
			name: "pull request reported", in: working, typ: EventWorkerFinished,
			payload: `{"issue":1,"id":"aaaa0001","status":"pr_open","pr_url":"https://x/1"}`, want: CleanupCheckPR, wantCmd: check,
		},
		{
			name: "pull request reported in a run that merges", in: merging, typ: EventWorkerFinished,
			payload: `{"issue":1,"id":"aaaa0001","status":"pr_open","pr_url":"https://x/1"}`,
		},
		{
			name: "stopped", in: working, typ: EventWorkerFinished,
			payload: `{"issue":1,"id":"aaaa0001","status":"stopped","reason":"x"}`,
		},
		{
			name: "open", in: cleaningState(CleanupCheckPR), typ: EventPullRequestObserved,
			payload: `{"issue":1,"state":"open"}`, want: CleanupKeepNotes, wantCmd: keep,
		},
		{
			name: "closed", in: cleaningState(CleanupCheckPR), typ: EventPullRequestObserved,
			payload: `{"issue":1,"state":"closed"}`, want: CleanupSkipped,
		},
		{
			name: "merged", in: cleaningState(CleanupCheckPR), typ: EventPullRequestObserved,
			payload: `{"issue":1,"state":"merged"}`, want: CleanupSkipped,
		},
		{
			name: "unknown", in: cleaningState(CleanupCheckPR), typ: EventPullRequestObserved,
			payload: `{"issue":1,"state":"unknown","reason":"x"}`, want: CleanupFailed,
		},
		{
			name: "open after it could not be read", in: retried, typ: EventPullRequestObserved,
			payload: `{"issue":1,"state":"open"}`, want: CleanupKeepNotes, wantCmd: keep,
		},
		{
			name: "open after another step failed", in: cleaningState(CleanupFailed), typ: EventPullRequestObserved,
			payload: `{"issue":1,"state":"open"}`, want: CleanupFailed,
		},
		{
			name: "merged after the cleanup", in: cleaningState(CleanupDone), typ: EventPullRequestObserved,
			payload: `{"issue":1,"state":"merged"}`, want: CleanupDone,
		},
		{
			name: "merged after the cleanup failed", in: cleaningState(CleanupFailed), typ: EventPullRequestObserved,
			payload: `{"issue":1,"state":"merged"}`, want: CleanupKeepNotes, wantCmd: keep,
		},
		{
			name: "closed after the cleanup failed", in: cleaningState(CleanupFailed), typ: EventPullRequestObserved,
			payload: `{"issue":1,"state":"closed"}`, want: CleanupSkipped,
		},
		{
			name: "no such pull request", in: cleaningState(CleanupCheckPR), typ: EventPullRequestObserved,
			payload: `{"issue":1,"state":"none"}`, want: CleanupSkipped,
		},
		{
			name: "copied", in: cleaningState(CleanupKeepNotes), typ: EventNotesKept,
			payload: `{"issue":1,"id":"aaaa0001","outcome":"copied"}`, want: CleanupRemove, wantCmd: remove,
		},
		{
			name: "kept", in: cleaningState(CleanupKeepNotes), typ: EventNotesKept,
			payload: `{"issue":1,"id":"aaaa0001","outcome":"kept"}`, want: CleanupRemove, wantCmd: remove,
		},
		{
			name: "no notes", in: cleaningState(CleanupKeepNotes), typ: EventNotesKept,
			payload: `{"issue":1,"id":"aaaa0001","outcome":"none"}`, want: CleanupRemove, wantCmd: remove,
		},
		{
			name: "notes not kept", in: cleaningState(CleanupKeepNotes), typ: EventNotesKept,
			payload: `{"issue":1,"id":"aaaa0001","outcome":"failed"}`, want: CleanupFailed,
		},
		{
			name: "removed", in: cleaningState(CleanupRemove), typ: EventWorkerRemoved,
			payload: `{"issue":1,"id":"aaaa0001"}`, want: CleanupDone,
		},
		{
			name: "not removed", in: cleaningState(CleanupRemove), typ: EventWorkerRemoveFailed,
			payload: `{"issue":1,"id":"aaaa0001","reason":"x"}`, want: CleanupFailed,
		},
		{
			name: "pull request in an unknown state", in: cleaningState(CleanupCheckPR), typ: EventPullRequestObserved,
			payload: `{"issue":1,"state":"odd"}`, wantErr: `unknown state "odd"`,
		},
		{
			name: "pull request of another issue", in: cleaningState(CleanupCheckPR), typ: EventPullRequestObserved,
			payload: `{"issue":2,"state":"open"}`, wantErr: "the worker of issue #2 waits for no pull request",
		},
		{
			name: "pull request with bad payload", in: cleaningState(CleanupCheckPR), typ: EventPullRequestObserved,
			payload: `[]`, wantErr: "bad payload",
		},
		{
			name: "notes too early", in: cleaningState(CleanupCheckPR), typ: EventNotesKept,
			payload: `{"issue":1,"id":"aaaa0001","outcome":"kept"}`, wantErr: `not in phase "keep_notes"`,
		},
		{
			name: "notes of another worker", in: cleaningState(CleanupKeepNotes), typ: EventNotesKept,
			payload: `{"issue":1,"id":"other","outcome":"kept"}`, wantErr: `the worker of issue #1 is not "other"`,
		},
		{
			name: "unknown outcome", in: cleaningState(CleanupKeepNotes), typ: EventNotesKept,
			payload: `{"issue":1,"id":"aaaa0001","outcome":"odd"}`, wantErr: `unknown outcome "odd"`,
		},
		{
			name: "notes with bad payload", in: cleaningState(CleanupKeepNotes), typ: EventNotesKept, payload: `[]`,
			wantErr: "bad payload",
		},
		{
			name: "removed before the notes are kept", in: cleaningState(CleanupKeepNotes), typ: EventWorkerRemoved,
			payload: `{"issue":1,"id":"aaaa0001"}`, wantErr: `not in phase "remove"`,
		},
		{
			name: "another worker removed", in: cleaningState(CleanupRemove), typ: EventWorkerRemoved,
			payload: `{"issue":1,"id":"other"}`, wantErr: `the worker of issue #1 is not "other"`,
		},
		{
			name: "removed with bad payload", in: cleaningState(CleanupRemove), typ: EventWorkerRemoveFailed, payload: `[]`,
			wantErr: "bad payload",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := tt.in.Workers[1]

			got, cmds, err := Reduce(tt.in, event(9, tt.typ, finishTime, tt.payload))

			assert.Equal(t, before, tt.in.Workers[1], "the input state must not change")

			if tt.wantErr != "" {
				require.ErrorIs(t, err, ErrInvalidEvent)
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Workers[1].Cleanup)

			if tt.wantCmd == "" {
				assert.Empty(t, cmds)

				return
			}

			require.Len(t, cmds, 1)
			assert.Equal(t, tt.wantCmd, cmds[0].ID+" "+string(cmds[0].Payload))
		})
	}
}

// A resumed run starts every cleanup again that did not come to its end, also of workers that finished before muster
// cleaned up.
func TestReduce_CleanupResumed(t *testing.T) {
	for phase, again := range map[CleanupPhase]bool{
		"": true, CleanupCheckPR: true, CleanupKeepNotes: true, CleanupRemove: true, CleanupFailed: true,
		CleanupDone: false, CleanupSkipped: false,
	} {
		t.Run("from phase "+string(phase), func(t *testing.T) {
			in := cleaningState(phase)

			got, cmds, err := Reduce(in, event(9, EventRunResumed, finishTime, `{"config":{"no_merge":true}}`))

			require.NoError(t, err)
			assert.Equal(t, phase, in.Workers[1].Cleanup, "the input state must not change")

			if !again {
				assert.Empty(t, cmds)
				assert.Equal(t, phase, got.Workers[1].Cleanup)

				return
			}

			require.Len(t, cmds, 1)
			assert.Equal(t, "check_pull_request/1", cmds[0].ID)
			assert.Equal(t, CleanupCheckPR, got.Workers[1].Cleanup)

			got, cmds, err = Reduce(in, event(9, EventRunResumed, finishTime, `{"config":{}}`))

			require.NoError(t, err)
			assert.Empty(t, cmds, "a run that merges needs its workers")
			assert.Empty(t, got.Workers[1].Cleanup)
		})
	}
}

// A cleanup that failed goes on when the pull request was merged while muster was not running.
func TestReduce_CleanupMergedWhileAway(t *testing.T) {
	in := cleaningState(CleanupFailed)
	w := in.Workers[1]
	w.PullRequest = PullRequestOpen
	in.Workers[1] = w

	s, cmds, err := Reduce(in, event(9, EventRunResumed, finishTime, `{"config":{"no_merge":true}}`))
	require.NoError(t, err)
	require.Len(t, cmds, 1)
	assert.Equal(t, "check_pull_request/1", cmds[0].ID)

	_, cmds, err = Reduce(s, event(10, EventPullRequestObserved, finishTime, `{"issue":1,"state":"merged"}`))
	require.NoError(t, err)
	require.Len(t, cmds, 1)
	assert.Equal(t, "keep_notes/1", cmds[0].ID)
}

// A cleanup that failed again after the merge goes on from the notes, as the state of the pull request is final.
func TestReduce_CleanupResumedAfterMerge(t *testing.T) {
	in := cleaningState(CleanupFailed)
	w := in.Workers[1]
	w.PullRequest, w.MergedAt = PullRequestMerged, startTime
	in.Workers[1] = w

	got, cmds, err := Reduce(in, event(9, EventRunResumed, finishTime, `{"config":{"no_merge":true}}`))

	require.NoError(t, err)
	require.Len(t, cmds, 1)
	assert.Equal(t, "keep_notes/1", cmds[0].ID)
	assert.Equal(t, CleanupKeepNotes, got.Workers[1].Cleanup)
}

// Each step is asked for once: an event of one worker never repeats the step of another.
func TestReduce_CleanupOfSeveral(t *testing.T) {
	s := cleaningState(CleanupCheckPR)
	two := s.Workers[1]
	two.Issue, two.ID = 2, "aaaa0002"
	s.Workers[2] = two
	s.Workers[3] = Worker{Issue: 3, ID: "aaaa0003", Phase: PhaseWorking}

	s, cmds, err := Reduce(s, event(9, EventPullRequestObserved, finishTime, `{"issue":1,"state":"closed"}`))
	require.NoError(t, err)
	assert.Empty(t, cmds, "issue 2 is still cleaned up")

	s, cmds, err = Reduce(s, event(10, EventWorkerObserved, finishTime, `{"issue":3,"id":"aaaa0003","state":"idle"}`))
	require.NoError(t, err)
	assert.Empty(t, cmds)

	_, cmds, err = Reduce(s, event(11, EventPullRequestObserved, finishTime, `{"issue":2,"state":"open"}`))
	require.NoError(t, err)
	require.Len(t, cmds, 1)
	assert.Equal(t, "keep_notes/2", cmds[0].ID)
}
