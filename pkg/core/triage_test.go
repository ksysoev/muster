package core

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// untriagedIssue is an issue that waits for triage.
func untriagedIssue(number int) TaskObserved {
	return TaskObserved{Number: number, Title: "Issue", Labels: []string{"needs-triage"}}
}

// reads records a read of the backlog that finds tasks, which are in scope and open.
func (s *story) reads(at time.Duration, tasks ...TaskObserved) []string {
	s.t.Helper()

	numbers := make([]int, 0, len(tasks))
	for i := range tasks {
		s.do(at, EventTaskObserved, tasks[i])
		numbers = append(numbers, tasks[i].Number)
	}

	return s.do(at, EventBacklogObserved, BacklogObserved{Repo: "o/r", Viewer: "me", OpenIssues: numbers, Tasks: numbers})
}

// triaging is a run that triages, whose first read of the backlog found tasks.
func triagingRun(t *testing.T, tasks ...TaskObserved) (s *story, cmds []string) {
	t.Helper()

	s = &story{t: t}
	s.do(0, EventRunStarted, RunStarted{Config: RunConfig{Repo: "o/r", Parallel: 1, NoMerge: true, Triage: true}})

	cmds = s.reads(time.Minute, tasks...)

	return s, cmds
}

// judged starts and ends the session that judges issues.
func (s *story) judged(at time.Duration, issues []int, finished TriageFinished) []string {
	s.t.Helper()
	assert.Empty(s.t, s.do(at, EventTriageStarted, TriageStarted{Issues: issues}))

	return s.do(at+time.Minute, EventTriageFinished, finished)
}

// payload returns the payload of the command called id that s asks for next.
func payload[T any](t *testing.T, s *State, id string) T {
	t.Helper()

	cmds, err := withVerdicts(s)
	require.NoError(t, err)

	var p T

	for _, cmd := range cmds {
		if cmd.ID == id {
			require.NoError(t, json.Unmarshal(cmd.Payload, &p))

			return p
		}
	}

	require.Fail(t, "no command "+id)

	return p
}

func accept(issue int) TriageVerdict {
	return TriageVerdict{Issue: issue, Decision: TriageAccept, Reason: "It is a real bug."}
}

func review(issue int) TriageVerdict {
	return TriageVerdict{Issue: issue, Decision: TriageReview, Question: "Do we want this?", Reason: "It is a product decision."}
}

func TestTriage_OneBatchBesideAWorker(t *testing.T) {
	me := &Author{Login: "me", Relation: AuthorOwner}
	second := untriagedIssue(2)
	second.Author = me
	followUp := untriagedIssue(3)
	followUp.Author = me
	followUp.Labels = append(followUp.Labels, "follow-up")
	followUp.Body = "<!-- follow-up-of: #1 -->"

	s, cmds := triagingRun(t, TaskObserved{Number: 1}, second, followUp)
	assert.ElementsMatch(t, []string{"run_triage", "start_worker/1"}, cmds, "the triage takes no slot")

	p := payload[RunTriage](t, &s.state, "run_triage")
	assert.Equal(t, []TriageTask{{Issue: 2, Author: me}, {Issue: 3, Source: 1, Author: me}}, p.Tasks)
	assert.Equal(t, s.state.Backlog.ObservedAt.Add(-closedWindow), p.ClosedSince)

	s.do(time.Minute, EventTriageStarted, NewTriageStarted(&p))
	assert.Equal(t, []int{2, 3}, s.state.Triage.Judging)

	// An issue that comes meanwhile waits for the next session.
	assert.NotContains(t, s.reads(2*time.Minute, TaskObserved{Number: 1}, second, followUp, untriagedIssue(4)), "run_triage")

	assert.Empty(t, s.do(3*time.Minute, EventTriageFinished, TriageFinished{Verdicts: []TriageVerdict{review(2), accept(3)}}),
		"the issues are looked at again first")

	cmds = s.reads(3*time.Minute, TaskObserved{Number: 1}, second, followUp)
	assert.Equal(t, []string{"apply_verdict/3", "apply_verdict/2"}, cmds[:2], "accepted ones first")
}

