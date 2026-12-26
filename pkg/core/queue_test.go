package core

import (
	"encoding/json"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// backlogOf returns the backlog of o/r observed by "me" with tasks in scope and open, plus the tasks themselves,
// as its open issues.
func backlogOf(open []int, tasks ...TaskObserved) *Backlog {
	b := &Backlog{Repo: "o/r", Viewer: "me", Tasks: map[int]TaskObserved{}, Observed: true}

	for i := range tasks {
		n := tasks[i].Number
		b.Tasks[n] = tasks[i]
		b.Scope = append(b.Scope, n)
		b.OpenIssues = append(b.OpenIssues, n)
	}

	b.OpenIssues = append(b.OpenIssues, open...)

	return b
}

func TestBuildQueue_Status(t *testing.T) {
	tests := []struct {
		name     string
		detail   string
		status   Status
		open     []int
		blockers []string
		task     TaskObserved
		source   int
	}{
		{name: "ready", task: TaskObserved{Number: 1}, status: StatusReady, detail: "-"},
		{
			name:   "skipped",
			task:   TaskObserved{Number: 1, Labels: []string{"bug", "WontFix"}},
			status: StatusSkipped, detail: "WontFix",
		},
		{
			name:   "skipped won't fix with any apostrophe",
			task:   TaskObserved{Number: 1, Labels: []string{"Won’t Fix"}},
			status: StatusSkipped, detail: "Won’t Fix",
		},
		{
			name:   "skipped names the first skip label",
			task:   TaskObserved{Number: 1, Labels: []string{"question", "duplicate"}},
			status: StatusSkipped, detail: "question",
		},
		{
			name: "skip label must match whole",
			task: TaskObserved{Number: 1, Labels: []string{"invalid-input", "questions"}}, status: StatusReady, detail: "-",
		},
		{
			name: "has-pr",
			task: TaskObserved{Number: 1, ClosingPRs: []PullRef{
				{Number: 3, Open: true}, {Number: 4}, {Number: 5, Open: true},
			}},
			status: StatusHasPR, detail: "#3,#5",
		},
		{
			name: "has-pr names pull requests of other repositories",
			task: TaskObserved{Number: 1, ClosingPRs: []PullRef{
				{Repo: "O/R", Number: 3, Open: true}, {Repo: "a/b", Number: 7, Open: true},
			}},
			status: StatusHasPR, detail: "#3,a/b#7",
		},
		{
			name:   "closed pull request only",
			task:   TaskObserved{Number: 1, ClosingPRs: []PullRef{{Number: 4}}},
			status: StatusReady, detail: "-",
		},
		{
			name:   "assigned",
			task:   TaskObserved{Number: 1, Assignees: []string{"alice", "bob"}},
			status: StatusAssigned, detail: "alice,bob",
		},
		{
			name:   "assigned to the viewer too",
			task:   TaskObserved{Number: 1, Assignees: []string{"alice", "ME"}},
			status: StatusReady, detail: "-",
		},
		{
			name:   "tracking with open sub-issues",
			task:   TaskObserved{Number: 1, OpenSubIssues: 3},
			status: StatusTracking, detail: "3 open sub-issues",
		},
		{
			name:   "tracking label",
			task:   TaskObserved{Number: 1, Labels: []string{"Epic"}},
			status: StatusTracking, detail: "tracking/epic issue",
		},
		{
			name:   "tracking word in title",
			task:   TaskObserved{Number: 1, Title: "Roadmap for v2"},
			status: StatusTracking, detail: "tracking/epic issue",
		},
		{
			name:   "tracking word must be whole",
			task:   TaskObserved{Number: 1, Title: "Fix backtracking in the parser", Labels: []string{"metadata"}},
			status: StatusReady, detail: "-",
		},
		{
			name:   "needs-triage",
			task:   TaskObserved{Number: 1, Labels: []string{"Needs-Triage"}},
			status: StatusNeedsTriage, detail: "-",
		},
		{
			name: "needs-review follow-up names its source",
			task: TaskObserved{Number: 1, Labels: []string{"Follow-up", "needs-review"}, Body: "Context #2.\nFound in #5."},
			open: []int{2, 5}, status: StatusNeedsReview, detail: "follow-up of #5", source: 5,
		},
		{
			name:   "follow-up without a source",
			task:   TaskObserved{Number: 1, Labels: []string{"follow-up", "needs-triage"}, Body: "no refs"},
			status: StatusNeedsTriage, detail: "-",
		},
		{
			name:   "source only for follow-ups",
			task:   TaskObserved{Number: 1, Labels: []string{"needs-triage"}, Body: "Follow-up of #5"},
			status: StatusNeedsTriage, detail: "-",
		},
		{
			name: "follow-up source and blockers",
			task: TaskObserved{
				Number: 1, Labels: []string{"follow-up", "needs-triage"}, Body: "Blocked by: #4\nFrom work on #5",
			},
			open:   []int{4, 5},
			status: StatusNeedsTriage, detail: "follow-up of #5; blocked by #4", blockers: []string{"#4"}, source: 5,
		},
		{
			name: "blocked by native dependencies",
			task: TaskObserved{Number: 1, BlockedBy: []IssueRef{
				{Repo: "o/r", Number: 10, Open: true}, {Repo: "z/z", Number: 1, Open: true},
				{Repo: "O/R", Number: 9, Open: true}, {Repo: "o/r", Number: 8}, {Repo: "a/b", Number: 3, Open: true},
			}},
			status: StatusBlocked, detail: "#9,#10,a/b#3,z/z#1", blockers: []string{"#9", "#10", "a/b#3", "z/z#1"},
		},
		{
			name:   "closed native blocker does not block",
			task:   TaskObserved{Number: 1, BlockedBy: []IssueRef{{Repo: "o/r", Number: 8}}},
			status: StatusReady, detail: "-",
		},
		{
			name: "blocked by text",
			task: TaskObserved{Number: 1, Body: "Depends on: #4, #3"}, open: []int{3, 4},
			status: StatusBlocked, detail: "#3,#4", blockers: []string{"#3", "#4"},
		},
		{
			name:   "closed text blocker does not block",
			task:   TaskObserved{Number: 1, Body: "Blocked by: #4"},
			status: StatusReady, detail: "-",
		},
		{
			name:   "text blocker naming itself does not block",
			task:   TaskObserved{Number: 4, Body: "Blocked by: #4"},
			status: StatusReady, detail: "-",
		},
		{
			name: "native and text blocker counted once",
			task: TaskObserved{
				Number: 1, Body: "Blocked by: #4", BlockedBy: []IssueRef{{Repo: "o/r", Number: 4, Open: true}},
			},
			open:   []int{4},
			status: StatusBlocked, detail: "#4", blockers: []string{"#4"},
		},
		{
			name: "skipped beats has-pr",
			task: TaskObserved{
				Number: 1, Labels: []string{"duplicate"}, ClosingPRs: []PullRef{{Number: 3, Open: true}},
			},
			status: StatusSkipped, detail: "duplicate",
		},
		{
			name: "has-pr beats assigned",
			task: TaskObserved{
				Number: 1, Assignees: []string{"alice"}, ClosingPRs: []PullRef{{Number: 3, Open: true}},
			},
			status: StatusHasPR, detail: "#3",
		},
		{
			name: "assigned beats blocked",
			task: TaskObserved{
				Number: 1, Assignees: []string{"alice"}, BlockedBy: []IssueRef{{Repo: "o/r", Number: 4, Open: true}},
			},
			status: StatusAssigned, detail: "alice", blockers: []string{"#4"},
		},
		{
			name:   "tracking beats needs-triage",
			task:   TaskObserved{Number: 1, Labels: []string{"needs-triage", "tracking"}},
			status: StatusTracking, detail: "tracking/epic issue",
		},
		{
			name:   "needs-triage beats needs-review",
			task:   TaskObserved{Number: 1, Labels: []string{"needs-review", "needs-triage"}},
			status: StatusNeedsTriage, detail: "-",
		},
		{
			name: "needs-triage beats blocked",
			task: TaskObserved{Number: 1, Labels: []string{"needs-triage"}, Body: "Blocked by: #4"}, open: []int{4},
			status: StatusNeedsTriage, detail: "blocked by #4", blockers: []string{"#4"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules := DefaultRules()

			got := BuildQueue(backlogOf(tt.open, tt.task), &rules)

			require.Len(t, got, 1)
			assert.Equal(t, tt.status, got[0].Status)
			assert.Equal(t, tt.detail, got[0].Detail)
			assert.Equal(t, tt.blockers, got[0].Blockers)
			assert.Equal(t, tt.source, got[0].Source)
		})
	}
}

func TestBuildQueue_Item(t *testing.T) {
	due := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	rules := DefaultRules()
	b := backlogOf(nil, TaskObserved{
		Number: 3, Title: "Three", Labels: []string{"bug"}, Milestone: &Milestone{Title: "v1", DueOn: &due},
	})
	b.Tasks[4] = TaskObserved{Number: 4, Title: "Out of scope"}

	got := BuildQueue(b, &rules)

	assert.Equal(t, []QueueItem{{
		Number: 3, Title: "Three", Status: StatusReady, Detail: "-", Milestone: "v1", Labels: []string{"bug"},
	}}, got)
}

func TestBuildQueue_Empty(t *testing.T) {
	rules := DefaultRules()

	assert.Empty(t, BuildQueue(&Backlog{}, &rules))
}

func TestBuildQueue_Order(t *testing.T) {
	jan := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	feb := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	rules := DefaultRules()

	b := backlogOf(nil,
		TaskObserved{Number: 1},
		TaskObserved{Number: 2, Milestone: &Milestone{Title: "Someday"}},
		TaskObserved{Number: 3, Milestone: &Milestone{Title: "January", DueOn: &jan}},
		TaskObserved{Number: 4},
		TaskObserved{Number: 5, Milestone: &Milestone{Title: "February", DueOn: &feb}},
		TaskObserved{Number: 6, Milestone: &Milestone{Title: "Later"}},
		TaskObserved{Number: 9, Milestone: &Milestone{Title: "January", DueOn: &jan}},
	)

	assert.Equal(t, []int{3, 9, 5, 2, 6, 1, 4}, numbers(BuildQueue(b, &rules)))
}

// TestBuildQueue_Shuffled reduces the same backlog read with its events and lists in many orders and checks that
// the queue never changes.
func TestBuildQueue_Shuffled(t *testing.T) {
	jan := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	tasks := []TaskObserved{
		{Number: 1, Title: "One", Body: "Blocked by: #2"},
		{Number: 2, Title: "Two", Milestone: &Milestone{Title: "January", DueOn: &jan}},
		{Number: 3, Title: "Three", Labels: []string{"wontfix"}},
		{Number: 4, Title: "Four", Milestone: &Milestone{Title: "Someday"}, Assignees: []string{"alice"}},
		{Number: 5, Title: "Five", Labels: []string{"needs-triage", "follow-up"}, Body: "Found in #2. Blocked by: #1"},
		{Number: 6, Title: "Six", Milestone: &Milestone{Title: "January", DueOn: &jan}},
		{Number: 7, Title: "Epic: seven"},
		{Number: 8, Title: "Eight", ClosingPRs: []PullRef{{Number: 20, Open: true}}},
		{Number: 10, Title: "Ten", BlockedBy: []IssueRef{{Repo: "o/r", Number: 6, Open: true}}},
	}
	scope := []int{1, 2, 3, 4, 5, 6, 7, 8, 10}
	open := []int{1, 2, 3, 4, 5, 6, 7, 8, 10, 11}
	rules := DefaultRules()

	want := BuildQueue(reduceBacklog(t, tasks, scope, open), &rules)
	require.Len(t, want, len(tasks))
	assert.Equal(t, []int{2, 6, 4, 1, 3, 5, 7, 8, 10}, numbers(want))

	rng := rand.New(rand.NewPCG(6, 6)) //nolint:gosec // a fixed, reproducible order is the point

	for range 50 {
		tasks := shuffled(rng, tasks)
		scope := shuffled(rng, scope)
		open := shuffled(rng, open)

		got := BuildQueue(reduceBacklog(t, tasks, scope, open), &rules)

		require.Equal(t, want, got)
	}
}

// reduceBacklog reduces one task_observed event per task, in the given order, and a backlog_observed event with
// scope and open, and returns the resulting backlog.
func reduceBacklog(t *testing.T, tasks []TaskObserved, scope, open []int) *Backlog {
	t.Helper()

	var s State

	seq := uint64(0)

	apply := func(typ EventType, payload any) {
		raw, err := json.Marshal(payload)
		require.NoError(t, err)

		seq++

		s, _, err = Reduce(s, event(seq, typ, startTime, string(raw)))
		require.NoError(t, err)
	}

	for i := range tasks {
		apply(EventTaskObserved, &tasks[i])
	}

	apply(EventBacklogObserved, BacklogObserved{Repo: "o/r", Viewer: "me", OpenIssues: open, Tasks: scope})

	return &s.Backlog
}

// shuffled returns a shuffled copy of list.
func shuffled[T any](rng *rand.Rand, list []T) []T {
	out := append([]T(nil), list...)
	rng.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })

	return out
}

