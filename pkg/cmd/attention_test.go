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

// itemOf returns an open item of kind about issue 7 and its worker.
func itemOf(kind core.AttentionKind, text, why string) core.Attention {
	return core.Attention{ID: 9, AttentionOpened: core.AttentionOpened{Kind: kind, Issue: 7, Worker: "aaaa0007", Text: text, Why: why}}
}

func TestAttentionText(t *testing.T) {
	answered := core.State{Workers: map[int]core.Worker{7: {Answer: &core.Answer{Text: "Use\nA"}}}}
	undelivered := core.State{Workers: map[int]core.Worker{7: {Phase: core.PhaseIdle, Fix: core.Fix{Text: "PR https://x/1 failed"}}}}
	notPrepared := core.State{Workers: map[int]core.Worker{7: {Phase: core.PhaseFinished, Fix: core.Fix{Failure: "no job directory"}}}}
	gaveUp := core.State{Workers: map[int]core.Worker{7: {Fix: core.Fix{GaveUp: core.VerdictConflict, GaveUpDetail: "main"}}}}
	closed := core.State{Workers: map[int]core.Worker{7: {Fix: core.Fix{GaveUp: core.VerdictClosed}}}}
	stopped := core.State{Workers: map[int]core.Worker{7: {Fix: core.Fix{GaveUp: core.GaveUpStopped, URL: "https://x/1"}}}}
	ended := core.State{Workers: map[int]core.Worker{7: {Worktree: "issue-7", Fix: core.Fix{GaveUp: core.GaveUpEnded, URL: "https://x/1"}}}}
	milestone := core.State{Run: core.Run{Config: core.RunConfig{Milestone: "It's 1"}}}

	tests := []struct {
		name  string
		want  string
		item  core.Attention
		state core.State
	}{
		{
			name: "permission", item: itemOf(core.AttentionPermission, "approve Bash: git push", "PR: opening it"),
			want: "#7 needs permission: approve Bash: git push (PR: opening it) — claude attach aaaa0007",
		},
		{
			name: "permission, nothing known", item: itemOf(core.AttentionPermission, "", ""),
			want: "#7 needs permission — claude attach aaaa0007",
		},
		{
			name: "question", item: itemOf(core.AttentionQuestion, "A or B?\n\n1. A\x1b[2J", ""),
			want: `#7 asks: A or B?  1. A[2J — muster answer 7 --repo o/r "<your answer>", or claude attach aaaa0007`,
		},
		{
			name: "question in a milestone", item: itemOf(core.AttentionQuestion, "A or B?", ""), state: milestone,
			want: `#7 asks: A or B? — muster answer 7 --repo o/r --milestone 'It'\''s 1' "<your answer>", or claude attach aaaa0007`,
		},
		{
			name: "question whose answer was not delivered", item: itemOf(core.AttentionQuestion, "A or B?", ""), state: answered,
			want: "#7 asks: A or B? — claude attach aaaa0007 and paste your answer, or claude rm aaaa0007 to give the worker up. Your answer: Use A",
		},
		{
			name: "dialog", item: itemOf(core.AttentionDialog, "A or B?", ""),
			want: "#7 waits in a dialog: A or B? — claude attach aaaa0007",
		},
		{
			name: "still blocked", item: itemOf(core.AttentionStillBlocked, "A or B?", ""),
			want: `#7 still stuck on "A or B?" 10 minutes after your answer — claude attach aaaa0007`,
		},
		{
			name: "stalled", item: itemOf(core.AttentionStalled, "", ""),
			want: "#7 idle for 20 minutes with no result — claude attach aaaa0007",
		},
		{
			name: "no result", item: itemOf(core.AttentionNoResult, "#9", ""),
			want: "#7 idle without result.md while its pull request is open (#9) — claude attach aaaa0007",
		},
		{
			name: "needs triage", item: itemOf(core.AttentionNeedsTriage, "Title", ""),
			want: "#7 needs triage: Title — triage it, with /review-issues or by hand, and remove the label needs-triage; " +
				"it is not started before",
		},
		{
			name: "needs triage with a worker", item: itemOf(core.AttentionNeedsTriage, "Title", ""), state: answered,
			want: "#7 needs triage: Title — triage it, with /review-issues or by hand, and remove the label needs-triage",
		},
		{
			name: "needs review with a worker", item: itemOf(core.AttentionNeedsReview, "Title", ""), state: answered,
			want: "#7 needs review: Title — review it, with /review-issues 7 or by hand, and remove the label needs-review",
		},
		{
			name: "needs review", item: itemOf(core.AttentionNeedsReview, "Title", ""),
			want: "#7 needs review: Title — review it, with /review-issues 7 or by hand, and remove the label needs-review; " +
				"it is not started before",
		},
		{
			name: "not closed", item: itemOf(core.AttentionNotClosed, "https://x/40", ""),
			want: "#7 is still open although its pull request was merged (https://x/40) — " +
				"close it if it is done; what it blocks stays blocked until then",
		},
		{
			name: "checks wait for a person", item: itemOf(core.AttentionCINeedsUser, "https://x/40: tests", ""),
			want: "#7: the checks of its pull request wait for a person (https://x/40: tests) — " +
				"approve the workflow runs or run the checks again; muster does not re-run CI and merges once they pass",
		},
		{
			name: "dropped from the merge queue", item: itemOf(core.AttentionMergeDropped, "https://x/40", ""),
			want: "#7: GitHub took the pull request off its merge queue and did not merge it (https://x/40) — " +
				"merge or close it yourself, muster does not ask again",
		},
		{
			name: "fix not delivered", item: itemOf(core.AttentionFixUndelivered, "not woken", ""), state: undelivered,
			want: "#7: the fix of its pull request may not have reached the worker (not woken) — " +
				"claude attach aaaa0007 and paste: PR https://x/1 failed",
		},
		{
			name: "fix not prepared", item: itemOf(core.AttentionFixUndelivered, "no job directory", ""), state: notPrepared,
			want: "#7: the fix of its pull request could not be prepared (no job directory) — " +
				"fix that, and muster tries again in 10 minutes, when the merge gate says something else or when the run is resumed",
		},
		{
			name: "gave up", item: itemOf(core.AttentionGaveUp, "https://x/1", ""), state: gaveUp,
			want: "#7: muster gave up on its pull request https://x/1 (conflict main after 2 fixes) — " +
				"it is yours now, the worker is kept: claude attach aaaa0007",
		},
		{
			name: "closed", item: itemOf(core.AttentionGaveUp, "https://x/1", ""), state: closed,
			want: "#7: muster gave up on its pull request https://x/1 (closed without merging) — " +
				"it is yours now, the worker is kept: claude attach aaaa0007",
		},
		{
			name: "worker stopped", item: itemOf(core.AttentionGaveUp, "https://x/1", ""), state: stopped,
			want: "#7: muster gave up on its pull request https://x/1 (its worker stopped instead of fixing it) — " +
				"it is yours now, the worker is kept: claude attach aaaa0007",
		},
		{
			name: "worker ended", item: itemOf(core.AttentionGaveUp, "https://x/1", ""), state: ended,
			want: "#7: muster gave up on its pull request https://x/1 (its worker ended before it fixed it) — " +
				"it is yours now, its worktree is kept: .claude/worktrees/issue-7",
		},
		{
			name: "workers unreadable", item: itemOf(core.AttentionUnreadable, "no login", ""),
			want: "cannot read the workers' states for 5 minutes: no login — check claude agents --json",
		},
		{
			name: "GitHub unreadable", item: itemOf(core.AttentionGitHubUnreadable, "gh backlog: HTTP 502", ""),
			want: "muster can't reach GitHub for 5 minutes: gh backlog: HTTP 502 — check gh auth status and gh api rate_limit",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.state.Run.Config.Repo = "o/r"
			assert.Equal(t, tt.want, attentionText(&tt.item, &tt.state, claude.Hints{}))
		})
	}
}

