package cmd

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/claude"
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
			name: "permission, which is an item of its own", typ: core.EventWorkerObserved, state: blocked(core.BlockedOnPermission),
		},
		{
			name: "question", typ: core.EventWorkerObserved, state: blocked(core.BlockedOnQuestion),
		},
		{
			name: "dialog", typ: core.EventWorkerObserved, state: blocked(core.BlockedOnDialog),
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
				"#7 already has session r-7 (a), look in with: claude attach a\n" +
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

			r := reporter{w: &out, hints: claude.Hints{}}
			r.event(core.Event{Type: tt.typ, Payload: json.RawMessage(`{"issue":7}`)}, &tt.state)

			assert.Equal(t, tt.want, out.String())
		})
	}
}

func TestReporter_NoSession(t *testing.T) {
	var out bytes.Buffer

	r := reporter{w: &out, hints: claude.Hints{}}
	r.event(core.Event{
		Type: core.EventWorkerStartFailed, Payload: json.RawMessage(`{"issue":7,"kind":"no_session","reason":"why"}`),
	}, &core.State{})

	assert.Equal(t, "#7 not started by the earlier run: why\n", out.String())
}

func TestReporter_Cleanup(t *testing.T) {
	tests := []struct {
		name     string
		typ      core.EventType
		payload  string
		want     string
		cleanup  core.CleanupPhase
		headRead bool
	}{
		{name: "pull request open", typ: core.EventPullRequestObserved, payload: `{"issue":7,"state":"open"}`},
		{
			name: "merged head read", typ: core.EventPullRequestObserved, payload: `{"issue":7,"state":"merged","head":"abc"}`,
			cleanup: core.CleanupRemove, headRead: true,
		},
		{
			name: "merged head not read", typ: core.EventPullRequestObserved,
			payload: `{"issue":7,"state":"merged","reason":"no network"}`, cleanup: core.CleanupRemove, headRead: true,
			want: "#7: head of the merged pull request not read (no network)\n",
		},
		{
			name: "pull request merged", typ: core.EventPullRequestObserved, payload: `{"issue":7,"state":"merged"}`,
			want: "#7: pull request is merged, worker aaaa0007 left in place\n", cleanup: core.CleanupSkipped,
		},
		{
			name: "pull request merged, so the cleanup is tried again", typ: core.EventPullRequestObserved,
			payload: `{"issue":7,"state":"merged"}`, want: "#7: pull request is merged\n", cleanup: core.CleanupKeepNotes,
		},
		{
			name: "no pull request", typ: core.EventPullRequestObserved,
			payload: `{"issue":7,"state":"none","reason":"no such pull request: \"https://x\""}`,
			want:    "#7: no such pull request: \"https://x\", worker aaaa0007 left in place\n",
		},
		{
			name: "pull request closed after the cleanup", typ: core.EventPullRequestObserved,
			payload: `{"issue":7,"state":"closed"}`, want: "#7: pull request is closed\n", cleanup: core.CleanupDone,
		},
		{
			name: "pull request unknown", typ: core.EventPullRequestObserved,
			payload: `{"issue":7,"state":"unknown","reason":"no network"}`,
			want:    "#7: pull request not checked (no network), worker aaaa0007 left in place\n",
		},
		{
			name: "notes copied", typ: core.EventNotesKept,
			payload: `{"issue":7,"id":"aaaa0007","outcome":"copied","dir":"/git/7","from":"/job"}`, want: "#7: notes kept in /git/7\n",
		},
		{
			name: "notes there already", typ: core.EventNotesKept,
			payload: `{"issue":7,"id":"aaaa0007","outcome":"kept","dir":"/git/7"}`, want: "#7: notes kept in /git/7\n",
		},
		{
			name: "no notes", typ: core.EventNotesKept, payload: `{"issue":7,"id":"aaaa0007","outcome":"none"}`,
			want: "#7: the worker left no notes\n",
		},
		{
			name: "notes not kept", typ: core.EventNotesKept,
			payload: `{"issue":7,"id":"aaaa0007","outcome":"failed","reason":"disk full"}`,
			want:    "#7: notes not kept (disk full), worker aaaa0007 left in place\n",
		},
		{
			name: "removed", typ: core.EventWorkerRemoved, payload: `{"issue":7,"id":"aaaa0007"}`,
			want: "#7: worker aaaa0007 removed\n",
		},
		{
			name: "not removed", typ: core.EventWorkerRemoveFailed, payload: `{"issue":7,"id":"aaaa0007","reason":"unpushed"}`,
			want: "#7: worker aaaa0007 not removed (unpushed)\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			r := reporter{w: &out, hints: claude.Hints{}}
			r.event(core.Event{Type: tt.typ, Payload: json.RawMessage(tt.payload)},
				&core.State{Workers: map[int]core.Worker{
					7: {Issue: 7, ID: "aaaa0007", Cleanup: tt.cleanup, HeadRead: tt.headRead},
				}})

			assert.Equal(t, tt.want, out.String())
		})
	}
}

