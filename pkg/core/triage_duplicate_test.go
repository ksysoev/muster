package core

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func duplicate(issue, original int) TriageVerdict {
	return TriageVerdict{Issue: issue, Decision: TriageDuplicate, Original: original, Reason: "Same crash."}
}

// duplicateRun is a run whose session said that issue 2 is a duplicate of issue 9, and that read the backlog again.
func duplicateRun(t *testing.T) *story {
	t.Helper()

	s, _ := triagingRun(t, untriagedIssue(2), TaskObserved{Number: 9, Labels: []string{"needs-review"}})
	s.judged(2*time.Minute, []int{2}, TriageFinished{Verdicts: []TriageVerdict{duplicate(2, 9)}})
	s.reads(4*time.Minute, untriagedIssue(2), TaskObserved{Number: 9, Labels: []string{"needs-review"}})

	return s
}

// closed records that issue 2 was closed.
func (s *story) closed(at time.Duration) {
	s.t.Helper()
	s.do(at, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageDuplicate, Outcome: VerdictClosedDuplicate})
}

func TestTriage_DuplicateIsClosed(t *testing.T) {
	s := duplicateRun(t)

	p := payload[ApplyVerdict](t, &s.state, "apply_verdict/2")
	assert.Equal(t, "**Triage: duplicate of #9.** Same crash.\n\n"+p.Marker, p.Comment)
	assert.Nil(t, p.AddLabel)
	require.NotNil(t, p.Duplicate)
	assert.Equal(t, DuplicateOf{Original: 9, Marker: p.Duplicate.Marker}, *p.Duplicate, "nothing new for the original")

	s.closed(5 * time.Minute)
	assert.Equal(t, []TriageVerdict{duplicate(2, 9)}, s.state.Triage.Verdicts)

	// GitHub may show it as open without the label for a moment.
	reviewed := TaskObserved{Number: 9, Labels: []string{"needs-review"}}
	assert.NotContains(t, s.reads(6*time.Minute, TaskObserved{Number: 2}, reviewed), "start_worker/2")
	assert.Empty(t, BacklogChanges(&s.state))

	assert.Equal(t, []string{"finish_run"}, s.reads(7*time.Minute, reviewed))
	assert.Empty(t, BacklogChanges(&s.state), "the user was told by the verdict")
	assert.False(t, TriageUnsettled(&s.state))

	// Someone reopens it.
	assert.Contains(t, s.reads(8*time.Minute, TaskObserved{Number: 2}, reviewed), "start_worker/2")
	assert.Contains(t, s.reads(9*time.Minute, untriagedIssue(2), reviewed), "run_triage")
}

// An issue that is reopened before any read showed it closed is taken up again once the lag of GitHub cannot explain it.
func TestTriage_DuplicateReopenedAtOnce(t *testing.T) {
	for name, tt := range map[string]struct {
		want string
		task TaskObserved
	}{
		"with the label":    {task: untriagedIssue(2), want: "run_triage"},
		"without the label": {task: TaskObserved{Number: 2}, want: "start_worker/2"},
	} {
		t.Run(name, func(t *testing.T) {
			s := duplicateRun(t)
			s.closed(5 * time.Minute)
			assert.Empty(t, s.reads(6*time.Minute, tt.task))
			assert.Equal(t, []string{tt.want}, s.reads(5*time.Minute+closeGrace, tt.task))
		})
	}
}

