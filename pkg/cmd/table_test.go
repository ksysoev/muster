package cmd

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/runtime/kiro"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
	"github.com/ksysoev/muster/pkg/store"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// mixNow is the time of the tables of the log testdata/mix.jsonl: 5 minutes after its last event but the end of the run.
var mixNow = time.Date(2026, 12, 17, 10, 55, 0, 0, time.UTC)

// loadMix replays the first n events of testdata/mix.jsonl, all of them for a negative n.
func loadMix(t *testing.T, n int) core.State {
	t.Helper()

	events, err := store.Load(filepath.Join("testdata", "mix.jsonl"))
	require.NoError(t, err)

	if n >= 0 {
		events = events[:n]
	}

	s, err := replay(events)
	require.NoError(t, err)

	return s
}

// loadReplay replays a log of pkg/core/testdata/replay, as "muster status" replays a run.
func loadReplay(t *testing.T, name string) core.State {
	t.Helper()

	events, err := store.Load(filepath.Join("..", "core", "testdata", "replay", name+".jsonl"))
	require.NoError(t, err)

	s, err := replay(events)
	require.NoError(t, err)

	return s
}

// golden compares got with the file testdata/name, or rewrites the file with -update.
func golden(t *testing.T, name, got string) {
	t.Helper()

	path := filepath.Join("testdata", name)

	if *update {
		require.NoError(t, os.WriteFile(path, []byte(got), 0o600))
	}

	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), got)
}

// The table of a log with workers in many states, as the run and "muster status" print it.
func TestStatusTable_Golden(t *testing.T) {
	// The last event ends the run, which has no table.
	events, err := store.Load(filepath.Join("testdata", "mix.jsonl"))
	require.NoError(t, err)

	s := loadMix(t, len(events)-1)
	table := buildStatusTable(&s, mixNow, claude.Hints{})

	var out bytes.Buffer

	table.render(&out, mixNow)

	golden(t, "mix.table.golden.txt", out.String())
}

// The final report of the same log.
func TestFinalReport_Golden(t *testing.T) {
	s := loadMix(t, -1)

	var out bytes.Buffer

	(&finalReport{s: &s, hints: claude.Hints{}, jobNotes: claudeNotes("/home/u/.claude"), now: mixNow}).print(&out)

	golden(t, "mix.report.golden.txt", out.String())
}

// A pull request given up on keeps the CI of the last gate verdict when the run is resumed, also when the worker
// reported green: the table shows what muster saw, not the worker's report.
func TestStatusTable_GivenUpAfterResume(t *testing.T) {
	s := loadReplay(t, "fix-gave-up-resumed")
	require.Equal(t, "green", s.Workers[7].Result.CI)
	require.Equal(t, core.VerdictRed, s.Workers[7].Gate.Kind)

	table := buildStatusTable(&s, mixNow, claude.Hints{})
	require.Len(t, table.rows, 1)
	assert.Equal(t, "#40 red · gave up (red)", table.rows[0].pr)
}

// The final report shows the same CI and the same reason as before the resume.
func TestFinalReport_GivenUpAfterResume(t *testing.T) {
	s := loadReplay(t, "fix-gave-up-resumed")
	require.Equal(t, "green", s.Workers[7].Result.CI)

	var out bytes.Buffer

	(&finalReport{s: &s, hints: claude.Hints{}, jobNotes: claudeNotes("/home/u/.claude"), now: mixNow}).print(&out)

	assert.Contains(t, out.String(), "| #7 | Issue 7 | #40 | red | gave up (red) |")
	assert.Contains(t, out.String(), "#7 https://github.com/ksysoev/muster/pull/40: red tests after 2 fixes")
}

