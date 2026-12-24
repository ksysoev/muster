package core

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	startTime  = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	finishTime = time.Date(2026, 12, 17, 11, 30, 0, 0, time.UTC)
)

func event(seq uint64, typ EventType, at time.Time, payload string) Event {
	return Event{Version: SchemaVersion, Seq: seq, Time: at, Type: typ, Payload: json.RawMessage(payload)}
}

func startedState() State {
	return State{Run: Run{Started: true, StartedAt: startTime, Config: RunConfig{Repo: "o/r"}}}
}

var dueTime = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

// pendingOf is the pending list of a read that observed the issues nums, in that order, with their facts in tasks.
func pendingOf(tasks map[int]TaskObserved, nums ...int) *PendingTasks {
	var l *PendingTasks

	for _, n := range nums {
		t, ok := tasks[n]
		if !ok {
			t = TaskObserved{Number: n}
		}

		l = l.add(&t)
	}

	return l
}

// pendingNumbers returns the numbers of the issues in the pending list of s, in ascending order.
func pendingNumbers(s State) []int { //nolint:gocritic // hugeParam: tests pass states by value
	return slices.Sorted(maps.Keys(s.Backlog.Pending.latest()))
}

// observedState is a backlog of o/r with issues 1 and 2 in scope, observed at startTime.
func observedState() State {
	return State{Backlog: Backlog{
		Repo: "o/r", Viewer: "me", OpenIssues: []int{1, 2, 3}, Scope: []int{1, 2},
		Tasks:      map[int]TaskObserved{1: {Number: 1, Title: "One"}, 2: {Number: 2, Title: "Two"}},
		ObservedAt: startTime, Observed: true,
	}}
}

// readingState is observedState in the middle of a new read that has observed issues 1 and 2 again.
func readingState() State {
	s := observedState()
	s.Backlog.Pending = pendingOf(s.Backlog.Tasks, 1, 2)

	return s
}

// observedStale is observedState, which may have changed since, after issue 2 was observed again.
func observedStale() State {
	s := observedState()
	s.Backlog.Pending = pendingOf(s.Backlog.Tasks, 2)
	s.Backlog.Stale = true

	return s
}