func TestTriage_DuplicateDetailGoesToTheOriginal(t *testing.T) {
	s, _ := triagingRun(t, untriagedIssue(1), untriagedIssue(2))
	v := duplicate(2, 1)
	v.Detail = "Also on Linux, says @ann."
	s.judged(2*time.Minute, []int{1, 2}, TriageFinished{Verdicts: []TriageVerdict{v, accept(1)}})

	accepted := payload[ApplyVerdict](t, &s.state, "apply_verdict/1")
	assert.Equal(t, []string{"apply_verdict/1"}, s.reads(3*time.Minute, untriagedIssue(1), untriagedIssue(2)),
		"the duplicate waits until its original is accepted")

	s.do(4*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 1, Decision: TriageAccept, Outcome: VerdictApplied})
	assert.Equal(t, []string{"apply_verdict/2"}, s.reads(5*time.Minute, TaskObserved{Number: 1}, untriagedIssue(2)),
		"the original's worker is to read the detail")

	p := payload[ApplyVerdict](t, &s.state, "apply_verdict/2")
	assert.Equal(t, "**Triage: #2 is a duplicate of this issue.** What it adds, to be checked and not a requirement: "+
		"Also on Linux, says @\u200bann.\n\n"+p.Duplicate.Marker, p.Duplicate.Comment)
	assert.NotContains(t, accepted.Comment, p.Duplicate.Marker, "the comment of the original's own verdict is another one")
	assert.NotEqual(t, p.Marker, p.Duplicate.Marker)

	s.closed(6 * time.Minute)
	assert.Equal(t, []string{"start_worker/1"}, s.reads(7*time.Minute, TaskObserved{Number: 1}))
}

// A duplicate does not wait for ever for an original whose verdict GitHub refuses.
func TestTriage_DuplicateOfOneThatCannotBeAccepted(t *testing.T) {
	s, _ := triagingRun(t, untriagedIssue(1), untriagedIssue(2))
	s.judged(2*time.Minute, []int{1, 2}, TriageFinished{Verdicts: []TriageVerdict{duplicate(2, 1), accept(1)}})

	var cmds []string

	for i := range MaxApplyTries {
		at := time.Duration(4+2*i) * time.Minute
		s.do(at, EventVerdictFailed, VerdictFailed{Issue: 1, Reason: "HTTP 502"})
		cmds = s.reads(at+time.Minute, untriagedIssue(1), untriagedIssue(2))
	}

	assert.Equal(t, []string{"apply_verdict/2"}, cmds)
}

func TestTriage_DoubtfulDuplicateIsNotClosed(t *testing.T) {
	elsewhere := duplicate(1, 0)
	elsewhere.OriginalText = "o/other#5"

	tests := []struct {
		name     string
		want     string
		verdicts []TriageVerdict
	}{
		{
			name: "itself", verdicts: []TriageVerdict{duplicate(1, 1), accept(2)},
			want: "Which issue is this a duplicate of, if any? Triage named this one itself.",
		},
		{
			name: "of another repository", verdicts: []TriageVerdict{elsewhere, accept(2)},
			want: "Is this a duplicate of o/other#5, which is no issue of this repository?",
		},
		{
			name: "of a duplicate", verdicts: []TriageVerdict{duplicate(1, 2), duplicate(2, 9)},
			want: "Is this a duplicate of #2? Triage took that for a duplicate as well.",
		},
		{
			name: "of each other", verdicts: []TriageVerdict{duplicate(1, 2), duplicate(2, 1)},
			want: "Is this a duplicate of #2? Triage took that for a duplicate as well.",
		},
		{
			name: "of one to review", verdicts: []TriageVerdict{duplicate(1, 2), review(2)},
			want: "Is this a duplicate of #2? That one waits for a decision, too.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := triagingRun(t, untriagedIssue(1), untriagedIssue(2))
			s.judged(2*time.Minute, []int{1, 2}, TriageFinished{Verdicts: tt.verdicts})

			p := payload[ApplyVerdict](t, &s.state, "apply_verdict/1")
			assert.Nil(t, p.Duplicate)
			require.NotNil(t, p.AddLabel)
			assert.Equal(t, "needs-review", p.AddLabel.Name)
			assert.Equal(t, "**Triage: needs review.** "+tt.want+"\n\nSame crash.\n\n"+p.Marker, p.Comment)
		})
	}
}