// invalidNames is the state of a run whose log has invalid worktree names for its Kiro workers, but for #12.
func invalidNames() core.State {
	const invalid = "invalid worktree name "

	finished := func(issue int, name string, status core.ResultStatus) core.Worker {
		id := "sess_" + strconv.Itoa(issue)
		w := core.Worker{
			Issue: issue, ID: id, Worktree: name, Phase: core.PhaseFinished,
			Result: &core.WorkerFinished{Issue: issue, ID: id, Status: status},
		}

		if status == core.ResultPROpen {
			w.Result.PRURL = "https://github.com/o/repo/pull/" + strconv.Itoa(100+issue)
		} else {
			w.Result.Reason = "no network"
		}

		return w
	}

	merged := finished(7, "", core.ResultPROpen)
	merged.PullRequest, merged.NotesFailed = core.PullRequestMerged, invalid+`""`

	diskFull := finished(8, "a/b", core.ResultPROpen)
	diskFull.PullRequest, diskFull.NotesFailed = core.PullRequestMerged, "disk full"

	gaveUp := finished(10, ".", core.ResultPROpen)
	gaveUp.Phase, gaveUp.EndState, gaveUp.Fix.GaveUp = core.PhaseEnded, core.EndStopped, core.GaveUpEnded

	return core.State{
		Run: core.Run{Started: true, Config: core.RunConfig{Repo: "o/repo", Agent: agentKiro}},
		Workers: map[int]core.Worker{
			7: merged, 8: diskFull, 9: finished(9, "../x", core.ResultFailed), 10: gaveUp,
			11: {Issue: 11, ID: "sess_11", Phase: core.PhaseEnded, EndState: core.EndStopped},
			12: finished(12, "issue-12", core.ResultFailed),
		},
		Attention: []core.Attention{{AttentionOpened: core.AttentionOpened{
			Kind: core.AttentionGaveUp, Issue: 10, Worker: "sess_10", Text: "https://github.com/o/repo/pull/110",
		}}},
	}
}

// The final report names no path made from an invalid worktree name of a Kiro worker, as a damaged log gives.
func TestFinalReport_KiroInvalidWorktree(t *testing.T) {
	agent, err := newAgent(agentKiro, "/work/repo", "/work/repo/.git", workfiles.Skill{}, kiro.Options{})
	require.NoError(t, err)

	s := invalidNames()

	var out bytes.Buffer

	r := &reporter{w: &out, state: s, hints: agent.hints, jobNotes: agent.jobNotes, jobsDir: agent.jobsDir}
	r.final()

	golden(t, "kiro-invalid.report.golden.txt", out.String())

	// The lines of a resumed run name no path either.
	out.Reset()

	w := s.Workers[8]
	w.Phase = core.PhaseStarted
	r.worker(&w)
	assert.Contains(t, out.String(), `in invalid worktree name "a/b", look in with: `)
}

// A Claude worker without a worktree name has no line among the worktrees, as before.
func TestFinalReport_ClaudeNoWorktree(t *testing.T) {
	s := core.State{Workers: map[int]core.Worker{7: {Issue: 7, ID: "aaaa0007", Phase: core.PhaseEnded}}}

	assert.Empty(t, (&finalReport{s: &s, hints: claude.Hints{}}).worktrees())
}

// Nothing the table or the report print holds a terminal control character, whatever GitHub and the workers wrote.
func TestStatusTable_PlainText(t *testing.T) {
	s := loadMix(t, -1)

	for issue, w := range s.Workers {
		w.Title = "\x1b[31mred\x1b[0m title\ttab"
		w.Result = &core.WorkerFinished{Issue: issue, ID: w.ID, Status: core.ResultFailed, Reason: "\x1b]0;hack\x07 bad\nline"}
		w.Phase = core.PhaseFinished
		w.Step = "\x1b[1mbold"
		s.Workers[issue] = w
	}

	var out bytes.Buffer

	table := buildStatusTable(&s, mixNow, claude.Hints{})
	table.render(&out, mixNow)
	(&finalReport{s: &s, hints: claude.Hints{}, jobNotes: claudeNotes("/c"), now: mixNow}).print(&out)

	assert.NotContains(t, out.String(), "\x1b")
	assert.NotContains(t, out.String(), "\x07")
	assert.NotContains(t, out.String(), "\t")
}

