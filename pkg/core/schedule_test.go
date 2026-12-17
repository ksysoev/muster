package core

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withPR is a worker for issue that reported a pull request, last seen in state pr.
func withPR(issue int, pr PullRequestState) Worker {
	return Worker{
		Issue: issue, ID: "aaaa", Phase: PhaseFinished, PullRequest: pr,
		Result: &WorkerFinished{Issue: issue, Status: ResultPROpen, PRURL: "https://x/1"},
	}
}

// queueState is a started run with these issues in scope, all of them open, observed at finishTime.
func queueState(tasks ...TaskObserved) State {
	s := startedState()
	s.Backlog = Backlog{Repo: "o/r", Viewer: "me", Tasks: make(map[int]TaskObserved), ObservedAt: finishTime, Observed: true}

	for i := range tasks {
		s.Backlog.Tasks[tasks[i].Number] = tasks[i]
		s.Backlog.Scope = append(s.Backlog.Scope, tasks[i].Number)
		s.Backlog.OpenIssues = append(s.Backlog.OpenIssues, tasks[i].Number)
	}

	return s
}

// blockedBy is an issue blocked by open issues of o/r.
func blockedBy(issue int, blockers ...int) TaskObserved {
	t := TaskObserved{Number: issue}
	for _, n := range blockers {
		t.BlockedBy = append(t.BlockedBy, IssueRef{Repo: "o/r", Number: n, Open: true})
	}

	return t
}