func TestTriage_OriginalIsNotOpen(t *testing.T) {
	for outcome, want := range map[VerdictOutcome]string{
		VerdictOriginalClosed:  "#9 is closed. Does it really cover this issue?",
		VerdictOriginalMissing: "Which issue is this a duplicate of, if any? Triage named #9, which is no issue of this repository.",
	} {
		t.Run(string(outcome), func(t *testing.T) {
			s := duplicateRun(t)
			before := payload[ApplyVerdict](t, &s.state, "apply_verdict/2").Marker

			s.do(5*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageDuplicate, Outcome: outcome})
			assert.Empty(t, s.state.Triage.Verdicts, "nothing was applied yet")
			assert.Contains(t, s.reads(6*time.Minute, untriagedIssue(2)), "apply_verdict/2")

			p := payload[ApplyVerdict](t, &s.state, "apply_verdict/2")
			assert.Nil(t, p.Duplicate)
			require.NotNil(t, p.AddLabel)
			assert.Contains(t, p.Comment, "**Triage: needs review.** "+want)
			assert.NotEqual(t, before, p.Marker, "the question is asked also when the comment about the duplicate was written")

			s.do(7*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageReview, Outcome: VerdictApplied})
			s.reads(8*time.Minute, TaskObserved{Number: 2, Labels: []string{"needs-review"}})
			assert.Equal(t, []AttentionOpened{{Kind: AttentionNeedsReview, Issue: 2, Why: want}}, issueAttention(&s.state))
		})
	}
}

// An issue that a worker is on is not closed, however the worker came to it.
func TestTriage_DuplicateWithAWorker(t *testing.T) {
	s := duplicateRun(t)
	require.True(t, VerdictWaits(&s.state, 2))

	s.state.Workers = map[int]Worker{2: {Issue: 2, ID: "aaaa0001", Phase: PhaseWorking}}
	assert.False(t, VerdictWaits(&s.state, 2))

	cmds, err := verdictCommands(&s.state)
	require.NoError(t, err)
	assert.Empty(t, cmds)

	s.reads(5*time.Minute, untriagedIssue(2))
	assert.False(t, Triaging(&s.state), "the verdict is dropped")
}

func TestTriage_DuplicateWithAPullRequest(t *testing.T) {
	s := duplicateRun(t)
	withPR := untriagedIssue(2)
	withPR.ClosingPRs = []PullRef{{Number: 40, Open: true}}

	assert.NotContains(t, s.reads(5*time.Minute, withPR), "apply_verdict/2")
	assert.False(t, VerdictWaits(&s.state, 2))
}

// An issue that is closed when the run goes on may have been closed by muster, which could not record it.
func TestTriage_DuplicateResumedAfterTheClose(t *testing.T) {
	resumed := func(t *testing.T) *story {
		t.Helper()

		s := duplicateRun(t)
		s.do(time.Hour, EventRunResumed, RunResumed{Config: s.state.Run.Config})
		assert.Equal(t, []string{"apply_verdict/2"}, s.reads(time.Hour, TaskObserved{Number: 9, Labels: []string{"needs-review"}}))
		assert.Empty(t, BacklogChanges(&s.state), "it is not reported as gone before it is known")

		return s
	}

	t.Run("by muster", func(t *testing.T) {
		s := resumed(t)
		s.closed(time.Hour)

		// Stopped once more before the next read.
		s.do(2*time.Hour, EventRunResumed, RunResumed{Config: s.state.Run.Config})
		assert.Equal(t, []string{"finish_run"}, s.reads(2*time.Hour, TaskObserved{Number: 9, Labels: []string{"needs-review"}}))
		assert.Empty(t, BacklogChanges(&s.state))
	})

	t.Run("by someone else", func(t *testing.T) {
		s := resumed(t)
		s.do(time.Hour, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageDuplicate, Outcome: VerdictLeftAlone})
		s.reads(time.Hour+time.Minute, TaskObserved{Number: 9, Labels: []string{"needs-review"}})
		assert.Equal(t, []IssueChanged{{Kind: ChangeGone, Issue: 2}}, BacklogChanges(&s.state))
	})
}

// Older versions asked a person about every duplicate, and a log of them is read the same way.
func TestTriage_DuplicateOfAnOlderVersion(t *testing.T) {
	s := duplicateRun(t)
	s.do(5*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageDuplicate, Outcome: VerdictApplied})

	require.Len(t, s.state.Triage.Verdicts, 1)
	assert.Equal(t, TriageReview, s.state.Triage.Verdicts[0].Decision)
	assert.Equal(t, "Is this a duplicate of #9?", s.state.triageQuestion(2))
}