func TestTriage_AcceptedIssueStarts(t *testing.T) {
	s, cmds := triagingRun(t, untriagedIssue(1))
	assert.Equal(t, []string{"run_triage"}, cmds)
	assert.Empty(t, issueAttention(&s.state), "the user need not triage it")

	s.judged(2*time.Minute, []int{1}, TriageFinished{Verdicts: []TriageVerdict{accept(1)}})
	assert.Contains(t, s.reads(3*time.Minute, untriagedIssue(1)), "apply_verdict/1")

	p := payload[ApplyVerdict](t, &s.state, "apply_verdict/1")
	assert.Nil(t, p.AddLabel)
	assert.Equal(t, "needs-triage", p.RemoveLabel)
	assert.Equal(t, "**Triage: accepted.** It is a real bug.\n\n"+p.Marker, p.Comment)
	assert.True(t, TriageUnsettled(&s.state))

	s.do(4*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 1, Decision: TriageAccept, Outcome: VerdictApplied})
	assert.Equal(t, []TriageVerdict{accept(1)}, s.state.Triage.Verdicts)

	// GitHub still shows the label: the issue is not judged again, and the run goes on.
	cmds = s.reads(4*time.Minute+time.Second, untriagedIssue(1))
	assert.NotContains(t, cmds, "run_triage")
	assert.NotContains(t, cmds, "finish_run")
	assert.True(t, TriageUnsettled(&s.state))

	assert.Equal(t, []string{"start_worker/1"}, s.reads(5*time.Minute, TaskObserved{Number: 1, Title: "Issue"}))
	assert.False(t, TriageUnsettled(&s.state))
	assert.Empty(t, BacklogChanges(&s.state), "the user was told by the verdict")
}

func TestTriage_ReviewAsksTheUser(t *testing.T) {
	s, _ := triagingRun(t, untriagedIssue(1), untriagedIssue(2))
	s.judged(2*time.Minute, []int{1, 2}, TriageFinished{Verdicts: []TriageVerdict{
		review(1), {Issue: 2, Decision: TriageDuplicate, Original: 1, Reason: "Same crash.", Detail: "Also on Linux."},
	}})

	p := payload[ApplyVerdict](t, &s.state, "apply_verdict/1")
	require.NotNil(t, p.AddLabel)
	assert.Equal(t, "needs-review", p.AddLabel.Name)
	assert.Equal(t, "**Triage: needs review.** Do we want this?\n\nIt is a product decision.\n\n"+p.Marker, p.Comment)

	p = payload[ApplyVerdict](t, &s.state, "apply_verdict/2")
	require.NotNil(t, p.AddLabel, "the duplicate of an issue that waits for a person does, too")
	assert.Nil(t, p.Duplicate)
	assert.Equal(t, "**Triage: needs review.** Is this a duplicate of #1? That one waits for a decision, too.\n\n"+
		"Same crash.\n\nWhat this issue adds: Also on Linux.\n\n"+p.Marker, p.Comment)

	for i := 1; i <= 2; i++ {
		s.do(4*time.Minute, EventVerdictApplied, VerdictSettled{Issue: i, Outcome: VerdictApplied})
	}

	reviewed := []TaskObserved{{Number: 1, Title: "One", Labels: []string{"needs-review"}}, {Number: 2, Labels: []string{"needs-review"}}}
	s.reads(5*time.Minute, reviewed...)
	assert.Equal(t, []AttentionOpened{
		{Kind: AttentionNeedsReview, Issue: 1, Text: "One", Why: "Do we want this?"},
		{Kind: AttentionNeedsReview, Issue: 2, Why: "Is this a duplicate of #1? That one waits for a decision, too."},
	}, issueAttention(&s.state))

	// It is judged again only once it has the label again.
	assert.NotContains(t, s.reads(6*time.Minute, reviewed...), "run_triage")
	assert.Contains(t, s.reads(7*time.Minute, untriagedIssue(1), reviewed[1]), "run_triage")
	assert.Equal(t, []TriageTask{{Issue: 1}}, payload[RunTriage](t, &s.state, "run_triage").Tasks)
}