// A change of the time of the last activity alone is no change of the table, and so is the countdown of the wait.
func TestStatusTable_Signature(t *testing.T) {
	s := loadMix(t, -1)
	s.Run.Finished = false

	before := buildStatusTable(&s, mixNow, claude.Hints{})

	w := s.Workers[11]
	w.ActiveAt = w.ActiveAt.Add(3 * time.Minute)
	s.Workers[11] = w

	later := buildStatusTable(&s, mixNow.Add(time.Minute), claude.Hints{})
	assert.Equal(t, before.signature(), later.signature())
	assert.NotEqual(t, before.rows[10].activeAt, later.rows[10].activeAt)

	w.Step = "verifying"
	s.Workers[11] = w

	changed := buildStatusTable(&s, mixNow, claude.Hints{})
	assert.NotEqual(t, before.signature(), changed.signature())
}

func TestMergeText(t *testing.T) {
	cfg := &core.RunConfig{}

	tests := []struct {
		cfg  *core.RunConfig
		name string
		want string
		w    core.Worker
	}{
		{name: "merged", want: "merged", w: core.Worker{PullRequest: core.PullRequestMerged}},
		{name: "merged by muster", want: "merged", w: core.Worker{Merge: core.Merge{State: core.MergeDone}}},
		{name: "ci", want: "waiting for CI", w: core.Worker{Gate: core.Verdict{Kind: core.VerdictPending, Wait: core.WaitChecks}}},
		{name: "approval", want: "waiting for approval", w: core.Worker{Gate: core.Verdict{Kind: core.VerdictPending, Wait: core.WaitApproval}}},
		{name: "review", want: "waiting for review", w: core.Worker{Gate: core.Verdict{Kind: core.VerdictPending, Wait: core.WaitReview}}},
		{name: "mergeable", want: "waiting for GitHub", w: core.Worker{Gate: core.Verdict{Kind: core.VerdictPending, Wait: core.WaitMergeable}}},
		{name: "blocked", want: "blocked by GitHub", w: core.Worker{Gate: core.Verdict{Kind: core.VerdictPending, Wait: core.WaitBlocked}}},
		{name: "unknown", want: "gate unknown", w: core.Worker{Gate: core.Verdict{Kind: core.VerdictUnknown, Detail: "no network"}}},
		{name: "draft", want: "held: draft", w: core.Worker{Gate: core.Verdict{Kind: core.VerdictDraft}}},
		{name: "merge failed", want: "merge failed", w: core.Worker{Merge: core.Merge{State: core.MergeFailed}}},
		{name: "queued", want: "queued", w: core.Worker{Merge: core.Merge{State: core.MergeQueued}}},
		{name: "dropped", want: "dropped from the merge queue", w: core.Worker{Merge: core.Merge{State: core.MergeDropped}}},
		{name: "gave up", want: "gave up (red)", w: core.Worker{Fix: core.Fix{GaveUp: core.VerdictRed}}},
		{
			name: "sent back", want: "sent back 1/2",
			w: core.Worker{Phase: core.PhaseWorking, Fix: core.Fix{StartedAt: mixNow, Attempt: 1, Kind: core.VerdictRed}},
		},
		{
			name: "sent back, behind", want: "sent back (behind)",
			w: core.Worker{Phase: core.PhaseWorking, Fix: core.Fix{StartedAt: mixNow, Attempt: 1, Kind: core.VerdictBehind}},
		},
		{name: "passes", want: "merging", w: core.Worker{Gate: core.Verdict{Kind: core.VerdictPass}}},
		{
			name: "passes, not merged", want: "passed, left to you", w: core.Worker{Gate: core.Verdict{Kind: core.VerdictPass}},
			cfg: &core.RunConfig{NoMerge: true},
		},
		{name: "not looked at", want: "waiting", w: core.Worker{}},
		{name: "not looked at, not merged", want: "left to you", w: core.Worker{}, cfg: &core.RunConfig{NoMerge: true}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := cfg
			if tt.cfg != nil {
				c = tt.cfg
			}

			assert.Equal(t, tt.want, mergeText(&tt.w, c))
		})
	}
}