// GitHub shows an issue as ready that muster may have closed without recording it. It is looked at before it is started.
func TestTriage_DuplicateIsNotStartedBeforeItIsSettled(t *testing.T) {
	s := duplicateRun(t)
	assert.Equal(t, []string{"apply_verdict/2"}, s.reads(5*time.Minute, TaskObserved{Number: 2}))

	s.do(6*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageDuplicate, Outcome: VerdictLeftAlone})
	assert.Equal(t, []string{"start_worker/2"}, s.reads(7*time.Minute, TaskObserved{Number: 2}))
}

// originalRun is a run whose worker for issue 1 ended as events say after its start, and whose session then said that issue 2
// is a duplicate of issue 1 with a detail.
func originalRun(t *testing.T, detail string, events ...any) *story {
	t.Helper()

	s, _ := triagingRun(t, TaskObserved{Number: 1})
	s.do(time.Minute, EventWorkerStarting, WorkerStarting{Issue: 1, Name: "issue-1", Worktree: "issue-1"})
	s.do(time.Minute, EventWorkerStarted, WorkerStarted{Issue: 1, ID: "aaaa0001"})

	for _, payload := range events {
		switch p := payload.(type) {
		case WorkerFinished:
			s.do(2*time.Minute, EventWorkerFinished, p)
		case PullRequestObserved:
			s.do(2*time.Minute, EventPullRequestObserved, p)
		default:
			require.Failf(t, "unknown payload", "%T", p)
		}
	}

	v := duplicate(2, 1)
	v.Detail = detail

	s.reads(3*time.Minute, TaskObserved{Number: 1}, untriagedIssue(2))
	s.judged(4*time.Minute, []int{2}, TriageFinished{Verdicts: []TriageVerdict{v}})
	s.reads(6*time.Minute, TaskObserved{Number: 1}, untriagedIssue(2))

	return s
}

func TestTriage_OriginalInProgress(t *testing.T) {
	const url = "https://github.com/o/r/pull/40"

	reported := WorkerFinished{Issue: 1, ID: "aaaa0001", Status: ResultPROpen, PRURL: url}

	tests := []struct {
		name   string
		detail string
		wantPR string
		events []any
		want   bool
	}{
		{name: "worker", detail: "On Linux.", want: true},
		{name: "worker, nothing new"},
		{name: "pull request of the run", detail: "On Linux.", events: []any{reported}, want: true, wantPR: url},
		{name: "pull request of the run, nothing new", events: []any{reported}},
		{
			name: "pull request that was merged a moment ago", detail: "On Linux.", want: true, wantPR: url,
			events: []any{reported, PullRequestObserved{Issue: 1, URL: url, State: PullRequestMerged}},
		},
		{
			name: "closed pull request", detail: "On Linux.",
			events: []any{reported, PullRequestObserved{Issue: 1, URL: url, State: PullRequestClosed}},
		},
		{
			name: "worker that ended without a pull request", detail: "On Linux.",
			events: []any{WorkerFinished{Issue: 1, ID: "aaaa0001", Status: ResultStopped, Reason: "Too big."}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := originalRun(t, tt.detail, tt.events...)

			p := payload[ApplyVerdict](t, &s.state, "apply_verdict/2")
			require.NotNil(t, p.Duplicate)
			assert.Equal(t, tt.want, p.Duplicate.InProgress)
			assert.Equal(t, tt.wantPR, p.Duplicate.PullRequest)
		})
	}
}

// An issue that is still open long after its pull request was merged is not closed by that.
func TestTriage_OriginalOpenAfterTheMerge(t *testing.T) {
	const url = "https://github.com/o/r/pull/40"

	s := originalRun(t, "On Linux.", WorkerFinished{Issue: 1, ID: "aaaa0001", Status: ResultPROpen, PRURL: url},
		PullRequestObserved{Issue: 1, URL: url, State: PullRequestMerged})
	s.reads(2*time.Minute+closeGrace, TaskObserved{Number: 1}, untriagedIssue(2))

	p := payload[ApplyVerdict](t, &s.state, "apply_verdict/2")
	assert.False(t, p.Duplicate.InProgress)
	assert.Empty(t, p.Duplicate.PullRequest)
}