func TestTriage_UnusableVerdicts(t *testing.T) {
	tests := []struct {
		name     string
		want     string
		finished TriageFinished
	}{
		{name: "missing", want: "no verdict"},
		{name: "the session failed", finished: TriageFinished{Reason: "timed out"}, want: "timed out"},
		{name: "outside the batch", finished: TriageFinished{Verdicts: []TriageVerdict{accept(8)}}, want: "no verdict"},
		{name: "two", finished: TriageFinished{Verdicts: []TriageVerdict{accept(1), review(1)}}, want: "more than one verdict"},
		{
			name:     "unknown",
			finished: TriageFinished{Verdicts: []TriageVerdict{{Issue: 1, Decision: "close", Reason: "No."}}},
			want:     `unknown verdict "close"`,
		},
		{
			name:     "no reason",
			finished: TriageFinished{Verdicts: []TriageVerdict{{Issue: 1, Decision: TriageAccept, Reason: " \n"}}},
			want:     "the verdict accept has no reason",
		},
		{
			name:     "no question",
			finished: TriageFinished{Verdicts: []TriageVerdict{{Issue: 1, Decision: TriageReview, Reason: "Hm."}}},
			want:     "the verdict review has no question",
		},
		{
			name:     "duplicate of nothing",
			finished: TriageFinished{Verdicts: []TriageVerdict{{Issue: 1, Decision: TriageDuplicate, Reason: "Hm."}}},
			want:     "the verdict duplicate names no issue",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := triagingRun(t, untriagedIssue(1))

			assert.Empty(t, s.judged(2*time.Minute, []int{1}, tt.finished), "nothing is applied")
			assert.True(t, s.state.Backlog.Stale)
			assert.Equal(t, tt.want, s.state.Triage.Issues[1].Reason)
			assert.Equal(t, []string{"run_triage"}, s.reads(4*time.Minute, untriagedIssue(1)), "it is tried once more")
			assert.Empty(t, issueAttention(&s.state))

			s.judged(5*time.Minute, []int{1}, tt.finished)
			assert.Equal(t, []string{"finish_run"}, s.reads(7*time.Minute, untriagedIssue(1)), "and then left to the user")
			assert.Equal(t, []AttentionOpened{{Kind: AttentionNeedsTriage, Issue: 1, Text: "Issue"}}, issueAttention(&s.state))
		})
	}
}

func TestTriage_LongTextsAreCut(t *testing.T) {
	v := accept(1)
	v.Reason = strings.Repeat("ä", maxVerdictText+1)

	out := v.trimmed()
	assert.Len(t, []rune(out.Reason), maxVerdictText)
	assert.True(t, strings.HasSuffix(out.Reason, "…"))
}

func TestTriage_ApplyFails(t *testing.T) {
	s, _ := triagingRun(t, untriagedIssue(1))
	s.judged(2*time.Minute, []int{1}, TriageFinished{Verdicts: []TriageVerdict{accept(1)}})
	s.reads(3*time.Minute, untriagedIssue(1))

	marker := payload[ApplyVerdict](t, &s.state, "apply_verdict/1").Marker

	for i := range MaxApplyTries {
		at := time.Duration(4+2*i) * time.Minute
		s.do(at, EventVerdictFailed, VerdictFailed{Issue: 1, Reason: "HTTP 502"})

		assert.Equal(t, i == MaxApplyTries-1, s.state.Backlog.Stale, "the user is told before the run ends")

		cmds := s.reads(at+time.Minute, untriagedIssue(1))
		if i < MaxApplyTries-1 {
			assert.Contains(t, cmds, "apply_verdict/1")
			assert.Equal(t, marker, payload[ApplyVerdict](t, &s.state, "apply_verdict/1").Marker, "the same comment")
		} else {
			assert.Equal(t, []string{"finish_run"}, cmds)
		}
	}

	assert.Len(t, issueAttention(&s.state), 1, "the user hears of it")

	// The next muster run tries again.
	s.do(20*time.Minute, EventRunResumed, RunResumed{Config: s.state.Run.Config})
	assert.Equal(t, marker, payload[ApplyVerdict](t, &s.state, "apply_verdict/1").Marker)
}