// numbers returns the issue numbers of items, in order.
func numbers(items []QueueItem) []int {
	out := make([]int, 0, len(items))

	for i := range items {
		out = append(out, items[i].Number)
	}

	return out
}

func TestStatuses(t *testing.T) {
	assert.Equal(t, []Status{
		"skipped", "has-pr", "assigned", "tracking", "needs-triage", "needs-review", "blocked", "ready",
	}, Statuses())
}

// A follow-up is ready whatever its source does, and the queue tells whether its body names the source.
func TestBuildQueue_SourceNamed(t *testing.T) {
	label := []string{"follow-up"}
	b := backlogOf([]int{1, 2, 3, 4},
		TaskObserved{Number: 1},
		TaskObserved{Number: 2, Labels: label, Body: "<!-- follow-up-of: #1 -->"},
		TaskObserved{Number: 3, Labels: label, Body: "Like #1."},
		TaskObserved{Number: 4, Body: "Follow-up of #1"},
	)
	rules := DefaultRules()

	type source struct {
		number int
		named  bool
	}

	got := make(map[int]source)

	for _, item := range BuildQueue(b, &rules) {
		assert.Equal(t, StatusReady, item.Status)

		got[item.Number] = source{number: item.Source, named: item.SourceNamed}
	}

	assert.Equal(t, map[int]source{1: {}, 2: {number: 1, named: true}, 3: {number: 1}, 4: {}}, got)
}