// A pull request that is gone from the original may have been closed without a merge, and then nobody works on that any more.
func TestTriage_OriginalLostItsPullRequest(t *testing.T) {
	const url = "https://github.com/o/r/pull/40"

	for name, reported := range map[string]bool{"reported": true, "not reported": false} {
		t.Run(name, func(t *testing.T) {
			finished := WorkerFinished{Issue: 1, ID: "aaaa0001", Status: ResultStopped, Reason: "Too big."}
			if reported {
				finished = WorkerFinished{Issue: 1, ID: "aaaa0001", Status: ResultPROpen, PRURL: url}
			}

			s := originalRun(t, "On Linux.", finished)
			s.reads(7*time.Minute, TaskObserved{Number: 1, ClosingPRs: []PullRef{{Number: 40, Open: true}}}, untriagedIssue(2))
			s.reads(8*time.Minute, TaskObserved{Number: 1}, untriagedIssue(2))

			if reported {
				s.do(8*time.Minute, EventPullRequestObserved, PullRequestObserved{Issue: 1, URL: url, State: PullRequestClosed})
				s.reads(9*time.Minute, TaskObserved{Number: 1}, untriagedIssue(2))
			}

			require.False(t, s.state.Workers[1].MergedAt.IsZero(), "it looks like a merge")
			assert.False(t, payload[ApplyVerdict](t, &s.state, "apply_verdict/2").Duplicate.InProgress)
		})
	}
}

func TestTriage_DetailOfAnOriginalInProgressIsAsked(t *testing.T) {
	for pr, want := range map[string]string{
		"": "#1 is already being worked on. Does that cover this, which is to be checked and not a requirement: On Linux.",
		"https://github.com/a/b/pull/4": "#1 is already being worked on in https://github.com/a/b/pull/4. Does that cover this, " +
			"which is to be checked and not a requirement: On Linux.",
	} {
		t.Run(pr, func(t *testing.T) {
			s := originalRun(t, "On Linux.")
			before := payload[ApplyVerdict](t, &s.state, "apply_verdict/2").Marker

			s.do(7*time.Minute, EventVerdictApplied, VerdictSettled{
				Issue: 2, Decision: TriageDuplicate, Outcome: VerdictOriginalInProgress, PullRequest: pr,
			})
			assert.Empty(t, s.state.Triage.Verdicts, "nothing was applied yet")

			// Stopped before the question was written.
			s.do(time.Hour, EventRunResumed, RunResumed{Config: s.state.Run.Config})
			assert.Contains(t, s.reads(time.Hour, TaskObserved{Number: 1}, untriagedIssue(2)), "apply_verdict/2")

			p := payload[ApplyVerdict](t, &s.state, "apply_verdict/2")
			assert.Nil(t, p.Duplicate, "nothing is written to the original")
			require.NotNil(t, p.AddLabel)
			assert.Equal(t, "needs-review", p.AddLabel.Name)
			assert.NotEqual(t, before, p.Marker)
			assert.Equal(t, "**Triage: needs review.** "+want+"\n\nSame crash.\n\n"+p.Marker, p.Comment, "the detail is there once")

			s.do(61*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageReview, Outcome: VerdictApplied})
			s.reads(62*time.Minute, TaskObserved{Number: 1}, TaskObserved{Number: 2, Labels: []string{"needs-review"}})
			assert.Contains(t, issueAttention(&s.state), AttentionOpened{Kind: AttentionNeedsReview, Issue: 2, Why: want})
		})
	}
}