func TestTriage_Resumed(t *testing.T) {
	t.Run("while a session goes on", func(t *testing.T) {
		s, _ := triagingRun(t, untriagedIssue(1))
		s.do(time.Minute, EventTriageStarted, TriageStarted{Issues: []int{1}})
		s.do(2*time.Minute, EventRunResumed, RunResumed{Config: s.state.Run.Config})

		assert.Empty(t, s.state.Triage.Judging)
		assert.Contains(t, s.reads(3*time.Minute, untriagedIssue(1)), "run_triage")
		assert.Zero(t, s.state.Triage.Issues[1].Tries, "it was no try")
	})

	t.Run("long after a verdict", func(t *testing.T) {
		s, _ := triagingRun(t, untriagedIssue(1))
		s.judged(2*time.Minute, []int{1}, TriageFinished{Verdicts: []TriageVerdict{review(1)}})
		s.do(4*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 1, Decision: TriageReview, Outcome: VerdictApplied})
		s.do(24*time.Hour, EventRunResumed, RunResumed{Config: s.state.Run.Config})

		assert.Contains(t, s.reads(24*time.Hour+time.Minute, untriagedIssue(1)), "run_triage", "it got the label again meanwhile")
	})

	t.Run("without triage", func(t *testing.T) {
		s, _ := triagingRun(t, untriagedIssue(1), untriagedIssue(2))
		s.judged(time.Minute, []int{1, 2}, TriageFinished{Verdicts: []TriageVerdict{accept(1)}})

		cfg := s.state.Run.Config
		cfg.Triage = false
		s.do(3*time.Minute, EventRunResumed, RunResumed{Config: cfg})

		assert.Equal(t, []string{"finish_run"}, s.reads(4*time.Minute, untriagedIssue(1), untriagedIssue(2)), "nothing is written")
		assert.Len(t, issueAttention(&s.state), 2)
	})
}

func TestTriage_LeftAlone(t *testing.T) {
	s, _ := triagingRun(t, untriagedIssue(1))
	s.judged(2*time.Minute, []int{1}, TriageFinished{Verdicts: []TriageVerdict{review(1)}})
	s.do(4*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 1, Decision: TriageReview, Outcome: VerdictLeftAlone})

	assert.Empty(t, s.state.Triage.Verdicts)
	assert.Equal(t, []string{"start_worker/1"}, s.reads(5*time.Minute, TaskObserved{Number: 1}), "the user accepted it")
	assert.Empty(t, s.state.triageQuestion(1))
}

// An issue that was left alone, as someone else has it, is judged again once it is unassigned.
func TestTriage_LeftAloneWhileAssigned(t *testing.T) {
	assigned := untriagedIssue(1)
	assigned.Assignees = []string{"ann"}

	s, _ := triagingRun(t, untriagedIssue(1))
	s.judged(2*time.Minute, []int{1}, TriageFinished{Verdicts: []TriageVerdict{accept(1)}})
	s.do(4*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 1, Decision: TriageAccept, Outcome: VerdictLeftAlone})

	s.reads(5*time.Minute, assigned, untriagedIssue(2))
	assert.Equal(t, []TriageTask{{Issue: 2}}, payload[RunTriage](t, &s.state, "run_triage").Tasks)
	s.reads(4*time.Minute+closeGrace, assigned, untriagedIssue(2))
	assert.Equal(t, []TriageTask{{Issue: 2}}, payload[RunTriage](t, &s.state, "run_triage").Tasks)
	s.reads(5*time.Minute+closeGrace, untriagedIssue(1), untriagedIssue(2))
	assert.Equal(t, []TriageTask{{Issue: 1}, {Issue: 2}}, payload[RunTriage](t, &s.state, "run_triage").Tasks)
}

