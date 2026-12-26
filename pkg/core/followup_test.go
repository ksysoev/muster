package core

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// followUpOf is a follow-up whose body names source as the issue it came from.
func followUpOf(issue, source int) TaskObserved {
	return TaskObserved{Number: issue, Labels: []string{"follow-up"}, Body: "<!-- follow-up-of: " + issueRef(source) + " -->"}
}

// A follow-up is held back while its source has an active worker or an open pull request, and only then. Another ready
// issue starts before it.
func TestHeldFollowUps(t *testing.T) {
	one, hasPR := TaskObserved{Number: 1}, TaskObserved{Number: 1, ClosingPRs: []PullRef{{Number: 40, Open: true}}}
	result := func(status ResultStatus) *WorkerFinished { return &WorkerFinished{Issue: 1, Status: status} }

	gaveUp := func(pr PullRequestState) *Worker {
		w := withPR(1, pr)
		w.Fix.GaveUp = VerdictRed

		return &w
	}
	sentBack := &Worker{Issue: 1, Phase: PhaseEnded, Fix: Fix{GaveUp: GaveUpEnded, URL: "https://x/1"}}

	unfixed := &Worker{Issue: 1, Phase: PhaseEnded, Fix: Fix{URL: "https://x/1"}}

	tests := []struct {
		worker *Worker // of issue 1
		name   string
		want   Activity // while the follow-up is all that is left
		source TaskObserved
		held   bool
	}{
		{name: "no worker", source: hasPR, want: ActivityReady},
		{name: "not started", source: one, worker: &Worker{Issue: 1, Phase: PhaseStartFailed}, want: ActivityReady},

		{name: "starting", source: one, worker: &Worker{Issue: 1, Phase: PhaseStarting}, held: true, want: ActivityWorker},
		{name: "working", source: one, worker: &Worker{Issue: 1, Phase: PhaseWorking}, held: true, want: ActivityWorker},
		{name: "waits for the user", source: one, worker: &Worker{Issue: 1, Phase: PhaseBlocked}, held: true, want: ActivityWorker},

		{name: "open", source: hasPR, worker: new(withPR(1, PullRequestOpen)), held: true, want: ActivityPullRequest},
		{name: "not looked at", source: one, worker: new(withPR(1, "")), held: true, want: ActivityPullRequest},
		{name: "unreadable", source: one, worker: new(withPR(1, PullRequestUnknown)), held: true, want: ActivityPullRequest},
		{name: "merged", source: one, worker: new(withPR(1, PullRequestMerged)), want: ActivityReady},
		{name: "merged, not shown yet", source: hasPR, worker: new(withPR(1, PullRequestMerged)), want: ActivityReady},
		{name: "closed", source: one, worker: new(withPR(1, PullRequestClosed)), want: ActivityReady},
		{name: "not the worker's", source: one, worker: new(withPR(1, PullRequestNone)), want: ActivityReady},

		{name: "ended", source: one, worker: &Worker{Issue: 1, Phase: PhaseEnded}, want: ActivityReady},
		{name: "stopped", source: one, worker: &Worker{Issue: 1, Phase: PhaseFinished, Result: result(ResultStopped)}, want: ActivityReady},
		{
			name: "ended, but the issue has a pull request", source: hasPR, worker: &Worker{Issue: 1, Phase: PhaseEnded},
			held: true, want: ActivityPullRequest,
		},
		{
			name: "failed, but the issue has a pull request", source: hasPR,
			worker: &Worker{Issue: 1, Phase: PhaseFinished, Result: result(ResultFailed)}, held: true, want: ActivityPullRequest,
		},

		{name: "given up on", source: hasPR, worker: gaveUp(PullRequestOpen), held: true, want: ActivityPullRequest},
		{name: "given up on, not looked at", source: one, worker: sentBack, held: true, want: ActivityPullRequest},
		{name: "sent back, then ended without merging", source: one, worker: unfixed, held: true, want: ActivityPullRequest},
		{name: "given up on, then merged", source: one, worker: gaveUp(PullRequestMerged), want: ActivityReady},
		{name: "given up on, then closed", source: one, worker: gaveUp(PullRequestClosed), want: ActivityReady},
		{name: "given up on, then gone", source: one, worker: gaveUp(PullRequestNone), want: ActivityReady},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := queueState(tt.source, followUpOf(2, 1), TaskObserved{Number: 3})
			s.Run.Config.Parallel = 2

			next := 2
			if tt.held {
				next = 3
			}

			if tt.worker != nil {
				s.Workers = map[int]Worker{1: *tt.worker}
			}

			cmds, err := decide(&s)
			require.NoError(t, err)
			require.Len(t, cmds, 1)
			assert.Equal(t, "start_worker/"+issueRef(next)[1:], cmds[0].ID)

			var held []HeldFollowUp
			if tt.held {
				held = []HeldFollowUp{{Issue: 2, Source: 1}}
			}

			assert.Equal(t, held, HeldFollowUps(&s))

			// Without issue 3 the run waits for the source and does not end.
			s.Backlog.Scope = []int{1, 2}
			assert.Equal(t, tt.want, Remaining(&s))

			cmds, err = decide(&s)
			require.NoError(t, err)
			assert.Equal(t, tt.held, len(cmds) == 0)
		})
	}
}