func TestReduce(t *testing.T) {
	rounds := 2

	tests := []struct {
		name    string
		wantErr string
		event   Event
		want    State
		in      State
	}{
		{
			name: "run started",
			event: event(1, EventRunStarted, startTime,
				`{"config":{"repo":"o/r","milestone":"v1","parallel":3,"rounds":2,"update_every":10,"idle_exit":5,"permission_mode":"auto","no_merge":true}}`),
			want: State{Run: Run{Started: true, StartedAt: startTime, Config: RunConfig{
				Repo: "o/r", Milestone: "v1", Parallel: 3, Rounds: &rounds, UpdateEvery: 10, IdleExit: 5,
				PermissionMode: "auto", NoMerge: true,
			}}},
		},
		{
			name:  "run started ignores unknown payload fields",
			event: event(1, EventRunStarted, startTime, `{"config":{"repo":"o/r"},"extra":1}`),
			want:  startedState(),
		},
		{
			name:  "run finished",
			in:    startedState(),
			event: event(2, EventRunFinished, finishTime, `{"reason":"done"}`),
			want: State{Run: Run{
				Started: true, StartedAt: startTime, Config: RunConfig{Repo: "o/r"},
				Finished: true, FinishedAt: finishTime, FinishReason: "done",
			}},
		},
		{
			name:  "run finished without reason",
			in:    startedState(),
			event: event(2, EventRunFinished, finishTime, `{}`),
			want: State{Run: Run{
				Started: true, StartedAt: startTime, Config: RunConfig{Repo: "o/r"}, Finished: true, FinishedAt: finishTime,
			}},
		},
		{
			name:    "finish before start",
			event:   event(1, EventRunFinished, finishTime, `{}`),
			wantErr: "run_finished (seq 1): run not started",
		},
		{
			name:    "double start",
			in:      startedState(),
			event:   event(2, EventRunStarted, finishTime, `{"config":{}}`),
			wantErr: "run_started (seq 2): run already started",
		},
		{
			name: "double finish",
			in: State{Run: Run{
				Started: true, StartedAt: startTime, Finished: true, FinishedAt: finishTime,
			}},
			event:   event(3, EventRunFinished, finishTime, `{}`),
			wantErr: "run_finished (seq 3): run already finished",
		},
		{
			name:    "unknown type",
			event:   event(4, "task_exploded", startTime, `{}`),
			wantErr: `unknown event type "task_exploded"`,
		},
		{
			name:    "bad payload",
			event:   event(1, EventRunStarted, startTime, `{"config":{"parallel":"many"}}`),
			wantErr: "run_started (seq 1): bad payload",
		},
		{
			name:    "missing payload",
			in:      startedState(),
			event:   event(2, EventRunFinished, finishTime, ``),
			wantErr: "run_finished (seq 2): bad payload",
		},
		{
			name: "task observed without a run",
			event: event(1, EventTaskObserved, startTime,
				`{"number":7,"title":"Seven","body":"Blocked by: #6","labels":["bug"],"assignees":["me"],`+
					`"milestone":{"title":"v1","due_on":"2027-01-01T00:00:00Z"},"open_sub_issues":2,`+
					`"blocked_by":[{"repo":"o/r","number":6,"open":true}],"closing_prs":[{"number":9,"open":false}]}`),
			want: State{Backlog: Backlog{Pending: (*PendingTasks)(nil).add(&TaskObserved{
				Number: 7, Title: "Seven", Body: "Blocked by: #6", Labels: []string{"bug"}, Assignees: []string{"me"},
				Milestone: &Milestone{Title: "v1", DueOn: &dueTime}, OpenSubIssues: 2,
				BlockedBy:  []IssueRef{{Repo: "o/r", Number: 6, Open: true}},
				ClosingPRs: []PullRef{{Number: 9}},
			})}},
		},
		{
			name:  "task observed again waits for the read to end",
			in:    observedState(),
			event: event(4, EventTaskObserved, finishTime, `{"number":1,"title":"One, renamed"}`),
			want: State{Backlog: Backlog{
				Repo: "o/r", Viewer: "me", OpenIssues: []int{1, 2, 3}, Scope: []int{1, 2},
				Tasks:      map[int]TaskObserved{1: {Number: 1, Title: "One"}, 2: {Number: 2, Title: "Two"}},
				ObservedAt: startTime, Observed: true,
				Pending: (*PendingTasks)(nil).add(&TaskObserved{Number: 1, Title: "One, renamed"}),
			}},
		},
		{
			name:  "task observed twice in one read is pending once",
			in:    readingState(),
			event: event(4, EventTaskObserved, finishTime, `{"number":1,"title":"One"}`),
			want: func() State {
				s := observedState()
				s.Backlog.Pending = pendingOf(s.Backlog.Tasks, 1, 2, 1)

				return s
			}(),
		},
		{
			name:    "task observed with no number",
			event:   event(1, EventTaskObserved, startTime, `{"title":"none"}`),
			wantErr: "task_observed (seq 1): invalid issue number 0",
		},
		{
			name:    "task observed with bad payload",
			event:   event(1, EventTaskObserved, startTime, `{"number":"seven"}`),
			wantErr: "task_observed (seq 1): bad payload",
		},
		{
			name: "backlog observed",
			in: State{Backlog: Backlog{Tasks: map[int]TaskObserved{
				1: {Number: 1, Title: "One"}, 2: {Number: 2, Title: "Two"},
			}, Pending: pendingOf(map[int]TaskObserved{
				1: {Number: 1, Title: "One"}, 2: {Number: 2, Title: "Two"},
			}, 2, 1)}},
			event: event(3, EventBacklogObserved, startTime,
				`{"repo":"o/r","milestone":"v1","viewer":"me","open_issues":[1,2,3],"tasks":[1,2]}`),
			want: State{Backlog: Backlog{
				Repo: "o/r", Milestone: "v1", Viewer: "me", OpenIssues: []int{1, 2, 3}, Scope: []int{1, 2},
				Tasks:      map[int]TaskObserved{1: {Number: 1, Title: "One"}, 2: {Number: 2, Title: "Two"}},
				ObservedAt: startTime, Observed: true,
			}},
		},
		{
			name: "backlog observed drops issues out of scope",
			in:   readingState(),
			event: event(4, EventBacklogObserved, finishTime,
				`{"repo":"o/r","viewer":"me","open_issues":[2,3],"tasks":[2]}`),
			want: State{Backlog: Backlog{
				Repo: "o/r", Viewer: "me", OpenIssues: []int{2, 3}, Scope: []int{2},
				Tasks:      map[int]TaskObserved{2: {Number: 2, Title: "Two"}},
				ObservedAt: finishTime, Observed: true,
			}},
		},
		{
			name: "backlog observed with nothing in scope",
			in:   observedState(),
			event: event(4, EventBacklogObserved, finishTime,
				`{"repo":"o/r","viewer":"me","open_issues":[],"tasks":[]}`),
			want: State{Backlog: Backlog{
				Repo: "o/r", Viewer: "me", OpenIssues: []int{}, Scope: []int{}, Tasks: map[int]TaskObserved{},
				ObservedAt: finishTime, Observed: true,
			}},
		},
		{
			name:    "backlog observed names a task not observed",
			in:      readingState(),
			event:   event(4, EventBacklogObserved, finishTime, `{"repo":"o/r","tasks":[1,5]}`),
			wantErr: "backlog_observed (seq 4): task #5 not observed in this read",
		},
		{
			name:    "backlog observed names a task from an earlier read only",
			in:      observedState(),
			event:   event(4, EventBacklogObserved, finishTime, `{"repo":"o/r","tasks":[1]}`),
			wantErr: "backlog_observed (seq 4): task #1 not observed in this read",
		},
		{
			name: "backlog observed with an unchanged task",
			in:   observedStale(),
			event: event(4, EventBacklogObserved, finishTime,
				`{"repo":"o/r","viewer":"me","open_issues":[1,2,3],"tasks":[1,2],"unchanged":[1]}`),
			want: State{Backlog: Backlog{
				Repo: "o/r", Viewer: "me", OpenIssues: []int{1, 2, 3}, Scope: []int{1, 2},
				Tasks:      map[int]TaskObserved{1: {Number: 1, Title: "One"}, 2: {Number: 2, Title: "Two"}},
				ObservedAt: finishTime, Observed: true,
			}},
		},
		{
			name:    "backlog observed with an unchanged task that is not known",
			in:      observedState(),
			event:   event(4, EventBacklogObserved, finishTime, `{"repo":"o/r","tasks":[5],"unchanged":[5]}`),
			wantErr: "backlog_observed (seq 4): task #5 not observed in this read",
		},
		{
			name:    "backlog observed with bad payload",
			event:   event(1, EventBacklogObserved, startTime, `{"tasks":"all"}`),
			wantErr: "backlog_observed (seq 1): bad payload",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, cmds, err := Reduce(tt.in, tt.event)

			assert.Empty(t, cmds)

			if tt.wantErr != "" {
				require.ErrorIs(t, err, ErrInvalidEvent)
				require.ErrorContains(t, err, tt.wantErr)
				assert.Equal(t, tt.in, got, "state must be unchanged on error")

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestReduce_DoesNotModifyInput(t *testing.T) {
	in := startedState()
	before := in

	out, _, err := Reduce(in, event(2, EventRunFinished, finishTime, `{"reason":"done"}`))

	require.NoError(t, err)
	assert.Equal(t, before, in)
	assert.True(t, out.Run.Finished)
}

func TestReduce_DoesNotModifyInputBacklog(t *testing.T) {
	tests := []struct {
		name  string
		event Event
	}{
		{name: "task observed", event: event(4, EventTaskObserved, finishTime, `{"number":3,"title":"Three"}`)},
		{name: "task observed again", event: event(4, EventTaskObserved, finishTime, `{"number":1,"title":"New"}`)},
		{
			name: "backlog observed",
			event: event(4, EventBacklogObserved, finishTime,
				`{"repo":"o/r","viewer":"you","open_issues":[2],"tasks":[2]}`),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := readingState()
			before := readingState()

			out, _, err := Reduce(in, tt.event)

			require.NoError(t, err)
			assert.Equal(t, before, in)
			assert.NotEqual(t, before, out)
		})
	}
}

func TestReduce_SameInputSameOutput(t *testing.T) {
	e := event(1, EventRunStarted, startTime, `{"config":{"repo":"o/r","parallel":2}}`)

	first, firstCmds, firstErr := Reduce(State{}, e)
	second, secondCmds, secondErr := Reduce(State{}, e)

	require.NoError(t, firstErr)
	require.NoError(t, secondErr)
	assert.Equal(t, first, second)
	assert.Equal(t, firstCmds, secondCmds)
}

// TestCore_NoIOClockOrRandomness guards the purity of core: no non-test file may import packages that do I/O or
// produce randomness, or read the wall clock.
func TestCore_NoIOClockOrRandomness(t *testing.T) {
	forbidden := []string{
		"os", "os/exec", "io/fs", "net", "net/http", "math/rand", "math/rand/v2", "crypto/rand", "syscall", "log", "log/slog",
	}

	files, err := filepath.Glob("*.go")
	require.NoError(t, err)

	fset := token.NewFileSet()

	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}

		src, err := os.ReadFile(name)
		require.NoError(t, err)

		f, err := parser.ParseFile(fset, name, src, parser.ImportsOnly|parser.ParseComments)
		require.NoError(t, err)

		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			assert.NotContains(t, forbidden, path, "%s imports %s", name, path)
		}

		full, err := parser.ParseFile(fset, name, src, 0)
		require.NoError(t, err)

		ast.Inspect(full, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}

			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "time" {
				assert.NotContains(t, []string{"Now", "Since", "Until", "Sleep", "After", "Tick", "NewTimer", "NewTicker"},
					sel.Sel.Name, "%s calls time.%s", name, sel.Sel.Name)
			}

			return true
		})
	}
}

// The checkout a run is bound to is part of its configuration: a start records it, a resume replaces it, and a log that
// has none is read as unbound.
func TestReduce_RunCheckout(t *testing.T) {
	s, _, err := Reduce(State{}, event(1, EventRunStarted, startTime, `{"config":{"repo":"o/r","checkout":"/a"}}`))

	require.NoError(t, err)
	assert.Equal(t, "/a", s.Run.Config.Checkout)

	s, _, err = Reduce(s, event(2, EventRunResumed, finishTime, `{"config":{"repo":"o/r","checkout":"/b"}}`))

	require.NoError(t, err)
	assert.Equal(t, "/b", s.Run.Config.Checkout)

	s, _, err = Reduce(State{}, event(1, EventRunStarted, startTime, `{"config":{"repo":"o/r"}}`))

	require.NoError(t, err)
	assert.Empty(t, s.Run.Config.Checkout)
}