func TestRemaining(t *testing.T) {
	workers := func(ws ...Worker) map[int]Worker {
		m := make(map[int]Worker)
		for i := range ws {
			m[ws[i].Issue] = ws[i]
		}

		return m
	}
	merged := func(issue int, ago time.Duration) Worker {
		w := withPR(issue, PullRequestMerged)
		w.MergedAt = finishTime.Add(-ago)

		return w
	}
	cleaning := withPR(1, PullRequestOpen)
	cleaning.Cleanup = CleanupRemove

	sentBack := withPR(1, PullRequestOpen)
	sentBack.Phase = PhaseWorking

	one, two := TaskObserved{Number: 1}, blockedBy(2, 1)
	hasPR := TaskObserved{Number: 1, ClosingPRs: []PullRef{{Number: 40, Open: true}}}

	tests := []struct {
		workers map[int]Worker
		name    string
		want    Activity
		tasks   []TaskObserved
	}{
		{name: "nothing at all"},
		{name: "ready", tasks: []TaskObserved{one}, want: ActivityReady},

		{name: "worker starting", workers: workers(Worker{Issue: 1, Phase: PhaseStarting}), want: ActivityWorker},
		{name: "worker working", workers: workers(Worker{Issue: 1, Phase: PhaseWorking}), want: ActivityWorker},
		{name: "worker idle", workers: workers(Worker{Issue: 1, Phase: PhaseIdle}), want: ActivityWorker},
		{name: "worker waits for the user", workers: workers(Worker{Issue: 1, Phase: PhaseBlocked}), want: ActivityWorker},
		{name: "pull request sent back", tasks: []TaskObserved{hasPR}, workers: workers(sentBack), want: ActivityWorker},
		{name: "worker put away", tasks: []TaskObserved{hasPR}, workers: workers(cleaning), want: ActivityCleanup},

		{
			name: "pull request open", tasks: []TaskObserved{hasPR}, workers: workers(withPR(1, PullRequestOpen)),
			want: ActivityPullRequest,
		},
		{name: "pull request not checked yet", workers: workers(withPR(1, "")), want: ActivityPullRequest},
		{name: "pull request unreadable", workers: workers(withPR(1, PullRequestUnknown)), want: ActivityPullRequest},
		{name: "no such pull request", tasks: []TaskObserved{one}, workers: workers(withPR(1, PullRequestNone))},
		{
			name: "no such pull request, but the issue has another", tasks: []TaskObserved{hasPR},
			workers: workers(withPR(1, PullRequestNone)), want: ActivityPullRequest,
		},
		{
			name: "failed, but the issue has a pull request", tasks: []TaskObserved{hasPR, two},
			workers: workers(Worker{Issue: 1, Phase: PhaseFinished, Result: &WorkerFinished{Status: ResultFailed}}),
			want:    ActivityPullRequest,
		},
		{
			name: "not started, as the issue had a worktree and a pull request before", tasks: []TaskObserved{hasPR, two},
			workers: workers(Worker{Issue: 1, Phase: PhaseStartFailed, StartFailure: StartFailedWorktreeExists}),
		},
		{name: "pull request merged", workers: workers(merged(1, 0))},
		{name: "pull request closed", tasks: []TaskObserved{one}, workers: workers(withPR(1, PullRequestClosed))},
		{
			name: "session gone, but the issue has a pull request", tasks: []TaskObserved{hasPR},
			workers: workers(Worker{Issue: 1, Phase: PhaseEnded, EndState: EndGone}), want: ActivityPullRequest,
		},
		{
			name: "blocked by an issue with an open pull request", tasks: []TaskObserved{hasPR, two},
			workers: workers(withPR(1, PullRequestOpen)), want: ActivityPullRequest,
		},

		{
			name: "blocked by an issue that closes any moment", tasks: []TaskObserved{one, two},
			workers: workers(merged(1, closeGrace-time.Second)), want: ActivityBlocked,
		},
		{
			name: "blocked by issues of this run only, one after the other", tasks: []TaskObserved{one, two, blockedBy(3, 1, 2)},
			workers: workers(merged(1, 0), Worker{Issue: 2, Phase: PhaseStartFailed}), want: ActivityClosing,
		},
		{
			name: "blocked by a chain that moves", tasks: []TaskObserved{one, two, blockedBy(3, 2)},
			workers: workers(merged(1, 0)), want: ActivityBlocked,
		},

		{
			name: "blocked by an issue that stays open after its merge", tasks: []TaskObserved{one, two},
			workers: workers(merged(1, closeGrace)),
		},
		{
			name: "blocked by a failed issue", tasks: []TaskObserved{one, two},
			workers: workers(Worker{Issue: 1, Phase: PhaseFinished, Result: &WorkerFinished{Status: ResultFailed}}),
		},
		{
			name: "blocked by a stopped issue", tasks: []TaskObserved{one, two},
			workers: workers(Worker{Issue: 1, Phase: PhaseFinished, Result: &WorkerFinished{Status: ResultStopped}}),
		},
		{
			name: "blocked by an issue whose worker ended", tasks: []TaskObserved{one, two},
			workers: workers(Worker{Issue: 1, Phase: PhaseEnded}),
		},
		{
			name: "blocked by an issue whose pull request was closed", tasks: []TaskObserved{one, two},
			workers: workers(withPR(1, PullRequestClosed)),
		},
		{
			name: "blocked by an issue that could not be started", tasks: []TaskObserved{one, two},
			workers: workers(Worker{Issue: 1, Phase: PhaseStartFailed, StartFailure: StartFailedWorktreeExists}),
		},
		{name: "blocked by an issue with somebody's pull request", tasks: []TaskObserved{hasPR, two}},
		{name: "blocked by an issue of someone else", tasks: []TaskObserved{{Number: 1, Assignees: []string{"you"}}, two}},
		{name: "blocked by a skipped issue", tasks: []TaskObserved{{Number: 1, Labels: []string{"wontfix"}}, two}},
		{name: "blocked by a tracking issue", tasks: []TaskObserved{{Number: 1, Labels: []string{"epic"}}, two}},
		{name: "blocked by an issue that needs triage", tasks: []TaskObserved{{Number: 1, Labels: []string{"needs-triage"}}, two}},
		{name: "blocked by an issue that needs review", tasks: []TaskObserved{{Number: 1, Labels: []string{"needs-review"}}, two}},
		{name: "blocked by an issue outside the queue", tasks: []TaskObserved{blockedBy(2, 9)}},
		{
			name:  "blocked by an issue of another repository",
			tasks: []TaskObserved{{Number: 2, BlockedBy: []IssueRef{{Repo: "o/x", Number: 1, Open: true}}}},
		},
		{
			name:  "blocked by one issue that moves and one that does not",
			tasks: []TaskObserved{one, blockedBy(2, 1, 9)}, workers: workers(merged(1, 0)), want: ActivityClosing,
		},
		{name: "blocked by each other", tasks: []TaskObserved{blockedBy(1, 3), two, blockedBy(3, 2)}},
		{name: "needs triage", tasks: []TaskObserved{{Number: 1, Labels: []string{"needs-triage"}}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := queueState(tt.tasks...)
			s.Workers = tt.workers

			assert.Equal(t, tt.want, Remaining(&s))
		})
	}
}

// The pull request of a worker that ended without reporting it is only seen in the backlog. When it is gone from there it
// may have been merged, so the issue gets the same time to close.
func TestReduce_PullRequestOfEndedWorkerGone(t *testing.T) {
	s := queueState(TaskObserved{Number: 1, ClosingPRs: []PullRef{{Number: 40, Open: true}}}, blockedBy(2, 1))
	s.Workers = map[int]Worker{1: {Issue: 1, Phase: PhaseEnded, EndState: EndGone}}
	require.Equal(t, ActivityPullRequest, Remaining(&s))

	read := func(at time.Time) []Command {
		var (
			cmds []Command
			err  error
		)

		s, _, err = Reduce(s, event(9, EventTaskObserved, at, `{"number":1,"closing_prs":[{"number":40,"open":false}]}`))
		require.NoError(t, err)

		s, cmds, err = Reduce(s, event(10, EventBacklogObserved, at,
			`{"repo":"o/r","viewer":"me","open_issues":[1,2],"tasks":[1,2],"unchanged":[2]}`))
		require.NoError(t, err)

		return cmds
	}

	assert.Empty(t, read(finishTime))
	assert.Equal(t, ActivityBlocked, Remaining(&s))

	cmds := read(finishTime.Add(closeGrace))
	require.Len(t, cmds, 1)
	assert.Equal(t, "finish_run", cmds[0].ID)
}

