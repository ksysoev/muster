package core

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var askedTime = time.Date(2026, 12, 17, 10, 20, 0, 0, time.UTC)

// workerState is a started run of o/r with backlog issues 1 and 2 and a worker for issue 1 in phase.
func workerState(phase WorkerPhase) State {
	s := observedState()
	s.Run = startedState().Run

	w := Worker{Issue: 1, Name: "r-1", Worktree: "issue-1", Phase: phase, RequestedAt: startTime}
	if phase != PhaseStarting {
		w.ID, w.StartedAt = "aaaa0001", startTime
	}

	s.Workers = map[int]Worker{1: w}

	return s
}

func TestReduce_WorkerEvents(t *testing.T) {
	finished := workerState(PhaseWorking)
	finished.Run.Finished = true

	tests := []struct {
		check   func(t *testing.T, s State)
		name    string
		typ     EventType
		payload string
		wantErr string // empty means valid
		in      State
	}{
		{
			name: "resumed before start", typ: EventRunResumed, payload: `{"config":{}}`,
			wantErr: "run_resumed (seq 9): run not started",
		},
		{
			name: "resumed with bad payload", in: startedState(), typ: EventRunResumed, payload: `{"config":1}`,
			wantErr: "bad payload",
		},
		{
			name: "starting", in: startedState(), typ: EventWorkerStarting,
			payload: `{"issue":1,"name":"r-1","worktree":"issue-1"}`,
			check: func(t *testing.T, s State) {
				t.Helper()
				assert.Equal(t, map[int]Worker{1: {
					Issue: 1, Name: "r-1", Worktree: "issue-1", Phase: PhaseStarting, RequestedAt: finishTime,
				}}, s.Workers)
			},
		},
		{
			name: "starting without a run", typ: EventWorkerStarting, payload: `{"issue":1}`, wantErr: "run not active",
		},
		{
			name: "starting in a finished run", in: finished, typ: EventWorkerStarting, payload: `{"issue":2}`,
			wantErr: "run not active",
		},
		{
			name: "starting without an issue", in: startedState(), typ: EventWorkerStarting, payload: `{}`,
			wantErr: "invalid issue number 0",
		},
		{
			name: "starting twice", in: workerState(PhaseFinished), typ: EventWorkerStarting, payload: `{"issue":1}`,
			wantErr: "issue #1 already has a worker",
		},
		{
			name: "starting with bad payload", in: startedState(), typ: EventWorkerStarting, payload: `{"issue":"x"}`,
			wantErr: "bad payload",
		},
		{
			name: "started", in: workerState(PhaseStarting), typ: EventWorkerStarted,
			payload: `{"issue":1,"id":"aaaa0001","session_id":"aaaa0001-0000"}`,
			check: func(t *testing.T, s State) {
				t.Helper()

				w := s.Workers[1]
				assert.Equal(t, PhaseStarted, w.Phase)
				assert.Equal(t, "aaaa0001", w.ID)
				assert.Equal(t, finishTime, w.StartedAt)
			},
		},
		{
			name: "started without an id", in: workerState(PhaseStarting), typ: EventWorkerStarted, payload: `{"issue":1}`,
			wantErr: "empty worker id",
		},
		{
			name: "started but not starting", in: workerState(PhaseWorking), typ: EventWorkerStarted,
			payload: `{"issue":1,"id":"b"}`, wantErr: "no worker is being started for issue #1",
		},
		{
			name: "started with bad payload", in: workerState(PhaseStarting), typ: EventWorkerStarted, payload: `[]`,
			wantErr: "bad payload",
		},
		{
			name: "start failed", in: workerState(PhaseStarting), typ: EventWorkerStartFailed,
			payload: `{"issue":1,"kind":"worktree_exists","reason":"there"}`,
			check: func(t *testing.T, s State) {
				t.Helper()

				w := s.Workers[1]
				assert.Equal(t, PhaseStartFailed, w.Phase)
				assert.Equal(t, StartFailedWorktreeExists, w.StartFailure)
				assert.Equal(t, "there", w.Reason)
				assert.False(t, s.Backlog.Stale)
			},
		},
		{
			name: "start left no session", in: workerState(PhaseStarting), typ: EventWorkerStartFailed,
			payload: `{"issue":1,"kind":"no_session"}`,
			check: func(t *testing.T, s State) {
				t.Helper()
				assert.Empty(t, s.Workers)
				assert.False(t, s.Backlog.Stale)
			},
		},
		{
			name: "no session but not starting", in: workerState(PhaseWorking), typ: EventWorkerStartFailed,
			payload: `{"issue":1,"kind":"no_session"}`, wantErr: "no worker is being started for issue #1",
		},
		{
			name: "start failed with unknown kind", in: workerState(PhaseStarting), typ: EventWorkerStartFailed,
			payload: `{"issue":1,"kind":"mood"}`, wantErr: `unknown kind "mood"`,
		},
		{
			name: "start failed but not starting", in: workerState(PhaseStarted), typ: EventWorkerStartFailed,
			payload: `{"issue":1,"kind":"refused"}`, wantErr: "no worker is being started for issue #1",
		},
		{
			name: "start failed with bad payload", in: workerState(PhaseStarting), typ: EventWorkerStartFailed, payload: `[]`,
			wantErr: "bad payload",
		},
		{
			name: "blocked", in: workerState(PhaseStarted), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"aaaa0001","state":"blocked","blocked_on":"question","asked_at":"2026-12-17T10:20:00Z"}`,
			check: func(t *testing.T, s State) {
				t.Helper()

				w := s.Workers[1]
				assert.Equal(t, PhaseBlocked, w.Phase)
				assert.Equal(t, BlockedOnQuestion, w.BlockedOn)
				assert.Equal(t, askedTime, w.AskedAt)
				assert.False(t, s.Backlog.Stale)
			},
		},
		{
			name: "ended", in: workerState(PhaseBlocked), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"aaaa0001","state":"ended","end_state":"gone"}`,
			check: func(t *testing.T, s State) {
				t.Helper()
				assert.Equal(t, PhaseEnded, s.Workers[1].Phase)
				assert.Equal(t, EndGone, s.Workers[1].EndState)
				assert.True(t, s.Backlog.Stale)
			},
		},
		{
			name: "observed with another id", in: workerState(PhaseWorking), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"other","state":"working"}`, wantErr: `no active worker "other" for issue #1`,
		},
		{
			name: "observed before it has an id", in: workerState(PhaseStarting), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"","state":"working"}`, wantErr: "no active worker",
		},
		{
			name: "observed without a worker", in: startedState(), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"aaaa0001","state":"working"}`, wantErr: "no active worker",
		},
		{
			name: "observed after its end", in: workerState(PhaseEnded), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"aaaa0001","state":"working"}`, wantErr: "no active worker",
		},
		{
			name: "observed in an unknown state", in: workerState(PhaseWorking), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"aaaa0001","state":"asleep"}`, wantErr: `unknown state "asleep"`,
		},
		{
			name: "blocked on nothing", in: workerState(PhaseWorking), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"aaaa0001","state":"blocked"}`, wantErr: `state "blocked" with blocked_on ""`,
		},
		{
			name: "blocked on something unknown", in: workerState(PhaseWorking), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"aaaa0001","state":"blocked","blocked_on":"lunch"}`, wantErr: `unknown blocked_on "lunch"`,
		},
		{
			name: "working but blocked on something", in: workerState(PhaseWorking), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"aaaa0001","state":"working","blocked_on":"dialog"}`,
			wantErr: `state "working" with blocked_on "dialog"`,
		},
		{
			name: "ended without an end state", in: workerState(PhaseWorking), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"aaaa0001","state":"ended"}`, wantErr: `state "ended" with end_state ""`,
		},
		{
			name: "ended in an unknown way", in: workerState(PhaseWorking), typ: EventWorkerObserved,
			payload: `{"issue":1,"id":"aaaa0001","state":"ended","end_state":"eaten"}`, wantErr: `unknown end_state "eaten"`,
		},
		{
			name: "observed with bad payload", in: workerState(PhaseWorking), typ: EventWorkerObserved, payload: `[]`,
			wantErr: "bad payload",
		},
		{
			name: "finished", in: workerState(PhaseBlocked), typ: EventWorkerFinished,
			payload: `{"issue":1,"id":"aaaa0001","status":"pr_open","pr_url":"https://x/1","ci":"green"}`,
			check: func(t *testing.T, s State) {
				t.Helper()

				w := s.Workers[1]
				assert.Equal(t, PhaseFinished, w.Phase)
				assert.Equal(t, &WorkerFinished{
					Issue: 1, ID: "aaaa0001", Status: ResultPROpen, PRURL: "https://x/1", CI: "green",
				}, w.Result)
				assert.True(t, s.Backlog.Stale)
			},
		},
		{
			name: "finished with a PR but no URL", in: workerState(PhaseWorking), typ: EventWorkerFinished,
			payload: `{"issue":1,"id":"aaaa0001","status":"pr_open"}`, wantErr: "no pull request URL",
		},
		{
			name: "finished with an unknown status", in: workerState(PhaseWorking), typ: EventWorkerFinished,
			payload: `{"issue":1,"id":"aaaa0001","status":"great"}`, wantErr: `unknown status "great"`,
		},
		{
			name: "finished twice", in: workerState(PhaseFinished), typ: EventWorkerFinished,
			payload: `{"issue":1,"id":"aaaa0001","status":"stopped"}`, wantErr: "no active worker",
		},
		{
			name: "finished with bad payload", in: workerState(PhaseWorking), typ: EventWorkerFinished, payload: `[]`,
			wantErr: "bad payload",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before, err := json.Marshal(tt.in)
			require.NoError(t, err)

			got, cmds, err := Reduce(tt.in, event(9, tt.typ, finishTime, tt.payload))

			after, merr := json.Marshal(tt.in)
			require.NoError(t, merr)
			assert.JSONEq(t, string(before), string(after), "the input state must not change")

			if tt.wantErr != "" {
				require.ErrorIs(t, err, ErrInvalidEvent)
				require.ErrorContains(t, err, tt.wantErr)
				assert.Equal(t, tt.in, got)
				assert.Empty(t, cmds)

				return
			}

			require.NoError(t, err)
			tt.check(t, got)
		})
	}
}