func TestReporter_Merge(t *testing.T) {
	const left = " — muster leaves that to you and merges it once it passes\n"

	gate := func(kind core.VerdictKind, wait core.Wait, detail string) core.Worker {
		return core.Worker{Gate: core.Verdict{Kind: kind, Wait: wait, Detail: detail}}
	}
	queued := func(w core.Worker, state core.MergeState) core.Worker {
		w.Merge.State = state

		return w
	}
	passed := gate(core.VerdictPass, "", "abc")
	wanted := passed
	wanted.Merge.Wanted = true
	fixed := func(w core.Worker, giveUp bool) core.Worker {
		w.Fix.Wanted, w.Fix.GiveUp = !giveUp, giveUp

		return w
	}

	tests := []struct {
		name    string
		typ     core.EventType
		payload string
		want    string
		worker  core.Worker
	}{
		{name: "checks", worker: gate(core.VerdictPending, core.WaitChecks, "a,b"), want: "#7: pull request waits for its checks: a, b\n"},
		{name: "first check", worker: gate(core.VerdictPending, core.WaitChecks, ""), want: "#7: pull request waits for its checks\n"},
		{name: "review", worker: gate(core.VerdictPending, core.WaitReview, ""), want: "#7: pull request waits for a review\n"},
		{
			name: "blocked", worker: gate(core.VerdictPending, core.WaitBlocked, ""),
			want: "#7: pull request is blocked by a rule of the repository\n",
		},
		{name: "mergeable", worker: gate(core.VerdictPending, core.WaitMergeable, "")},
		{name: "queued", worker: queued(gate(core.VerdictPending, core.WaitChecks, "a"), core.MergeQueued)},
		{name: "red", worker: gate(core.VerdictRed, "", "a,b"), want: "#7: pull request failed its checks: a, b" + left},
		{
			name: "red in the queue", worker: queued(gate(core.VerdictRed, "", "a"), core.MergeQueued),
			want: "#7: pull request failed its checks: a\n",
		},
		{name: "conflict", worker: gate(core.VerdictConflict, "", "main"), want: "#7: pull request has conflicts with main" + left},
		{
			name: "behind", worker: gate(core.VerdictBehind, "", "main"),
			want: "#7: pull request is behind main and must be brought up to date" + left,
		},
		{name: "changes", worker: gate(core.VerdictChangesRequested, "", ""), want: "#7: pull request has changes requested" + left},
		{
			name: "red, sent back", worker: fixed(gate(core.VerdictRed, "", "a"), false),
			want: "#7: pull request failed its checks: a — muster sends it back to its worker\n",
		},
		{
			name: "behind, sent back", worker: fixed(gate(core.VerdictBehind, "", "main"), false),
			want: "#7: pull request is behind main and must be brought up to date — muster sends it back to its worker\n",
		},
		{
			name: "red, given up", worker: fixed(gate(core.VerdictRed, "", "a"), true),
			want: "#7: pull request failed its checks: a — muster gives up on it\n",
		},
		{
			name: "draft", worker: gate(core.VerdictDraft, "", ""),
			want: "#7: pull request is a draft, it is merged once it is ready for review and passes\n",
		},
		{name: "closed", worker: gate(core.VerdictClosed, "", ""), want: "#7: pull request is closed, worker aaaa0007 left in place\n"},
		{
			name: "unknown", worker: gate(core.VerdictUnknown, "", "no network, try it"),
			want: "#7: pull request not checked (no network, try it), trying again\n",
		},
		{
			name: "not the worker's", worker: core.Worker{
				Gate: core.Verdict{Kind: core.VerdictUnknown, Detail: "someone else opened it"}, PullRequest: core.PullRequestNone,
				Result: &core.WorkerFinished{PRURL: "https://x/1"},
			},
			want: "#7: https://x/1 is not the worker's pull request (someone else opened it), muster leaves it to you, worker aaaa0007 left in place\n",
		},
		{
			name: "not the worker's, which was put away before", worker: core.Worker{
				Gate: core.Verdict{Kind: core.VerdictUnknown, Detail: "it is older than the worker"}, PullRequest: core.PullRequestNone,
				Cleanup: core.CleanupDone, Result: &core.WorkerFinished{PRURL: "https://x/1"},
			},
			want: "#7: https://x/1 is not the worker's pull request (it is older than the worker), muster leaves it to you\n",
		},
		{name: "passed", worker: wanted},
		{name: "passed with auto-merge", worker: passed, want: "#7: pull request passed, GitHub merges it by itself\n"},
		{name: "merged by the user", worker: core.Worker{PullRequest: core.PullRequestMerged}, want: "#7 merged → unblocks #8, #9\n"},
		{name: "merging", typ: core.EventMergeStarted, worker: passed, want: "#7: pull request passed, merging it\n"},
		{
			name: "merge queued", typ: core.EventMergeFinished, payload: `{"issue":7,"state":"queued"}`,
			want: "#7: merge queued, GitHub merges the pull request when it is its turn\n",
		},
		{
			name: "merge failed", typ: core.EventMergeFinished, payload: `{"issue":7,"state":"failed","reason":"refused"}`,
			want: "#7: merge failed (refused), trying again in 10 minutes if the pull request still passes\n",
		},
		{
			name: "branch left", typ: core.EventBranchDeleteFailed, payload: `{"issue":7,"reason":"protected"}`,
			worker: core.Worker{PullRequest: core.PullRequestMerged}, want: "#7: branch not deleted on GitHub (protected)\n",
		},
	}

	blocker := []core.IssueRef{{Repo: "o/r", Number: 7, Open: true}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			e := core.Event{Type: tt.typ, Payload: json.RawMessage(tt.payload)}
			if tt.typ == "" {
				e.Type = core.EventGateObserved
			}

			if tt.payload == "" {
				e.Payload = json.RawMessage(`{"issue":7}`)
			}

			tt.worker.Issue, tt.worker.ID = 7, "aaaa0007"

			r := reporter{w: &out, hints: claude.Hints{}}
			s := core.State{
				Workers: map[int]core.Worker{7: tt.worker},
				Backlog: core.Backlog{Repo: "o/r", Scope: []int{7, 8, 9}, Tasks: map[int]core.TaskObserved{
					7: {Number: 7}, 8: {Number: 8, BlockedBy: blocker}, 9: {Number: 9, BlockedBy: blocker},
				}},
			}

			r.event(e, &s)
			assert.Equal(t, tt.want, out.String())

			if e.Type == core.EventGateObserved && tt.worker.PullRequest == "" {
				r.event(e, &s)
				assert.Equal(t, tt.want, out.String(), "said once")
			}
		})
	}
}