func TestVerdictScope_InMilestone(t *testing.T) {
	inV1 := IssueState{Milestone: "v1", MilestoneNumber: 4}

	tests := []struct {
		name    string
		backlog Backlog
		issue   IssueState
		want    bool
	}{
		{name: "run without a milestone", issue: inV1, want: true},
		{name: "same number, renamed", backlog: Backlog{Milestone: "v0", MilestoneNumber: 4}, issue: inV1, want: true},
		{name: "same title, another number", backlog: Backlog{Milestone: "v1", MilestoneNumber: 5}, issue: inV1},
		{name: "number not known, same title", backlog: Backlog{Milestone: "v1"}, issue: inV1, want: true},
		{name: "number not known, another title", backlog: Backlog{Milestone: "v2"}, issue: inV1},
		{name: "number not known, no milestone", backlog: Backlog{Milestone: "v1"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scope := NewVerdictScope(&State{Backlog: tt.backlog})
			assert.Equal(t, tt.want, scope.Has(&tt.issue))
		})
	}
}

// The number of the milestone that was read is kept, and is gone with the milestone.
func TestReduce_BacklogMilestoneNumber(t *testing.T) {
	s, _ := triagingRun(t)
	s.do(2*time.Minute, EventBacklogObserved, BacklogObserved{Repo: "o/r", Milestone: "v1", MilestoneNumber: 4})
	assert.Equal(t, 4, s.state.Backlog.MilestoneNumber)

	s.do(3*time.Minute, EventBacklogObserved, BacklogObserved{Repo: "o/r"})
	assert.Zero(t, s.state.Backlog.MilestoneNumber)
}

// What puts the label back does not get a comment for each time.
func TestTriage_LabelStays(t *testing.T) {
	s, _ := triagingRun(t, untriagedIssue(1))
	s.judged(2*time.Minute, []int{1}, TriageFinished{Verdicts: []TriageVerdict{accept(1)}})
	s.do(4*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 1, Decision: TriageAccept, Outcome: VerdictApplied})

	assert.Empty(t, s.reads(5*time.Minute, untriagedIssue(1)))
	assert.Equal(t, []string{"finish_run"}, s.reads(4*time.Minute+closeGrace, untriagedIssue(1)), "it is left to the user")
	assert.Len(t, issueAttention(&s.state), 1)
}

func TestTriage_LabelComesBack(t *testing.T) {
	s, cmds := triagingRun(t, untriagedIssue(1))

	for i := range MaxTriageRounds {
		at := time.Duration(10*i+2) * time.Minute

		assert.Equal(t, []string{"run_triage"}, cmds)
		s.judged(at, []int{1}, TriageFinished{Verdicts: []TriageVerdict{review(1)}})
		s.do(at+2*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 1, Decision: TriageReview, Outcome: VerdictApplied})
		s.reads(at+3*time.Minute, TaskObserved{Number: 1, Labels: []string{"needs-review"}})

		cmds = s.reads(at+4*time.Minute, untriagedIssue(1))
	}

	assert.Equal(t, []string{"finish_run"}, cmds, "it is left to the user")
	assert.Len(t, issueAttention(&s.state), 1)
}

// A verdict on an issue that is not the run's any more is not applied.
func TestTriage_IssueTakenAway(t *testing.T) {
	assigned := untriagedIssue(1)
	assigned.Assignees = []string{"ann"}

	for name, tasks := range map[string][]TaskObserved{"out of scope": {{Number: 2}}, "assigned": {assigned}} {
		t.Run(name, func(t *testing.T) {
			s, _ := triagingRun(t, untriagedIssue(1))
			s.judged(2*time.Minute, []int{1}, TriageFinished{Verdicts: []TriageVerdict{accept(1)}})

			assert.NotContains(t, s.reads(4*time.Minute, tasks...), "apply_verdict/1")
			assert.False(t, VerdictWaits(&s.state, 1))
			assert.False(t, Triaging(&s.state))
		})
	}
}

func TestTriage_LargeBacklogIsSplit(t *testing.T) {
	tasks := make([]TaskObserved, 0, maxTriageBatch+1)
	for i := range maxTriageBatch + 1 {
		tasks = append(tasks, untriagedIssue(i+1))
	}

	s, _ := triagingRun(t, tasks...)
	p := payload[RunTriage](t, &s.state, "run_triage")
	require.Len(t, p.Tasks, maxTriageBatch)

	s.judged(2*time.Minute, p.issues(), TriageFinished{Reason: "timed out"})
	s.judged(4*time.Minute, p.issues(), TriageFinished{Reason: "timed out"})
	s.reads(6*time.Minute, tasks...)

	p = payload[RunTriage](t, &s.state, "run_triage")
	assert.Equal(t, []TriageTask{{Issue: maxTriageBatch + 1}}, p.Tasks)
}