func TestReduce_RunResumed(t *testing.T) {
	in := workerState(PhaseWorking)
	in.Run.Finished, in.Run.FinishedAt, in.Run.FinishReason = true, finishTime, ReasonInterrupted
	in.Workers[2] = Worker{Issue: 2, Phase: PhaseStartFailed, StartFailure: StartFailedRefused}
	in.Backlog.Pending = pendingOf(in.Backlog.Tasks, 1)

	got, cmds, err := Reduce(in, event(9, EventRunResumed, finishTime, `{"config":{"repo":"o/r","parallel":1}}`))

	require.NoError(t, err)
	assert.Empty(t, cmds)
	assert.Equal(t, State{
		Run:     Run{Started: true, StartedAt: startTime, Config: RunConfig{Repo: "o/r", Parallel: 1}},
		Workers: map[int]Worker{1: in.Workers[1]},
	}, got)
	assert.Len(t, in.Workers, 2, "the input state must not change")
}

// The time in which muster did not run does not count, unless the user was told before.
func TestReduce_RunResumed_Attention(t *testing.T) {
	const id = "aaaa0001"

	in := changeWorker(workerState(PhaseIdle), func(w *Worker) { w.Since = askedTime })
	in = failing(in, CallAgents, askedTime)

	tests := []struct {
		wantSince      time.Time
		name           string
		item           AttentionKind
		wantUnreadable bool
	}{
		{name: "nothing open", wantSince: finishTime},
		{name: "stalled", item: AttentionStalled, wantSince: askedTime},
		{name: "no result", item: AttentionNoResult, wantSince: askedTime},
		{name: "unreadable", item: AttentionUnreadable, wantSince: finishTime, wantUnreadable: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := in

			if tt.item != "" {
				o := AttentionOpened{Kind: tt.item, Since: askedTime}
				if tt.item != AttentionUnreadable {
					o.Issue, o.Worker = 1, id
				}

				s = withItem(s, o)
			}

			got, _, err := Reduce(s, event(9, EventRunResumed, finishTime, `{"config":{"repo":"o/r"}}`))
			require.NoError(t, err)
			assert.Equal(t, tt.wantSince, got.Workers[1].Since)
			_, unreadable := got.Degraded[CallAgents]
			assert.Equal(t, tt.wantUnreadable, unreadable)
		})
	}
}