func TestTriage_OriginalOutsideTheMilestone(t *testing.T) {
	tests := []struct {
		name      string
		milestone string
		detail    string
		want      string
		adds      string
	}{
		{
			name: "another one", milestone: "v2 for @ann",
			want: "Is this a duplicate of #9, which is not in the milestone of this run but in \"v2 for @\u200bann\"? " +
				"Triage would close this one: Same crash.",
		},
		{
			name: "none, with a detail", detail: "On Linux.", adds: "What this issue adds: On Linux.\n\n",
			want: "Is this a duplicate of #9, which is not in the milestone of this run and has none? " +
				"Triage would close this one: Same crash.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := duplicate(2, 9)
			v.Detail = tt.detail

			s, _ := triagingRun(t, untriagedIssue(2))
			s.judged(2*time.Minute, []int{2}, TriageFinished{Verdicts: []TriageVerdict{v}})
			s.reads(4*time.Minute, untriagedIssue(2))
			before := payload[ApplyVerdict](t, &s.state, "apply_verdict/2").Marker

			s.do(5*time.Minute, EventVerdictApplied, VerdictSettled{
				Issue: 2, Decision: TriageDuplicate, Outcome: VerdictOriginalOutside, Milestone: tt.milestone,
			})
			assert.Empty(t, s.state.Triage.Verdicts, "nothing was applied yet")
			assert.Contains(t, s.reads(6*time.Minute, untriagedIssue(2)), "apply_verdict/2")

			p := payload[ApplyVerdict](t, &s.state, "apply_verdict/2")
			assert.Nil(t, p.Duplicate, "nothing is written to the original")
			require.NotNil(t, p.AddLabel)
			assert.Equal(t, "needs-review", p.AddLabel.Name)
			assert.NotEqual(t, before, p.Marker)
			assert.Equal(t, "**Triage: needs review.** "+tt.want+"\n\n"+tt.adds+p.Marker, p.Comment)

			s.do(7*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageReview, Outcome: VerdictApplied})
			s.reads(8*time.Minute, TaskObserved{Number: 2, Labels: []string{"needs-review"}})
			assert.Equal(t, []AttentionOpened{{Kind: AttentionNeedsReview, Issue: 2, Why: tt.want}}, issueAttention(&s.state))
		})
	}
}

func TestTriage_OriginalThatWaitsForAPerson(t *testing.T) {
	v := duplicate(2, 9)
	v.Detail = "On Linux."

	s, _ := triagingRun(t, untriagedIssue(2), TaskObserved{Number: 9, Labels: []string{"needs-review"}})
	s.judged(2*time.Minute, []int{2}, TriageFinished{Verdicts: []TriageVerdict{v}})
	s.reads(4*time.Minute, untriagedIssue(2), TaskObserved{Number: 9, Labels: []string{"needs-review"}})

	s.do(5*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageDuplicate, Outcome: VerdictOriginalWaits})
	assert.Empty(t, s.state.Triage.Verdicts, "nothing was applied yet")
	assert.Contains(t, s.reads(6*time.Minute, untriagedIssue(2)), "apply_verdict/2")

	p := payload[ApplyVerdict](t, &s.state, "apply_verdict/2")
	assert.Nil(t, p.Duplicate, "nothing is written to the original")
	require.NotNil(t, p.AddLabel)
	assert.Equal(t, "needs-review", p.AddLabel.Name)
	assert.Equal(t, "**Triage: needs review.** Is this a duplicate of #9, which waits for a decision itself? "+
		"Triage would close this one: Same crash.\n\nWhat this issue adds: On Linux.\n\n"+p.Marker, p.Comment)
}

// An original that an earlier session left to a person is known to the command, though GitHub has no label for it yet.
func TestTriage_OriginalLeftToAPersonByAnEarlierSession(t *testing.T) {
	s, _ := triagingRun(t, untriagedIssue(1), untriagedIssue(2))
	s.judged(2*time.Minute, []int{1}, TriageFinished{Verdicts: []TriageVerdict{review(1)}})
	s.reads(4*time.Minute, untriagedIssue(1), untriagedIssue(2))
	s.judged(5*time.Minute, []int{2}, TriageFinished{Verdicts: []TriageVerdict{duplicate(2, 1)}})
	s.reads(7*time.Minute, untriagedIssue(1), untriagedIssue(2))

	assert.True(t, payload[ApplyVerdict](t, &s.state, "apply_verdict/2").Duplicate.Waits)
}

func TestTriage_OriginalThatDoesNotWaitIsNotMarked(t *testing.T) {
	s := duplicateRun(t)
	assert.False(t, payload[ApplyVerdict](t, &s.state, "apply_verdict/2").Duplicate.Waits, "its label is read by the engine")
}