// What is no ready follow-up of a named source is not held back.
func TestHeldFollowUps_Others(t *testing.T) {
	guessed := TaskObserved{Number: 2, Labels: []string{"follow-up"}, Body: "Like #1."}
	unlabeled := followUpOf(3, 1)
	unlabeled.Labels = nil
	triage := followUpOf(4, 1)
	triage.Labels = append(triage.Labels, "needs-triage")

	s := queueState(TaskObserved{Number: 1}, guessed, unlabeled, triage, followUpOf(5, 1), followUpOf(6, 1), followUpOf(7, 5))
	s.Workers = map[int]Worker{1: {Issue: 1, Phase: PhaseWorking}, 5: {Issue: 5, Phase: PhaseEnded}}

	assert.Equal(t, []HeldFollowUp{{Issue: 6, Source: 1}}, HeldFollowUps(&s))
}

// The pull request that muster gave up on is looked at only while a follow-up waits for it. It is the user's.
func TestPullRequestsToRead(t *testing.T) {
	w := withPR(1, PullRequestOpen)
	w.Fix.GaveUp = VerdictRed

	s := queueState(TaskObserved{Number: 1}, TaskObserved{Number: 4})
	s.Workers = map[int]Worker{1: w, 4: withPR(4, PullRequestOpen), 5: withPR(5, PullRequestMerged)}

	assert.Equal(t, []int{4}, PullRequestsToRead(&s))

	s.Backlog = queueState(TaskObserved{Number: 1}, followUpOf(2, 1), TaskObserved{Number: 4}).Backlog
	assert.Equal(t, []int{1, 4}, PullRequestsToRead(&s))
	assert.Equal(t, []WaitingPR{
		{Issue: 1, PullRequest: "https://x/1", ByUser: true}, {Issue: 4, PullRequest: "https://x/1"},
	}, WaitingPRs(&s))
}