func TestAgeText(t *testing.T) {
	tests := map[time.Duration]string{
		-time.Minute: "0m", 59 * time.Second: "0m", 12 * time.Minute: "12m", 3*time.Hour + 5*time.Minute: "3h05m", 52 * time.Hour: "2d4h",
	}

	for d, want := range tests {
		assert.Equal(t, want, ageText(d), d)
	}
}

func TestReporter_Attention(t *testing.T) {
	s := core.State{
		Run:     core.Run{Started: true},
		Workers: map[int]core.Worker{7: {Issue: 7, ID: "aaaa0007", Name: "r-7", Phase: core.PhaseBlocked, BlockedOn: core.BlockedOnDialog}},
		Attention: []core.Attention{
			{ID: 3, AttentionOpened: core.AttentionOpened{Kind: core.AttentionStalled, Issue: 1}},
			itemOf(core.AttentionDialog, "", ""),
		},
	}
	line := "#7 waits in a dialog — claude attach aaaa0007\n"

	tests := []struct {
		name    string
		typ     core.EventType
		payload string
		want    string
	}{
		{name: "opened", typ: core.EventAttentionOpened, payload: `{"issue":7}`, want: line},
		{name: "resolved", typ: core.EventAttentionResolved, payload: `{"id":9}`},
		{
			name: "resumed", typ: core.EventRunResumed, payload: `{}`,
			want: "Resuming the run started at 0001-01-01T00:00:00Z\n" +
				"#7 already has session r-7 (aaaa0007), look in with: claude attach aaaa0007\n" +
				"#1 idle for 20 minutes with no result — claude attach \n" + line,
		},
		{
			name: "answer given", typ: core.EventAnswerGiven, payload: `{"issue":7,"id":"aaaa0007","text":"A"}`,
			want: "#7: sending your answer to worker aaaa0007\n",
		},
		{
			name: "answer delivered", typ: core.EventAnswerDelivered, payload: `{"issue":7,"id":"aaaa0007"}`,
			want: "#7: your answer reached worker aaaa0007\n",
		},
		{
			name: "answer failed", typ: core.EventAnswerFailed, payload: `{"issue":7,"id":"aaaa0007","reason":"why"}`,
			want: "#7: your answer was not delivered (why), paste it yourself: claude attach aaaa0007, or give the worker up: claude rm aaaa0007\n",
		},
		{
			name: "answer refused", typ: core.EventAnswerRefused, payload: `{"issue":7,"request":"r","reason":"why"}`,
			want: "#7: answer refused: why\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			r := reporter{w: &out, hints: claude.Hints{}}
			r.event(core.Event{Type: tt.typ, Seq: 9, Payload: json.RawMessage(tt.payload)}, &s)

			assert.Equal(t, tt.want, out.String())
		})
	}
}