func TestReporter_Fix(t *testing.T) {
	sent := core.Worker{Phase: core.PhaseStarted, Fix: core.Fix{
		Kind: core.VerdictRed, Detail: "a", Attempt: 1, URL: "https://x/1", File: "/n/merge-fix-1.md",
	}}
	behind := core.Worker{Phase: core.PhaseStarted, Fix: core.Fix{Kind: core.VerdictBehind, Detail: "main", URL: "https://x/1"}}
	notPrepared := core.Worker{Phase: core.PhaseFinished, Fix: core.Fix{Failure: "no job directory"}}
	gaveUp := core.Worker{Phase: core.PhaseFinished, Fix: core.Fix{GaveUp: core.VerdictRed, GaveUpDetail: "a,b"}}
	closed := core.Worker{Phase: core.PhaseFinished, Fix: core.Fix{GaveUp: core.VerdictClosed}}
	gone := core.Worker{Phase: core.PhaseFinished, Fix: core.Fix{Gone: true, GiveUp: true}}
	stopped := core.Worker{Phase: core.PhaseFinished, Fix: core.Fix{GaveUp: core.GaveUpStopped, URL: "https://x/1"}}
	failed := core.Worker{Phase: core.PhaseFinished, Fix: core.Fix{GaveUp: core.GaveUpFailed, URL: "https://x/1"}}
	ended := core.Worker{Phase: core.PhaseEnded, Worktree: "issue-7", Fix: core.Fix{GaveUp: core.GaveUpEnded, URL: "https://x/1"}}

	tests := []struct {
		name    string
		typ     core.EventType
		payload string
		want    string
		worker  core.Worker
	}{
		{
			name: "sent back", typ: core.EventFixStarted, worker: sent,
			want: "#7: pull request sent back to worker aaaa0007: red, attempt 1/2 (https://x/1)\n",
		},
		{
			name: "behind", typ: core.EventFixStarted, worker: behind,
			want: "#7: pull request is behind main, sent back to worker aaaa0007 to bring it up to date, no attempt used (https://x/1)\n",
		},
		{name: "delivered", typ: core.EventFixDelivered, worker: sent, want: "#7: worker aaaa0007 got the fix, details in /n/merge-fix-1.md\n"},
		{
			name: "not delivered", typ: core.EventFixFailed, worker: sent, payload: `{"issue":7,"id":"aaaa0007","reason":"not woken"}`,
			want: "#7: the fix may not have reached worker aaaa0007 (not woken), paste it yourself: claude attach aaaa0007\n",
		},
		{
			name: "not prepared", typ: core.EventFixFailed, worker: notPrepared,
			payload: `{"issue":7,"id":"aaaa0007","reason":"no job directory","not_sent":true}`,
			want:    "#7: the fix could not be prepared (no job directory), nothing was sent to worker aaaa0007\n",
		},
		{
			name: "not prepared, worker gone", typ: core.EventFixFailed, worker: gone,
			payload: `{"issue":7,"id":"aaaa0007","reason":"not listed","not_sent":true,"gone":true}`,
			want:    "#7: the fix could not be prepared (not listed), nothing was sent to worker aaaa0007\n",
		},
		{
			name: "gave up", typ: core.EventGaveUp, worker: gaveUp, payload: `{"issue":7,"kind":"red","url":"https://x/1"}`,
			want: "#7: gave up on https://x/1 (red a, b after 2 fixes), worker aaaa0007 kept: claude attach aaaa0007\n",
		},
		{
			name: "closed", typ: core.EventGaveUp, worker: closed, payload: `{"issue":7,"kind":"closed","url":"https://x/1"}`,
			want: "#7: gave up on https://x/1 (closed without merging), worker aaaa0007 kept: claude attach aaaa0007\n",
		},
		{
			name: "ended", typ: core.EventGaveUp, worker: ended, payload: `{"issue":7,"kind":"ended","url":"https://x/1"}`,
			want: "#7: gave up on https://x/1 (its worker ended before it fixed it), worktree kept: .claude/worktrees/issue-7\n",
		},
		{
			name: "stopped", typ: core.EventGaveUp, worker: stopped, payload: `{"issue":7,"kind":"stopped","url":"https://x/1"}`,
			want: "#7: gave up on https://x/1 (its worker stopped instead of fixing it), worker aaaa0007 kept: claude attach aaaa0007\n",
		},
		{
			name: "failed", typ: core.EventGaveUp, worker: failed, payload: `{"issue":7,"kind":"failed","url":"https://x/1"}`,
			want: "#7: gave up on https://x/1 (its worker failed to fix it), worker aaaa0007 kept: claude attach aaaa0007\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			payload := tt.payload
			if payload == "" {
				payload = `{"issue":7,"id":"aaaa0007"}`
			}

			tt.worker.Issue, tt.worker.ID = 7, "aaaa0007"
			s := core.State{Workers: map[int]core.Worker{7: tt.worker}}

			r := reporter{w: &out, hints: claude.Hints{}}
			r.event(core.Event{Type: tt.typ, Payload: json.RawMessage(payload)}, &s)
			assert.Equal(t, tt.want, out.String())
		})
	}
}