// A worker files a follow-up, triage accepts it while the worker goes on, and it starts once the pull request is merged,
// also when the run is resumed in between.
func TestFollowUp_StartsAfterTheMerge(t *testing.T) {
	accepted := followUpOf(3, 1)
	filed := followUpOf(3, 1)
	filed.Labels = append(filed.Labels, "needs-triage")

	s, _ := triagingRun(t, TaskObserved{Number: 1})
	s.state.Run.Config.Parallel = 2
	s.do(time.Minute, EventWorkerStarting, WorkerStarting{Issue: 1, Name: "r-1", Worktree: "issue-1"})
	s.do(time.Minute, EventWorkerStarted, WorkerStarted{Issue: 1, ID: "aaaa"})
	assert.Equal(t, []string{"run_triage"}, s.reads(2*time.Minute, TaskObserved{Number: 1}, filed))

	s.judged(3*time.Minute, []int{3}, TriageFinished{Verdicts: []TriageVerdict{accept(3)}})
	s.reads(4*time.Minute, TaskObserved{Number: 1}, filed)
	s.do(4*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 3, Decision: TriageAccept, Outcome: VerdictApplied})

	assert.Empty(t, s.reads(5*time.Minute, TaskObserved{Number: 1}, accepted), "the worker goes on")

	s.do(6*time.Minute, EventWorkerFinished, WorkerFinished{Issue: 1, ID: "aaaa", Status: ResultPROpen, PRURL: "https://x/1"})
	s.do(6*time.Minute, EventPullRequestObserved, PullRequestObserved{Issue: 1, State: PullRequestOpen})
	assert.Empty(t, s.reads(6*time.Minute, TaskObserved{Number: 1}, accepted), "the pull request is open")

	s.do(time.Hour, EventRunResumed, RunResumed{Config: s.state.Run.Config})
	assert.Empty(t, s.reads(time.Hour, TaskObserved{Number: 1}, accepted), "a resumed run holds it back as well")
	assert.Equal(t, []HeldFollowUp{{Issue: 3, Source: 1}}, HeldFollowUps(&s.state))

	s.do(2*time.Hour, EventPullRequestObserved, PullRequestObserved{Issue: 1, State: PullRequestMerged})
	assert.Equal(t, []string{"start_worker/3"}, s.reads(2*time.Hour, accepted))
}

// The user merges the pull request that muster gave up on. The follow-up starts, the item is over and the worker stays.
func TestFollowUp_GaveUpThenMerged(t *testing.T) {
	ended := &Worker{Issue: 1, ID: "aaaa", Phase: PhaseEnded, Fix: Fix{GaveUp: GaveUpEnded, URL: "https://x/1"}, Cleanup: CleanupSkipped}
	reported := withPR(1, PullRequestOpen)
	reported.Fix.GaveUp, reported.Cleanup = VerdictRed, CleanupSkipped

	for name, w := range map[string]*Worker{"reported": &reported, "ended during the fix": ended} {
		t.Run(name, func(t *testing.T) {
			s := &story{t: t, state: queueState(TaskObserved{Number: 1}, followUpOf(2, 1))}
			s.state.Workers = map[int]Worker{1: *w}

			gaveUp := func() bool {
				return slices.ContainsFunc(wantedAttention(&s.state, startTime), func(o AttentionOpened) bool { return o.Kind == AttentionGaveUp })
			}
			assert.True(t, gaveUp())

			s.do(time.Hour, EventPullRequestObserved, PullRequestObserved{Issue: 1, State: PullRequestOpen})
			assert.Equal(t, []int{1}, PullRequestsToRead(&s.state))

			assert.Empty(t, s.do(2*time.Hour, EventPullRequestObserved, PullRequestObserved{Issue: 1, State: PullRequestMerged}))
			assert.False(t, gaveUp(), "nothing is left to do about it")
			assert.Equal(t, CleanupSkipped, s.state.Workers[1].Cleanup)
			assert.Equal(t, startTime.Add(2*time.Hour), s.state.Workers[1].MergedAt)
			assert.Equal(t, []string{"start_worker/2"}, s.reads(2*time.Hour, followUpOf(2, 1)))

			// The issue stays open: the user hears of it, with the pull request.
			s.reads(3*time.Hour, TaskObserved{Number: 1}, followUpOf(2, 1))
			assert.Contains(t, wantedAttention(&s.state, startTime.Add(3*time.Hour)), AttentionOpened{
				Kind: AttentionNotClosed, Issue: 1, Since: startTime.Add(2 * time.Hour), Text: "https://x/1",
			})
		})
	}
}