func TestDecide(t *testing.T) {
	start := func(issue string) string {
		return `{"repo":"o/r","name":"r-` + issue + `","worktree":"issue-` + issue + `","permission_mode":"","issue":` + issue + `}`
	}

	tests := []struct {
		change  func(s *State)
		name    string
		wantID  string // empty means no command
		payload string
	}{
		{name: "first ready issue", change: func(*State) {}, wantID: "start_worker/1", payload: start("1")},
		{name: "no run, as in muster plan", change: func(s *State) { s.Run = Run{} }},
		{name: "run finished", change: func(s *State) { s.Run.Finished = true }},
		{name: "backlog not read", change: func(s *State) { s.Backlog = Backlog{} }},
		{name: "backlog may have changed", change: func(s *State) { s.Backlog.Stale = true }},
		{
			name:   "no slot free",
			change: func(s *State) { s.Workers = map[int]Worker{2: {Issue: 2, Phase: PhaseIdle}} },
		},
		{
			name: "more workers than slots, after a resume with fewer",
			change: func(s *State) {
				s.Workers = map[int]Worker{2: {Issue: 2, Phase: PhaseIdle}, 4: {Issue: 4, Phase: PhaseWorking}}
			},
		},
		{
			name: "a slot free",
			change: func(s *State) {
				s.Run.Config.Parallel = 2
				s.Workers = map[int]Worker{2: {Issue: 2, Phase: PhaseBlocked}}
			},
			wantID: "start_worker/1", payload: start("1"),
		},
		{
			name: "a worker being started takes a slot",
			change: func(s *State) {
				s.Run.Config.Parallel = 2
				s.Workers = map[int]Worker{2: {Issue: 2, Phase: PhaseStarting}, 4: {Issue: 4, Phase: PhaseStarted}}
			},
		},
		{
			name:   "a worker whose pull request waits takes no slot",
			change: func(s *State) { s.Workers = map[int]Worker{2: withPR(2, PullRequestOpen)} },
			wantID: "start_worker/1", payload: start("1"),
		},
		{
			name: "a worker sent back to fix its pull request takes a slot",
			change: func(s *State) {
				w := withPR(2, PullRequestOpen)
				w.Phase = PhaseWorking
				s.Workers = map[int]Worker{2: w}
			},
		},
		{
			name:   "handled issue is not started again",
			change: func(s *State) { s.Workers = map[int]Worker{1: {Issue: 1, Phase: PhaseFinished}} },
			wantID: "start_worker/2", payload: start("2"),
		},
		{
			name: "every issue handled",
			change: func(s *State) {
				s.Workers = map[int]Worker{
					1: {Issue: 1, Phase: PhaseFinished, Result: &WorkerFinished{Status: ResultStopped}},
					2: {Issue: 2, Phase: PhaseEnded, EndState: EndGone},
				}
			},
			wantID: "finish_run", payload: `{"reason":"done"}`,
		},
		{
			name:   "empty queue",
			change: func(s *State) { s.Backlog.Scope = nil },
			wantID: "finish_run", payload: `{"reason":"done"}`,
		},
		{
			name: "only a pull request waits",
			change: func(s *State) {
				s.Workers = map[int]Worker{1: withPR(1, PullRequestOpen), 2: withPR(2, PullRequestMerged)}
			},
		},
		{
			name: "worktree exists",
			change: func(s *State) {
				s.Workers = map[int]Worker{1: {Issue: 1, Phase: PhaseStartFailed, StartFailure: StartFailedWorktreeExists}}
			},
			wantID: "start_worker/2", payload: start("2"),
		},
		{
			name: "worktrees exist for every issue",
			change: func(s *State) {
				s.Workers = map[int]Worker{
					1: {Issue: 1, Phase: PhaseStartFailed, StartFailure: StartFailedWorktreeExists},
					2: {Issue: 2, Phase: PhaseStartFailed, StartFailure: StartFailedWorktreeExists},
				}
			},
			wantID: "finish_run", payload: `{"reason":"nothing ready"}`,
		},
		{
			name: "refused, also before the backlog is read",
			change: func(s *State) {
				s.Backlog = Backlog{}
				s.Workers = map[int]Worker{1: {Issue: 1, Phase: PhaseStartFailed, StartFailure: StartFailedRefused}}
			},
			wantID: "finish_run", payload: `{"reason":"worker not started"}`,
		},
		{
			name: "refused while another worker runs",
			change: func(s *State) {
				s.Run.Config.Parallel = 3
				s.Workers = map[int]Worker{
					1: {Issue: 1, Phase: PhaseStartFailed, StartFailure: StartFailedRefused}, 4: {Issue: 4, Phase: PhaseWorking},
				}
			},
		},
		{
			name: "refused while another worker is put away",
			change: func(s *State) {
				w := withPR(4, PullRequestOpen)
				w.Cleanup = CleanupKeepNotes
				s.Workers = map[int]Worker{1: {Issue: 1, Phase: PhaseStartFailed, StartFailure: StartFailedRefused}, 4: w}
			},
		},
		{
			name: "nothing ready",
			change: func(s *State) {
				s.Workers = map[int]Worker{1: {Issue: 1, Phase: PhaseEnded}}
				s.Backlog.Tasks[2] = TaskObserved{Number: 2, Labels: []string{"needs-triage"}}
			},
			wantID: "finish_run", payload: `{"reason":"nothing ready"}`,
		},
		{
			name: "only an issue of someone else is left",
			change: func(s *State) {
				s.Workers = map[int]Worker{1: {Issue: 1, Phase: PhaseEnded}}
				s.Backlog.Tasks[2] = TaskObserved{Number: 2, Assignees: []string{"you"}}
			},
			wantID: "finish_run", payload: `{"reason":"done"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := observedState()
			s.Run = startedState().Run
			tt.change(&s)

			cmds, err := decide(&s)

			require.NoError(t, err)

			if tt.wantID == "" {
				assert.Empty(t, cmds)

				return
			}

			require.Len(t, cmds, 1)
			assert.Equal(t, tt.wantID, cmds[0].ID)
			assert.JSONEq(t, tt.payload, string(cmds[0].Payload))
		})
	}
}

func TestWorker_Changed(t *testing.T) {
	blocked := Worker{Phase: PhaseBlocked, BlockedOn: BlockedOnQuestion, AskedAt: askedTime}

	tests := []struct {
		name     string
		observed WorkerObserved
		worker   Worker
		want     bool
	}{
		{name: "first observation", worker: Worker{Phase: PhaseStarted}, observed: WorkerObserved{State: WorkerWorking}, want: true},
		{name: "still working", worker: Worker{Phase: PhaseWorking}, observed: WorkerObserved{State: WorkerWorking}},
		{name: "idle", worker: Worker{Phase: PhaseWorking}, observed: WorkerObserved{State: WorkerIdle}, want: true},
		{
			name: "same question", worker: blocked,
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnQuestion, AskedAt: askedTime},
		},
		{
			name: "time not known", worker: blocked,
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnQuestion},
		},
		{
			name: "new question", worker: blocked, want: true,
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnQuestion, AskedAt: finishTime},
		},
		{
			name: "same question, its time known at last", worker: Worker{Phase: PhaseBlocked, BlockedOn: BlockedOnQuestion, Ask: "A?"},
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnQuestion, AskedAt: askedTime, Ask: "A?"},
		},
		{
			name: "same question asked again", want: true,
			worker:   Worker{Phase: PhaseBlocked, BlockedOn: BlockedOnQuestion, AskedAt: askedTime, Ask: "A?"},
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnQuestion, AskedAt: finishTime, Ask: "A?"},
		},
		{
			name:     "same prompt while the session goes on writing",
			worker:   Worker{Phase: PhaseBlocked, BlockedOn: BlockedOnPermission, AskedAt: askedTime, Ask: "approve Bash: ls"},
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnPermission, AskedAt: finishTime, Ask: "approve Bash: ls"},
		},
		{
			name:     "same dialog while the session goes on writing",
			worker:   Worker{Phase: PhaseBlocked, BlockedOn: BlockedOnDialog, AskedAt: askedTime, Ask: "A?"},
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnDialog, AskedAt: finishTime, Ask: "A?"},
		},
		{
			name: "prompt of unknown content at another time", want: true,
			worker:   Worker{Phase: PhaseBlocked, BlockedOn: BlockedOnPermission, AskedAt: askedTime, Ask: "approve Bash: ls"},
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnPermission, AskedAt: finishTime},
		},
		{
			name: "another prompt of a subagent at the same time", want: true,
			worker:   Worker{Phase: PhaseBlocked, BlockedOn: BlockedOnPermission, AskedAt: askedTime, Ask: "approve Bash: ls"},
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnPermission, AskedAt: askedTime, Ask: "approve Bash: rm x"},
		},
		{
			name:     "same prompt, its content not known",
			worker:   Worker{Phase: PhaseBlocked, BlockedOn: BlockedOnPermission, AskedAt: askedTime, Ask: "approve Bash: ls"},
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnPermission, AskedAt: askedTime},
		},
		{
			name:     "same prompt, another reason",
			worker:   Worker{Phase: PhaseBlocked, BlockedOn: BlockedOnPermission, AskedAt: askedTime, Ask: "approve Bash: ls", Why: "a"},
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnPermission, AskedAt: askedTime, Ask: "approve Bash: ls", Why: "b"},
		},
		{
			name: "permission after question", worker: blocked, want: true,
			observed: WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnPermission, AskedAt: askedTime},
		},
		{name: "ended", worker: blocked, observed: WorkerObserved{State: WorkerEnded, EndState: EndGone}, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.worker.Changed(&tt.observed))
		})
	}
}

func TestWorker_Progressed(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	w := Worker{Phase: PhaseWorking, Step: "planning", ActiveAt: at}

	tests := []struct {
		name     string
		observed WorkerObserved
		want     bool
	}{
		{name: "nothing known", observed: WorkerObserved{State: WorkerWorking}},
		{name: "same step, same time", observed: WorkerObserved{State: WorkerWorking, Step: "planning", ActiveAt: at}},
		{name: "a little later", observed: WorkerObserved{State: WorkerWorking, Step: "planning", ActiveAt: at.Add(ProgressEvery - time.Second)}},
		{name: "much later", observed: WorkerObserved{State: WorkerWorking, Step: "planning", ActiveAt: at.Add(ProgressEvery)}, want: true},
		{name: "another step", observed: WorkerObserved{State: WorkerWorking, Step: "implementing", ActiveAt: at}, want: true},
		{name: "an end says nothing of progress", observed: WorkerObserved{State: WorkerEnded, Step: "implementing"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, w.Progressed(&tt.observed))
		})
	}
}

func TestWorker_Progressed_UnknownStep(t *testing.T) {
	w := Worker{Phase: PhaseWorking, Step: "planning"}

	assert.False(t, w.Progressed(&WorkerObserved{State: WorkerWorking, ActiveAt: w.ActiveAt}), "an unreadable step is no news")

	w.setProgress(&WorkerObserved{})
	assert.Equal(t, "planning", w.Step)
}