// What the run waits for is said once, and again when it changes.
func TestReporter_Waiting(t *testing.T) {
	var out bytes.Buffer

	r := reporter{w: &out, hints: claude.Hints{}}
	observed := core.Event{Type: core.EventBacklogObserved, Payload: json.RawMessage(`{}`)}
	waits := func(issue int) core.Worker {
		return core.Worker{Issue: issue, Phase: core.PhaseFinished, Result: &core.WorkerFinished{
			Status: core.ResultPROpen, PRURL: "https://x/" + issueRef(issue)[1:],
		}}
	}
	s := core.State{Workers: map[int]core.Worker{7: waits(7), 8: waits(8), 9: {Issue: 9, Phase: core.PhaseWorking}}}
	s.Run.Config.NoMerge = true

	r.event(observed, &s)
	assert.Empty(t, out.String(), "a worker is active")

	delete(s.Workers, 9)
	r.event(observed, &s)
	r.event(observed, &s)
	delete(s.Workers, 7)
	r.event(observed, &s)

	assert.Equal(t,
		"Waiting for you to merge or close #7 → https://x/7, #8 → https://x/8 (Ctrl-C ends the wait, the same command resumes it)\n"+
			"Waiting for you to merge or close #8 → https://x/8 (Ctrl-C ends the wait, the same command resumes it)\n", out.String())

	// A run that merges waits for the rest.
	s.Run.Config.NoMerge = false
	dropped := waits(6)
	dropped.Merge.State = core.MergeDropped
	s.Workers[6] = dropped

	out.Reset()
	r.event(observed, &s)
	assert.Equal(t, "Waiting for you to merge or close #6 → https://x/6 and for #8 → https://x/8 to be merged "+
		"(Ctrl-C ends the wait, the same command resumes it)\n", out.String())
}

