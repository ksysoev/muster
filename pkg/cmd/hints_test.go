package cmd

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/engine"
	"github.com/ksysoev/muster/pkg/runtime/claude"
)

// worktreeHints are hints whose commands name the worker and the worktree they are given, as those of Kiro CLI do.
type worktreeHints struct{ claude.Hints }

func (worktreeHints) Attach(id, worktree string) string { return "attach " + id + " in " + worktree }
func (worktreeHints) Remove(id, worktree string) string { return "remove " + id + " in " + worktree }

// The commands that worktreeHints give for the worker of the tests below.
const (
	attachHint = "attach aaaa0007 in issue-7"
	removeHint = "remove aaaa0007 in issue-7"
)

// hintedState returns the state of a run with the worker for issue 7, as change leaves it, and a worker for issue 8.
func hintedState(change func(w *core.Worker)) core.State {
	w := core.Worker{Issue: 7, ID: "aaaa0007", Name: "r-7", Worktree: "issue-7"}
	change(&w)

	return core.State{
		Run:     core.Run{Started: true, Config: core.RunConfig{Repo: "o/r"}},
		Workers: map[int]core.Worker{7: w, 8: {Issue: 8, ID: "aaaa0008", Worktree: "issue-8", Phase: core.PhaseWorking}},
	}
}

// Every attention item that names a command for a worker passes the hints the worktree that the log records.
func TestAttentionText_Worktree(t *testing.T) {
	tests := []struct {
		change func(w *core.Worker)
		name   string
		want   string
		kind   core.AttentionKind
	}{
		{name: "permission", kind: core.AttentionPermission, want: attachHint},
		{name: "question", kind: core.AttentionQuestion, want: ", or " + attachHint},
		{
			name: "question whose answer was not delivered", kind: core.AttentionQuestion,
			change: func(w *core.Worker) { w.Answer = &core.Answer{Text: "A"} },
			want:   attachHint + " and paste your answer, or " + removeHint + " to give the worker up",
		},
		{name: "dialog", kind: core.AttentionDialog, want: attachHint},
		{name: "still blocked", kind: core.AttentionStillBlocked, want: attachHint},
		{name: "stalled", kind: core.AttentionStalled, want: attachHint},
		{name: "no result", kind: core.AttentionNoResult, want: attachHint},
		{name: "fix not delivered", kind: core.AttentionFixUndelivered, want: attachHint + " and paste: "},
		{
			name: "gave up", kind: core.AttentionGaveUp, want: "the worker is kept: " + attachHint,
			change: func(w *core.Worker) { w.Fix.GaveUp = core.VerdictClosed },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := hintedState(func(w *core.Worker) {
				if tt.change != nil {
					tt.change(w)
				}
			})
			item := itemOf(tt.kind, "", "")

			assert.Contains(t, attentionText(&item, &s, worktreeHints{}), tt.want)
		})
	}
}

// Every line of a run that names a command for a worker passes the hints the worktree that the log records.
func TestReporter_Worktree(t *testing.T) {
	phase := func(p core.WorkerPhase) func(w *core.Worker) { return func(w *core.Worker) { w.Phase = p } }

	tests := []struct {
		change  func(w *core.Worker)
		name    string
		typ     core.EventType
		payload string
		want    string
	}{
		{
			name: "answer failed", typ: core.EventAnswerFailed, payload: `{"issue":7,"id":"aaaa0007","reason":"why"}`,
			change: phase(core.PhaseBlocked), want: "paste it yourself: " + attachHint + ", or give the worker up: " + removeHint,
		},
		{
			name: "fix failed", typ: core.EventFixFailed, payload: `{"issue":7,"id":"aaaa0007","reason":"why"}`,
			change: phase(core.PhaseStarted), want: "paste it yourself: " + attachHint,
		},
		{
			name: "gave up", typ: core.EventGaveUp, payload: `{"issue":7,"kind":"closed","url":"https://x/1"}`,
			change: func(w *core.Worker) { w.Phase, w.Fix.GaveUp = core.PhaseFinished, core.VerdictClosed },
			want:   "worker aaaa0007 kept: " + attachHint,
		},
		{
			name: "issue gone", typ: core.EventIssueChanged, payload: `{"kind":"gone","issue":7,"worker":"aaaa0007"}`,
			change: phase(core.PhaseWorking), want: "its worker keeps running: " + attachHint,
		},
		{
			name: "resumed", typ: core.EventRunResumed, payload: `{}`, change: phase(core.PhaseWorking),
			want: "#7 already has session r-7 (aaaa0007), look in with: " + attachHint,
		},
		{
			name: "started", typ: core.EventWorkerStarted, payload: `{"issue":7}`, change: phase(core.PhaseStarted),
			want: "look in with: " + attachHint,
		},
		{
			name: "idle", typ: core.EventWorkerObserved, payload: `{"issue":7}`, change: phase(core.PhaseIdle),
			want: "or for you: " + attachHint,
		},
		{
			name: "ended", typ: core.EventWorkerObserved, payload: `{"issue":7}`,
			change: func(w *core.Worker) { w.Phase, w.EndState = core.PhaseEnded, core.EndStopped },
			want:   "ended without a result (stopped): " + attachHint,
		},
		{
			name: "failed", typ: core.EventWorkerFinished, payload: `{"issue":7}`,
			change: func(w *core.Worker) {
				w.Phase, w.Result = core.PhaseFinished, &core.WorkerFinished{Status: core.ResultFailed, Reason: "bad"}
			},
			want: "#7 failed: bad — " + attachHint,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			s := hintedState(tt.change)
			r := reporter{w: &out, hints: worktreeHints{}}
			r.event(core.Event{Type: tt.typ, Payload: json.RawMessage(tt.payload)}, &s)

			assert.Contains(t, out.String(), tt.want+"\n")
		})
	}
}

// The table and the final report pass the hints the worktree that the log records.
func TestStatusTableAndFinalReport_Worktree(t *testing.T) {
	s := hintedState(func(w *core.Worker) { w.Phase, w.EndState = core.PhaseEnded, core.EndStopped })

	var out bytes.Buffer

	table := buildStatusTable(&s, mixNow, worktreeHints{})
	table.render(&out, mixNow)
	assert.Contains(t, out.String(), "ended (stopped) with no result: "+attachHint)

	out.Reset()
	(&finalReport{s: &s, hints: worktreeHints{}, jobNotes: claudeNotes("/c"), now: mixNow}).print(&out)
	assert.Contains(t, out.String(), "#7 ended (stopped) with no result: "+attachHint+"; notes: ")
}

// What "muster answer" prints for an answer that was not delivered passes the hints the worktree that the log records.
func TestAnswerer_printOutcome_Worktree(t *testing.T) {
	var out bytes.Buffer

	s := hintedState(func(*core.Worker) {})
	w := s.Workers[7]
	a := answerer{hints: worktreeHints{}}

	require.Error(t, a.printOutcome(&out, &w, "A", &engine.NotDeliveredError{}))
	assert.Contains(t, out.String(), "\n  "+attachHint+"\n")
	assert.Contains(t, out.String(), "with "+removeHint+".")
}