// While a process sends the answer there is nothing to paste. Without one nobody knows whether it arrived.
func TestPrintStatus_Sending(t *testing.T) {
	const sending, paste = "#7 asks: A? — your answer is being sent\n", "#7 asks: A? — claude attach aaaa0007 and paste your answer"

	tests := []struct {
		name   string
		answer core.Answer
		want   string
		writer writerState
	}{
		{name: "being sent", writer: writerAlive, want: sending},
		{name: "no process", writer: writerGone, want: paste},
		{name: "not known", writer: writerUnknown, want: paste},
		{name: "failed", writer: writerAlive, answer: core.Answer{Failure: "no"}, want: paste},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			printStatus(&out, "o/r", "", &runView{writer: tt.writer, state: core.State{
				Run: core.Run{Started: true}, Attention: []core.Attention{itemOf(core.AttentionQuestion, "A?", "")},
				Workers: map[int]core.Worker{7: {Answer: &tt.answer}},
			}}, claude.Hints{}, time.Time{})

			assert.Contains(t, out.String(), tt.want)
		})
	}
}

// "muster answer" sends an answer also after the run has finished, so the lock is asked for then too.
func TestReadRun_Sending(t *testing.T) {
	a, log := handed(t)
	record(t, log, core.EventRunStarted, core.RunStarted{Config: core.RunConfig{Repo: "o/r", Parallel: 1}})
	record(t, log, core.EventTaskObserved, core.TaskObserved{Number: 7})
	record(t, log, core.EventBacklogObserved, core.BacklogObserved{Repo: "o/r", OpenIssues: []int{7}, Tasks: []int{7}})
	record(t, log, core.EventWorkerStarting, core.WorkerStarting{Issue: 7, Name: "r-7", Worktree: "issue-7"})
	record(t, log, core.EventWorkerStarted, core.WorkerStarted{Issue: 7, ID: "aaaa0007"})
	record(t, log, core.EventWorkerObserved, core.WorkerObserved{
		Issue: 7, ID: "aaaa0007", State: core.WorkerBlocked, BlockedOn: core.BlockedOnQuestion, Ask: "A?",
	})
	record(t, log, core.EventRunFinished, core.RunFinished{Reason: core.ReasonInterrupted})
	record(t, log, core.EventAnswerGiven, core.AnswerGiven{Issue: 7, ID: "aaaa0007", Text: "A"})

	view, err := readRun(a.dir, func(string) (bool, error) { return true, nil })
	require.NoError(t, err)
	assert.Equal(t, writerAlive, view.writer)
	assert.Contains(t, statusText(&view), "finished at")
}