func TestReporter_Left(t *testing.T) {
	blocker := []core.IssueRef{{Repo: "o/r", Number: 3, Open: true}, {Repo: "o/x", Number: 1, Open: true}}
	s := core.State{
		Run: core.Run{FinishReason: core.ReasonNothingReady},
		Workers: map[int]core.Worker{
			1: {Issue: 1, Phase: core.PhaseStartFailed, Reason: "worktree /w already exists"}, 2: {Issue: 2, Phase: core.PhaseEnded},
		},
		Backlog: core.Backlog{Repo: "o/r", Scope: []int{1, 2, 4, 5, 6}, Tasks: map[int]core.TaskObserved{
			1: {Number: 1}, 2: {Number: 2}, 4: {Number: 4, BlockedBy: blocker}, 5: {Number: 5, Labels: []string{"needs-triage"}},
			6: {Number: 6, Labels: []string{"needs-triage"}},
		}},
	}

	var out bytes.Buffer

	r := reporter{w: &out, hints: claude.Hints{}}
	r.event(core.Event{Type: core.EventRunFinished}, &s)

	assert.Equal(t, "Run finished: nothing ready. Left: needs-triage #5, #6; blocked #4 (by #3, o/x#1); "+
		"not started #1 (worktree /w already exists)\n", out.String())
}

func TestReporter_Changes(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    string
	}{
		{name: "new", payload: `{"kind":"new","issue":7,"status":"ready"}`, want: "new #7 ready\n"},
		{
			name: "new and blocked", payload: `{"kind":"new","issue":7,"status":"blocked","detail":"#1,o/x#2"}`,
			want: "new #7 blocked (by #1, o/x#2)\n",
		},
		{
			name: "changed", payload: `{"kind":"changed","issue":7,"status":"needs-triage","detail":"follow-up of #1"}`,
			want: "changed #7 needs-triage (follow-up of #1)\n",
		},
		{name: "gone", payload: `{"kind":"gone","issue":7}`, want: "gone #7: closed or not in scope any more\n"},
		{
			name: "gone with a worker", payload: `{"kind":"gone","issue":7,"worker":"aaaa0007"}`,
			want: "gone #7 aaaa0007: closed or not in scope any more, its worker keeps running: claude attach aaaa0007\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			r := reporter{w: &out, hints: claude.Hints{}}
			r.event(core.Event{Type: core.EventIssueChanged, Payload: json.RawMessage(tt.payload)}, &core.State{})
			assert.Equal(t, tt.want, out.String())
		})
	}
}

