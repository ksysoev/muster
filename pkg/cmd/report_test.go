package cmd

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/ksysoev/muster/pkg/core"
)

func TestReporter(t *testing.T) {
	worker := func(change func(w *core.Worker)) core.State {
		w := core.Worker{Issue: 7, ID: "aaaa0007", Name: "r-7", Worktree: "issue-7"}
		change(&w)

		return core.State{Workers: map[int]core.Worker{7: w}}
	}
	blocked := func(on core.BlockedOn) core.State {
		return worker(func(w *core.Worker) { w.Phase, w.BlockedOn = core.PhaseBlocked, on })
	}
	finished := func(r core.WorkerFinished) core.State {
		return worker(func(w *core.Worker) { w.Phase, w.Result = core.PhaseFinished, &r })
	}

	tests := []struct {
		name  string
		typ   core.EventType
		want  string
		state core.State
	}{
		{name: "nothing to say", typ: core.EventBacklogObserved},
		{
			name: "starting", typ: core.EventWorkerStarting, state: worker(func(w *core.Worker) { w.Phase = core.PhaseStarting }),
			want: "#7 starting, this can take a minute\n",
		},
		{
			name: "started", typ: core.EventWorkerStarted, state: worker(func(w *core.Worker) { w.Phase = core.PhaseStarted }),
			want: "#7 started: session r-7 (aaaa0007) in .claude/worktrees/issue-7, look in with: claude attach aaaa0007\n",
		},
		{
			name: "worktree exists", typ: core.EventWorkerStartFailed,
			state: worker(func(w *core.Worker) {
				w.Phase, w.StartFailure, w.Reason = core.PhaseStartFailed, core.StartFailedWorktreeExists, "worktree /w already exists"
			}),
			want: "#7 not started: worktree /w already exists, left from an earlier run? muster leaves it alone\n",
		},
		{
			name: "refused", typ: core.EventWorkerStartFailed,
			state: worker(func(w *core.Worker) {
				w.Phase, w.StartFailure, w.Reason = core.PhaseStartFailed, core.StartFailedRefused, "nope"
			}),
			want: "#7 not started: nope\n",
		},
		{
			name: "working", typ: core.EventWorkerObserved, state: worker(func(w *core.Worker) { w.Phase = core.PhaseWorking }),
			want: "#7 working\n",
		},
		{
			name: "idle", typ: core.EventWorkerObserved, state: worker(func(w *core.Worker) { w.Phase = core.PhaseIdle }),
			want: "#7 idle with no result yet, it may wait for a background job or for you: claude attach aaaa0007\n",
		},
		{
			name: "permission", typ: core.EventWorkerObserved, state: blocked(core.BlockedOnPermission),
			want: "#7 needs a permission: claude attach aaaa0007\n",
		},
		{
			name: "question", typ: core.EventWorkerObserved, state: blocked(core.BlockedOnQuestion),
			want: "#7 asks a question: claude attach aaaa0007\n",
		},
		{
			name: "dialog", typ: core.EventWorkerObserved, state: blocked(core.BlockedOnDialog),
			want: "#7 waits in a dialog: claude attach aaaa0007\n",
		},
		{
			name: "ended", typ: core.EventWorkerObserved,
			state: worker(func(w *core.Worker) { w.Phase, w.EndState = core.PhaseEnded, core.EndStopped }),
			want:  "#7 ended without a result (stopped): claude attach aaaa0007\n",
		},
		{
			name: "gone", typ: core.EventWorkerObserved,
			state: worker(func(w *core.Worker) { w.Phase, w.EndState = core.PhaseEnded, core.EndGone }),
			want:  "#7 ended without a result (gone)\n",
		},
		{
			name: "pull request", typ: core.EventWorkerFinished,
			state: finished(core.WorkerFinished{Status: core.ResultPROpen, PRURL: "https://x/1", CI: "green"}),
			want:  "#7 → https://x/1 (ci=green)\n",
		},
		{
			name: "pull request, ci not known", typ: core.EventWorkerFinished,
			state: finished(core.WorkerFinished{Status: core.ResultPROpen, PRURL: "https://x/1"}), want: "#7 → https://x/1\n",
		},
		{
			name: "failed, with control characters", typ: core.EventWorkerFinished,
			state: finished(core.WorkerFinished{Status: core.ResultFailed, Reason: "bad\x1b[2J\nthing"}),
			want:  "#7 failed: bad[2J thing — claude attach aaaa0007\n",
		},
		{
			name: "resumed", typ: core.EventRunResumed,
			state: core.State{
				Run: core.Run{StartedAt: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)},
				Workers: map[int]core.Worker{
					9: {Issue: 9, Phase: core.PhaseStarting}, 8: {Issue: 8, ID: "b", Phase: core.PhaseFinished},
					7: {Issue: 7, ID: "a", Name: "r-7", Phase: core.PhaseIdle},
				},
			},
			want: "Resuming the run started at 2026-12-17T10:00:00Z\n#7 already has session r-7 (a), look in with: claude attach a\n" +
				"#7 idle with no result yet, it may wait for a background job or for you: claude attach a\n" +
				"#9 was being started, looking for its session (up to 2 minutes)\n",
		},
		{
			name: "resumed with workers that wait", typ: core.EventRunResumed,
			state: core.State{Workers: map[int]core.Worker{
				7: {Issue: 7, ID: "a", Name: "r-7", Phase: core.PhaseBlocked, BlockedOn: core.BlockedOnPermission},
				8: {Issue: 8, ID: "b", Name: "r-8", Phase: core.PhaseWorking},
			}},
			want: "Resuming the run started at 0001-01-01T00:00:00Z\n" +
				"#7 already has session r-7 (a), look in with: claude attach a\n#7 needs a permission: claude attach a\n" +
				"#8 already has session r-8 (b), look in with: claude attach b\n",
		},
		{
			name: "run finished", typ: core.EventRunFinished, state: core.State{Run: core.Run{FinishReason: core.ReasonDone}},
			want: "Run finished: done\n",
		},
		{
			name: "interrupted", typ: core.EventRunFinished, state: core.State{Run: core.Run{FinishReason: core.ReasonInterrupted}},
			want: "Interrupted. Workers that still run keep going; run the same command again to resume.\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			r := reporter{w: &out}
			r.event(core.Event{Type: tt.typ, Payload: json.RawMessage(`{"issue":7}`)}, &tt.state)

			assert.Equal(t, tt.want, out.String())
		})
	}
}

func TestReporter_NoSession(t *testing.T) {
	var out bytes.Buffer

	r := reporter{w: &out}
	r.event(core.Event{
		Type: core.EventWorkerStartFailed, Payload: json.RawMessage(`{"issue":7,"kind":"no_session","reason":"why"}`),
	}, &core.State{})

	assert.Equal(t, "#7 not started by the earlier run: why\n", out.String())
}
