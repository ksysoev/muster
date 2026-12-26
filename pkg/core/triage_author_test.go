package core

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// authoredIssue is an issue of author that waits for triage.
func authoredIssue(number int, author *Author) TaskObserved {
	t := untriagedIssue(number)
	t.Author = author

	return t
}

// judgedAsAsked starts the session that s asks for, as the engine does, and ends it with verdicts.
func (s *story) judgedAsAsked(at time.Duration, verdicts ...TriageVerdict) {
	s.t.Helper()

	p := payload[RunTriage](s.t, &s.state, "run_triage")
	s.do(at, EventTriageStarted, NewTriageStarted(&p))
	s.do(at+time.Minute, EventTriageFinished, TriageFinished{Verdicts: verdicts})
}

func TestTriage_AcceptDependsOnTheAuthor(t *testing.T) {
	outside := func(who string) string {
		return "Is this to be worked on? Its author" + who + ", so a person has to decide. Triage would accept it: It is a real bug."
	}
	stranger, unknown := outside(", ann, is not part of the project"), outside(" is not known")

	tests := []struct {
		author *Author
		name   string
		want   string
	}{
		{name: "owner", author: &Author{Login: "ann", Relation: AuthorOwner}},
		{name: "member", author: &Author{Login: "ann", Relation: AuthorMember}},
		{name: "collaborator", author: &Author{Login: "ann", Relation: AuthorCollaborator}},
		{name: "the account of muster", author: &Author{Login: "Me", Relation: "none"}},
		{name: "contributor", author: &Author{Login: "ann", Relation: "contributor"}, want: stranger},
		{name: "first-time contributor", author: &Author{Login: "ann", Relation: "first_time_contributor"}, want: stranger},
		{name: "first-timer", author: &Author{Login: "ann", Relation: "first_timer"}, want: stranger},
		{name: "placeholder of an import", author: &Author{Login: "ann", Relation: "mannequin"}, want: stranger},
		{name: "none", author: &Author{Login: "ann", Relation: "none"}, want: stranger},
		{name: "relation not known", author: &Author{Login: "ann"}, want: stranger},
		{name: "deleted account", author: &Author{Relation: "none"}, want: unknown},
		{name: "relation without an account", author: &Author{Relation: AuthorMember}, want: unknown},
		{name: "nothing known", author: &Author{}, want: unknown},
		{name: "not reported", want: unknown},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := triagingRun(t, authoredIssue(1, tt.author))
			s.judgedAsAsked(2*time.Minute, accept(1))
			assert.Nil(t, s.state.Triage.Authors, "the session is over")

			p := payload[ApplyVerdict](t, &s.state, "apply_verdict/1")

			if tt.want == "" {
				assert.Equal(t, TriageAccept, p.Decision)
				assert.Nil(t, p.AddLabel)

				return
			}

			assert.Equal(t, TriageReview, p.Decision)
			require.NotNil(t, p.AddLabel)
			assert.Equal(t, "needs-review", p.AddLabel.Name)
			assert.Equal(t, "**Triage: needs review.** "+tt.want+"\n\n"+p.Marker, p.Comment)
		})
	}
}

func TestTriage_IssueOfAStrangerWaitsForTheUser(t *testing.T) {
	ann := &Author{Login: "ann", Relation: "none"}
	s, _ := triagingRun(t, authoredIssue(1, ann))
	s.judgedAsAsked(2*time.Minute, accept(1))
	assert.Equal(t, []string{"apply_verdict/1"}, s.reads(4*time.Minute, authoredIssue(1, ann)))
	s.do(5*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 1, Decision: TriageReview, Outcome: VerdictApplied})

	assert.Equal(t, []string{"finish_run"}, s.reads(6*time.Minute, TaskObserved{Number: 1, Author: ann, Labels: []string{"needs-review"}}))
	assert.Equal(t, []AttentionOpened{{
		Kind: AttentionNeedsReview, Issue: 1,
		Why: "Is this to be worked on? Its author, ann, is not part of the project, so a person has to decide. " +
			"Triage would accept it: It is a real bug.",
	}}, issueAttention(&s.state))

	assert.Equal(t, []string{"start_worker/1"}, s.reads(7*time.Minute, TaskObserved{Number: 1, Author: ann}), "the user let it go")
}

// Only an accept is held back. What the session itself leaves to a person keeps its question.
func TestTriage_OtherVerdictsOnIssuesOfStrangers(t *testing.T) {
	ann := &Author{Login: "ann", Relation: "none"}
	s, _ := triagingRun(t, authoredIssue(1, ann), authoredIssue(2, ann), TaskObserved{Number: 9})
	s.judgedAsAsked(2*time.Minute, review(1), duplicate(2, 9))

	assert.Equal(t, review(1), *s.state.Triage.Issues[1].Verdict)
	assert.Equal(t, duplicate(2, 9), *s.state.Triage.Issues[2].Verdict)
	assert.NotNil(t, payload[ApplyVerdict](t, &s.state, "apply_verdict/2").Duplicate, "no worker starts on it")
}

func TestTriage_DuplicateOfAnIssueOfAStranger(t *testing.T) {
	s, _ := triagingRun(t, authoredIssue(1, &Author{Login: "ann", Relation: "none"}),
		authoredIssue(2, &Author{Login: "bob", Relation: AuthorMember}))
	s.judgedAsAsked(2*time.Minute, duplicate(2, 1), accept(1))

	p := payload[ApplyVerdict](t, &s.state, "apply_verdict/2")
	assert.Nil(t, p.Duplicate)
	require.NotNil(t, p.AddLabel)
	assert.Contains(t, p.Comment, "Is this a duplicate of #1? That one waits for a decision, too.")
}

// The issue may leave the scope while the session goes on and come back before the verdict is applied.
func TestTriage_IssueOfAStrangerGoneWhileJudged(t *testing.T) {
	ann := &Author{Login: "ann", Relation: "none"}
	s, _ := triagingRun(t, authoredIssue(1, ann))
	p := payload[RunTriage](t, &s.state, "run_triage")

	s.do(2*time.Minute, EventTriageStarted, NewTriageStarted(&p))
	s.reads(3*time.Minute, TaskObserved{Number: 9})
	s.do(4*time.Minute, EventTriageFinished, TriageFinished{Verdicts: []TriageVerdict{accept(1)}})
	s.reads(5*time.Minute, authoredIssue(1, ann))

	assert.Equal(t, TriageReview, payload[ApplyVerdict](t, &s.state, "apply_verdict/1").Decision)
}

// An older version recorded no authors. Its verdicts stay as they are, also when the run is resumed, and the sessions after
// that know the authors.
func TestTriage_LogWithoutAuthors(t *testing.T) {
	ann := &Author{Login: "ann", Relation: "none"}
	s, _ := triagingRun(t, untriagedIssue(1), untriagedIssue(2))
	s.judged(2*time.Minute, []int{1}, TriageFinished{Verdicts: []TriageVerdict{accept(1)}})
	s.do(time.Hour, EventRunResumed, RunResumed{Config: s.state.Run.Config})

	s.reads(time.Hour, authoredIssue(1, ann), authoredIssue(2, ann))
	assert.Equal(t, TriageAccept, payload[ApplyVerdict](t, &s.state, "apply_verdict/1").Decision)

	s.judgedAsAsked(time.Hour+time.Minute, accept(2))
	assert.Equal(t, TriageReview, payload[ApplyVerdict](t, &s.state, "apply_verdict/2").Decision)
}