func TestPrintStatus_Attention(t *testing.T) {
	opened := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	triage := itemOf(core.AttentionNeedsTriage, "Title", "")
	dialog := itemOf(core.AttentionDialog, "", "")
	triage.OpenedAt, dialog.OpenedAt = opened, opened.Add(48*time.Minute)

	var out bytes.Buffer

	printStatus(&out, "o/r", "", &runView{
		writer: writerAlive,
		state:  core.State{Run: core.Run{Started: true, StartedAt: opened}, Attention: []core.Attention{triage, dialog}},
	}, claude.Hints{}, opened.Add(time.Hour))

	assert.Equal(t, "repo: o/r\nscope: all open issues\nimplement_skill: (built-in)\n"+
		"started: 2026-12-17T10:00:00Z\nstatus: running\n"+emptyTable+"attention: 2\n"+
		"  1h00m  #7 needs triage: Title — triage it, with /review-issues or by hand, and remove the label needs-triage; it is not started before\n"+
		"  12m  #7 waits in a dialog — claude attach aaaa0007\n", out.String())
}

func TestPrintStatus_Failing(t *testing.T) {
	since := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	degraded := map[string]core.Degradation{
		core.CallPullRequests: {
			Since: since.Add(30 * time.Minute), Provider: core.ProviderGitHub, Call: core.CallPullRequests,
			Error: "HTTP 502", Failures: 1,
		},
		core.CallAgents: {Since: since, Provider: core.ProviderAgent, Call: core.CallAgents, Error: "no login", Failures: 9},
	}

	tests := []struct {
		name string
		want string
		run  core.Run
	}{
		{
			name: "running", run: core.Run{Started: true, StartedAt: since},
			want: "repo: o/r\nscope: all open issues\nimplement_skill: (built-in)\n" +
				"started: 2026-12-17T10:00:00Z\nstatus: running\nfailing: 2\n" +
				"  1h00m  claude agents: no login (9 failures since 2026-12-17T10:00:00Z)\n" +
				"  30m  gh pull requests: HTTP 502 (1 failure since 2026-12-17T10:30:00Z)\n" + emptyTable + "attention: none\n",
		},
		{
			name: "finished", run: core.Run{Started: true, StartedAt: since, Finished: true, FinishedAt: since},
			want: "repo: o/r\nscope: all open issues\nimplement_skill: (built-in)\n" +
				"started: 2026-12-17T10:00:00Z\nstatus: finished at 2026-12-17T10:00:00Z\n" +
				emptyTable + "attention: none\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer

			printStatus(&out, "o/r", "",
				&runView{writer: writerAlive, state: core.State{Run: tt.run, Degraded: degraded}}, claude.Hints{}, since.Add(time.Hour))

			assert.Equal(t, tt.want, out.String())
		})
	}
}

// emptyTable is the status table of a run with no workers and a backlog that was not read.
const emptyTable = "| # | Issue | Session | Phase | Last activity | PR / CI | Blocked on |\n|---|---|---|---|---|---|---|\n" +
	"(no workers yet)\nqueue: not read yet\n"