// Nobody is notified, and no address is told, in the user's name.
func TestTriage_AddressesAndMentions(t *testing.T) {
	v := review(1)
	v.Question = "Ask jane.doe+x@mail.example.com or @jane?"

	out := v.trimmed()
	assert.Equal(t, "Ask (email address) or @\u200bjane?", out.Question)

	v.Question = "Ask jane&#64;example.com, jane&#x40;example.com or &commat;jane?"

	out = v.trimmed()
	assert.Equal(t, "Ask (email address), (email address) or @\u200bjane?", out.Question)
}

// Once a worker could not be started the run comes to its end, and what waits for triage is left to the user.
func TestTriage_StartRefused(t *testing.T) {
	s, _ := triagingRun(t, untriagedIssue(1))
	require.True(t, Triaging(&s.state))

	s.state.Workers = map[int]Worker{2: {Issue: 2, Phase: PhaseStartFailed, StartFailure: StartFailedRefused}}
	assert.False(t, Triaging(&s.state))
	assert.Len(t, issueAttention(&s.state), 1)
}

func TestTriage_Off(t *testing.T) {
	s := queueState(untriagedIssue(1))

	cmds, err := withVerdicts(&s)
	require.NoError(t, err)
	require.Len(t, cmds, 1)
	assert.Equal(t, CommandFinishRun, cmds[0].Type)
	assert.False(t, TriageUnsettled(&s))
	assert.Len(t, issueAttention(&s), 1)
}

func TestTriage_IdleWaitGoesOn(t *testing.T) {
	s := waiting(false)
	late := s.Idle.Until.Add(time.Hour)
	require.True(t, IdleOver(&s, late))

	s.Triage.Judging = []int{1}
	assert.False(t, IdleOver(&s, late))
}

func TestTriage_InvalidEvents(t *testing.T) {
	judging := func(s *story) { s.do(time.Minute, EventTriageStarted, TriageStarted{Issues: []int{1}}) }
	verdict := func(s *story) {
		s.judged(time.Minute, []int{1}, TriageFinished{Verdicts: []TriageVerdict{accept(1)}})
	}

	tests := []struct {
		setup   func(s *story)
		name    string
		typ     EventType
		payload string
	}{
		{name: "no issues", typ: EventTriageStarted, payload: `{"issues":[]}`},
		{name: "second session", setup: judging, typ: EventTriageStarted, payload: `{"issues":[1]}`},
		{name: "no session", typ: EventTriageFinished, payload: `{}`},
		{name: "started, malformed", typ: EventTriageStarted, payload: `[]`},
		{name: "finished, malformed", setup: judging, typ: EventTriageFinished, payload: `[]`},
		{name: "applied without a verdict", typ: EventVerdictApplied, payload: `{"issue":1,"outcome":"applied"}`},
		{name: "applied, malformed", typ: EventVerdictApplied, payload: `[]`},
		{name: "failed without a verdict", typ: EventVerdictFailed, payload: `{"issue":1}`},
		{name: "failed, malformed", typ: EventVerdictFailed, payload: `[]`},
		{name: "closed, but no duplicate", setup: verdict, typ: EventVerdictApplied, payload: `{"issue":1,"outcome":"closed"}`},
		{name: "no original", setup: verdict, typ: EventVerdictApplied, payload: `{"issue":1,"outcome":"original_closed"}`},
		{name: "unknown outcome", setup: verdict, typ: EventVerdictApplied, payload: `{"issue":1,"outcome":"x"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := triagingRun(t, untriagedIssue(1))
			if tt.setup != nil {
				tt.setup(s)
			}

			_, _, err := Reduce(s.state, Event{Type: tt.typ, Time: startTime, Payload: json.RawMessage(tt.payload)})
			require.Error(t, err)
		})
	}

	_, _, err := Reduce(State{}, Event{Type: EventTriageStarted, Payload: json.RawMessage(`{"issues":[1]}`)})
	require.Error(t, err, "the run was not started")
}