func TestReporter_Idle(t *testing.T) {
	start := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	s := core.State{
		Run:  core.Run{StartedAt: start, Config: core.RunConfig{IdleExit: 30}, FinishReason: core.ReasonDone},
		Idle: &core.Idle{StartedAt: start, Until: start.Add(30 * time.Minute)},
	}
	prints := func(typ core.EventType, at time.Time) string {
		var out bytes.Buffer

		r := reporter{w: &out, hints: claude.Hints{}}
		r.event(core.Event{Type: typ, Time: at}, &s)

		return out.String()
	}

	const resuming = "Resuming the run started at 2026-12-17T10:00:00Z\n"

	assert.Equal(t, "queue empty, watching for new issues (30 min left)\n", prints(core.EventIdleStarted, start.Add(time.Second)))
	assert.Equal(t, resuming+"Still watching for new issues (11 min left)\n",
		prints(core.EventRunResumed, start.Add(19*time.Minute+time.Second)))
	assert.Equal(t, resuming, prints(core.EventRunResumed, start.Add(time.Hour)))
	assert.Equal(t, "Run finished: done\n", prints(core.EventRunFinished, start.Add(time.Minute)))

	s.Idle.Expired = true

	assert.Equal(t, resuming, prints(core.EventRunResumed, start.Add(time.Hour)))
	assert.Equal(t, "Run finished: done, no new work for 30 min\n", prints(core.EventRunFinished, start.Add(time.Hour)))
}

func TestReporter_Provider(t *testing.T) {
	reset := time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC)
	failed := `{"provider":"gh","call":"gh backlog","error":"HTTP 502"}`
	recovered := `{"provider":"gh","call":"gh backlog"}`

	tests := []struct {
		name   string
		want   string
		events []core.Event
	}{
		{
			name: "a streak is told of once, and its end",
			events: []core.Event{
				{Type: core.EventProviderDegraded, Payload: json.RawMessage(failed)},
				{Type: core.EventProviderDegraded, Payload: json.RawMessage(failed)},
				{Type: core.EventProviderDegraded, Payload: json.RawMessage(failed)},
				{Type: core.EventProviderRecovered, Payload: json.RawMessage(recovered)},
				{Type: core.EventProviderDegraded, Payload: json.RawMessage(failed)},
			},
			want: "gh backlog failed: HTTP 502; retrying\ngh backlog works again\ngh backlog failed: HTTP 502; retrying\n",
		},
		{
			name: "rate limit",
			events: []core.Event{{Type: core.EventProviderDegraded, Payload: json.RawMessage(
				`{"provider":"gh","call":"gh pull requests","error":"API rate limit exceeded","rate_limited":true,"retry_at":"2026-12-17T10:30:00Z"}`,
			)}},
			want: "gh pull requests failed: API rate limit exceeded; GitHub's rate limit is hit, retrying after " +
				reset.Local().Format(time.TimeOnly) + "\n",
		},
		{
			name: "the agent's sessions are named by the runtime",
			events: []core.Event{
				{Type: core.EventProviderDegraded, Payload: json.RawMessage(`{"provider":"agent","call":"agent sessions","error":"no login"}`)},
				{Type: core.EventProviderRecovered, Payload: json.RawMessage(`{"provider":"agent","call":"agent sessions"}`)},
			},
			want: "claude agents failed: no login; retrying\nclaude agents works again\n",
		},
		{
			name: "the events of older versions say nothing",
			events: []core.Event{
				{Type: core.EventWorkersUnreadable, Payload: json.RawMessage(`{"reason":"no login"}`)},
				{Type: core.EventWorkersReadable, Payload: json.RawMessage(`{}`)},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				out   bytes.Buffer
				state core.State
				err   error
			)

			r := reporter{w: &out, hints: claude.Hints{}}

			for i, e := range tt.events {
				e.Seq, e.Time = uint64(i+1), reset.Add(-time.Hour)

				state, _, err = core.Reduce(state, e)
				require.NoError(t, err)

				r.event(e, &state)
			}

			assert.Equal(t, tt.want, out.String())
		})
	}
}

func TestDecodeEvent(t *testing.T) {
	var p core.FixFailed

	require.NoError(t, decodeEvent(&core.Event{Type: core.EventFixFailed, Payload: []byte(`{"issue":7}`)}, &p))
	assert.Equal(t, 7, p.Issue)

	var typeErr *json.UnmarshalTypeError

	err := decodeEvent(&core.Event{Type: core.EventFixFailed, Seq: 3, Payload: []byte(`{"issue":"x"}`)}, &p)
	require.ErrorAs(t, err, &typeErr)
	assert.ErrorContains(t, err, "failed to decode fix_failed (seq 3): ")
}