// A pull request that was closed and not merged closes no issue, so nothing is waited for, unless it is opened again.
func TestReduce_PullRequestClosedThenGone(t *testing.T) {
	open := TaskObserved{Number: 1, ClosingPRs: []PullRef{{Number: 40, Open: true}}}
	s := queueState(open, blockedBy(2, 1))
	s.Workers = map[int]Worker{1: withPR(1, PullRequestOpen)}

	reduce := func(typ EventType, payload string) {
		var err error

		s, _, err = Reduce(s, event(9, typ, finishTime, payload))
		require.NoError(t, err)
	}
	closing := `{"repo":"o/r","viewer":"me","open_issues":[1,2],"tasks":[1,2],"unchanged":[2]}`

	reduce(EventPullRequestObserved, `{"issue":1,"state":"closed"}`)
	reduce(EventTaskObserved, `{"number":1}`)
	reduce(EventBacklogObserved, closing)
	assert.Equal(t, ActivityNone, Remaining(&s))

	reduce(EventTaskObserved, `{"number":1,"closing_prs":[{"number":40,"open":true}]}`)
	reduce(EventBacklogObserved, closing)
	assert.Equal(t, ActivityPullRequest, Remaining(&s))

	reduce(EventTaskObserved, `{"number":1}`)
	reduce(EventBacklogObserved, closing)
	assert.Equal(t, ActivityBlocked, Remaining(&s))
}

func TestWaitingPRs(t *testing.T) {
	s := queueState(
		TaskObserved{Number: 1, ClosingPRs: []PullRef{{Number: 40, Open: true}}},
		TaskObserved{Number: 3, ClosingPRs: []PullRef{{Number: 41, Open: true}}},
	)
	s.Workers = map[int]Worker{
		1: withPR(1, PullRequestOpen), 2: withPR(2, PullRequestMerged), 3: {Issue: 3, Phase: PhaseEnded},
		4: withPR(4, PullRequestUnknown), 5: {Issue: 5, Phase: PhaseWorking},
	}

	assert.Equal(t, []WaitingPR{
		{Issue: 1, PullRequest: "https://x/1"}, {Issue: 3, PullRequest: "#41", ByUser: true}, {Issue: 4, PullRequest: "https://x/1"},
	}, WaitingPRs(&s))
}

func TestLeft(t *testing.T) {
	s := queueState(
		TaskObserved{Number: 1}, blockedBy(2, 1), TaskObserved{Number: 3, Labels: []string{"needs-triage"}},
		TaskObserved{Number: 4, Labels: []string{"wontfix"}}, TaskObserved{Number: 5},
	)
	s.Workers = map[int]Worker{1: {Issue: 1, Phase: PhaseEnded}, 5: {Issue: 5, Phase: PhaseStartFailed}}

	left := Left(&s)

	numbers := make([]int, 0, len(left))
	for i := range left {
		numbers = append(numbers, left[i].Number)
	}

	assert.Equal(t, []int{2, 3, 5}, numbers)
}

// One event after the other fills the slots in queue order, and an issue that a merge unblocks takes its turn.
func TestReduce_FillsSlotsInQueueOrder(t *testing.T) {
	s := queueState(TaskObserved{Number: 5}, TaskObserved{Number: 3}, TaskObserved{Number: 4}, TaskObserved{Number: 6})
	s.Run.Config.Parallel = 3

	var started []string

	cmds, err := decide(&s)
	require.NoError(t, err)

	for len(cmds) > 0 {
		require.Len(t, cmds, 1)
		started = append(started, cmds[0].ID)

		issue := cmds[0].ID[len("start_worker/"):]

		s, cmds, err = Reduce(s, event(9, EventWorkerStarting, finishTime, `{"issue":`+issue+`}`))
		require.NoError(t, err)
		assert.Empty(t, cmds, "one start at a time")

		s, cmds, err = Reduce(s, event(10, EventWorkerStarted, finishTime, `{"issue":`+issue+`,"id":"id-`+issue+`"}`))
		require.NoError(t, err)
	}

	assert.Equal(t, []string{"start_worker/3", "start_worker/4", "start_worker/5"}, started)

	s, cmds, err = Reduce(s, event(11, EventWorkerFinished, finishTime, `{"issue":4,"id":"id-4","status":"stopped"}`))
	require.NoError(t, err)
	assert.Empty(t, cmds, "the backlog is read again first")

	_, cmds, err = Reduce(s, event(12, EventBacklogObserved, finishTime,
		`{"repo":"o/r","viewer":"me","open_issues":[3,4,5,6],"tasks":[3,4,5,6],"unchanged":[3,4,5,6]}`))
	require.NoError(t, err)
	require.Len(t, cmds, 1)
	assert.Equal(t, "start_worker/6", cmds[0].ID)
}