func TestQueueLine(t *testing.T) {
	assert.Equal(t, "queue: not read yet", queueLine(&core.State{}))

	s := loadMix(t, -1)

	assert.Equal(t,
		"queue: 1 ready · 1 blocked (#14 ← #12) · 3 waiting for merge (#2, #3, #5) · 1 needs triage · 1 needs review · 1 added this run",
		queueLine(&s))
}

func TestPrName(t *testing.T) {
	assert.Equal(t, "#40", prName("https://github.com/o/r/pull/40"))
	assert.Equal(t, "weird", prName("weird"))
}

func TestListText(t *testing.T) {
	assert.Empty(t, listText(nil, 5))
	assert.Equal(t, " (a, b)", listText([]string{"a", "b"}, 5))
	assert.Equal(t, " (a, …)", listText([]string{"a", "b"}, 1))
}

func TestCell(t *testing.T) {
	assert.Equal(t, `a\|b`, cell("a|b", 10))
	assert.Equal(t, "abc…", cell("abcdef", 4))
	assert.Equal(t, "a b", cell("a\tb", 10))
	assert.Equal(t, "añ…", cell("añxyz", 3))
	assert.NotContains(t, cell("\x1b[0m", 10), "\x1b")
}

// feed reduces the first n events of the mix log one by one into r, as the engine reports them, and returns the events.
func feed(t *testing.T, r *reporter, from, to int) {
	t.Helper()

	events, err := store.Load(filepath.Join("testdata", "mix.jsonl"))
	require.NoError(t, err)

	var s core.State

	for i := range to {
		s, _, err = core.Reduce(s, events[i])
		require.NoError(t, err)

		if i >= from {
			r.event(events[i], &s)
		}
	}
}

func TestReporter_Batch(t *testing.T) {
	var out bytes.Buffer

	r := &reporter{w: &out, hints: claude.Hints{}, now: func() time.Time { return mixNow }}

	// The events of a worker that started, then the batch.
	feed(t, r, 0, 18)
	assert.NotContains(t, out.String(), "| # |", "no table before the batch")

	r.batch(&r.state)

	lines := out.String()
	assert.Contains(t, lines, "#1 started: session muster-1 (aaaa0001)")
	assert.Less(t, strings.Index(lines, "#1 started"), strings.Index(lines, "| # | Issue"), "the messages come before the table")
	assert.Contains(t, lines, "| 1 | Add the event log | aaaa0001 | agent: started |")
}

func TestReporter_BatchOfFinishedRunPrintsNoTable(t *testing.T) {
	var out bytes.Buffer

	r := &reporter{w: &out, hints: claude.Hints{}}
	s := loadMix(t, -1)

	r.batch(&s)
	assert.Empty(t, out.String())
}

func TestReporter_Tick(t *testing.T) {
	var out bytes.Buffer

	s := loadMix(t, 92)
	now := mixNow
	r := &reporter{w: &out, hints: claude.Hints{}, now: func() time.Time { return now }}

	// Before the run there is nothing to show.
	r.tick()
	assert.Empty(t, out.String())

	r.state = s
	r.tick()
	assert.Contains(t, out.String(), "| 13 | Document the design |", "the first table")

	out.Reset()

	// Time passes and a worker does something: no change, no table.
	now = now.Add(10 * time.Minute)
	w := r.state.Workers[13]
	w.ActiveAt = now
	r.state.Workers[13] = w

	r.tick()
	assert.Empty(t, out.String())

	// Another phase of a worker is a change.
	w.Step = "reviewing"
	r.state.Workers[13] = w

	r.tick()
	assert.Contains(t, out.String(), "| 13 | Document the design | aaaa0013 | reviewing |")

	out.Reset()

	// What a batch printed is not printed again.
	r.batch(&r.state)
	out.Reset()
	r.tick()
	assert.Empty(t, out.String())

	// A run that is over has its final report.
	r.state.Run.Finished = true
	r.tick()
	assert.Empty(t, out.String())
}

func TestReporter_Every(t *testing.T) {
	var out output

	r := &reporter{w: &out, hints: claude.Hints{}}
	r.state = loadMix(t, 92)

	stop := r.every(t.Context(), time.Millisecond)

	require.Eventually(t,
		func() bool { return strings.Contains(out.String(), "| 13 | Document the design |") }, 10*time.Second, time.Millisecond)

	stop()

	n := strings.Count(out.String(), "| 13 | ")

	time.Sleep(10 * time.Millisecond)
	assert.Equal(t, n, strings.Count(out.String(), "| 13 | "), "stopped")
	assert.Equal(t, 1, n, "printed once, as nothing changed")
}

// An event that only tells how far a worker is prints no line.
func TestReporter_ProgressEventPrintsNothing(t *testing.T) {
	var out bytes.Buffer

	r := &reporter{w: &out, hints: claude.Hints{}}

	// The events up to the first observation of worker 13, which is a change, and then one that only tells its progress.
	events, err := store.Load(filepath.Join("testdata", "mix.jsonl"))
	require.NoError(t, err)

	var s core.State

	for _, e := range events[:93] {
		s, _, err = core.Reduce(s, e)
		require.NoError(t, err)
	}

	next := events[92]
	next.Seq++
	next.Time = next.Time.Add(time.Hour)
	next.Payload = []byte(`{"issue":13,"id":"aaaa0013","state":"working","step":"exploring","active_at":"2026-12-17T11:30:00Z"}`)

	s, _, err = core.Reduce(s, next)
	require.NoError(t, err)

	r.event(next, &s)
	assert.Empty(t, out.String())
	assert.Equal(t, "2026-12-17T11:30:00Z", s.Workers[13].ActiveAt.Format(time.RFC3339))
}

func TestReporter_Final(t *testing.T) {
	var out bytes.Buffer

	r := &reporter{w: &out, hints: claude.Hints{}, jobNotes: claudeNotes("/c")}

	r.final()
	assert.Empty(t, out.String(), "no run, no report")

	r.state = loadMix(t, -1)
	r.final()
	assert.Contains(t, out.String(), "Final report for ksysoev/muster")
	assert.Contains(t, out.String(), "| #1 | Add the event log | #101 | green | merged |")
}

// "muster status" prints the table the running process printed, as both only replay the log.
func TestStatus_SameTableAsRun(t *testing.T) {
	s := loadMix(t, 92)

	var run, status bytes.Buffer

	r := &reporter{w: &run, hints: claude.Hints{}, now: func() time.Time { return mixNow }, state: s}
	r.table()

	printStatus(&status, "ksysoev/muster", "Phase 1", &runView{state: s, writer: writerAlive}, claude.Hints{}, mixNow)

	assert.Contains(t, status.String(), run.String())
}

// A batch that only moved the last activity of a worker prints no table.
func TestReporter_BatchOfActivityOnly(t *testing.T) {
	var out bytes.Buffer

	r := &reporter{w: &out, hints: claude.Hints{}, now: func() time.Time { return mixNow }}
	r.state = loadMix(t, 92)

	r.batch(&r.state)
	assert.Contains(t, out.String(), "| 13 |")

	out.Reset()

	s := r.state
	w := s.Workers[13]
	w.ActiveAt = w.ActiveAt.Add(time.Hour)
	s.Workers[13] = w

	r.batch(&s)
	assert.Empty(t, out.String())
}

// claudeNotes returns where the Claude runtime whose configuration directory is configDir says the notes of a worker
// are.
func claudeNotes(configDir string) func(w *core.Worker) string {
	rt := claude.New(claude.ExecRunner{}, "", "", configDir, workfiles.Skill{})

	return func(w *core.Worker) string { return rt.JobNotes(w.ID, w.Issue) }
}
