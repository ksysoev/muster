package core

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// strangerRun is a run whose session said that issue 2, opened by author, is a duplicate of issue 1, with a detail if given.
func strangerRun(t *testing.T, author *Author, detail string) *story {
	t.Helper()

	s, _ := triagingRun(t, untriagedIssue(1), authoredIssue(2, author))
	v := duplicate(2, 1)
	v.Detail = detail

	s.judgedAsAsked(2*time.Minute, v)
	s.reads(4*time.Minute, untriagedIssue(1), authoredIssue(2, author))

	return s
}

func TestTriage_DuplicateAuthorDecidesWhatIsCommented(t *testing.T) {
	tests := []struct {
		author  *Author
		name    string
		detail  string
		comment bool
		outside bool
	}{
		{name: "stranger with a detail", author: &Author{Login: "ann", Relation: "none"}, detail: "On Linux.", outside: true},
		{name: "unknown with a detail", author: &Author{}, detail: "On Linux.", outside: true},
		{name: "stranger without a detail", author: &Author{Login: "ann", Relation: "none"}},
		{name: "member with a detail", author: &Author{Login: "ann", Relation: AuthorMember}, detail: "On Linux.", comment: true},
		{name: "the account of muster", author: &Author{Login: "me", Relation: "none"}, detail: "On Linux.", comment: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := strangerRun(t, tt.author, tt.detail)
			p := payload[ApplyVerdict](t, &s.state, "apply_verdict/2")

			require.NotNil(t, p.Duplicate)
			assert.Equal(t, tt.outside, p.Duplicate.Outsider)
			assert.Equal(t, tt.comment || tt.outside, p.Duplicate.Comment != "")
		})
	}
}

func TestTriage_DuplicateOfAStrangerIsAsked(t *testing.T) {
	ann := &Author{Login: "ann", Relation: "none"}
	s := strangerRun(t, ann, "On Linux.")

	assert.NotContains(t, s.reads(5*time.Minute, untriagedIssue(1), authoredIssue(2, ann)), "start_worker/1",
		"nothing is commented on the original")
	assert.False(t, s.state.awaitsDetail(1), "the worker of the original does not wait")

	s.do(6*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageDuplicate, Outcome: VerdictAuthorOutside})
	assert.Empty(t, s.state.Triage.Verdicts, "nothing was applied yet")
	assert.Contains(t, s.reads(7*time.Minute, untriagedIssue(1), authoredIssue(2, ann)), "apply_verdict/2")

	p := payload[ApplyVerdict](t, &s.state, "apply_verdict/2")
	want := "Is this a duplicate of #1? Its author, ann, is not part of the project, and it adds: On Linux. " +
		"Triage would close this one: Same crash."

	assert.Nil(t, p.Duplicate, "nothing is written to the original")
	require.NotNil(t, p.AddLabel)
	assert.Equal(t, "needs-review", p.AddLabel.Name)
	assert.Equal(t, "**Triage: needs review.** "+want+"\n\n"+p.Marker, p.Comment)
}

// Whatever else speaks against the close, the question has what the duplicate adds and who its author is.
func TestTriage_DuplicateOfAStrangerWithAnotherDoubt(t *testing.T) {
	ann := &Author{Login: "ann", Relation: "none"}
	outcomes := map[VerdictOutcome]string{
		VerdictOriginalOutside:    "Is this a duplicate of #1, which is not in the milestone of this run and has none? ",
		VerdictOriginalWaits:      "Is this a duplicate of #1, which waits for a decision itself? ",
		VerdictOriginalClosed:     "#1 is closed. Does it really cover this issue? ",
		VerdictOriginalInProgress: "#1 is already being worked on. Does that cover this, which is to be checked and not a requirement: On Linux. ",
	}

	for outcome, prefix := range outcomes {
		t.Run(string(outcome), func(t *testing.T) {
			s := strangerRun(t, ann, "On Linux.")
			s.do(5*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageDuplicate, Outcome: outcome})

			q := s.state.Triage.Issues[2].Verdict.Question
			assert.Contains(t, q, prefix)
			assert.Contains(t, q, "Its author, ann, is not part of the project.")
			assert.Contains(t, q, "On Linux.")
			assert.Equal(t, 1, strings.Count(q, "On Linux."), "the detail is there once: %s", q)
		})
	}
}

func TestTriage_DuplicateDoubtOfAStranger(t *testing.T) {
	ann := &Author{Login: "ann", Relation: "none"}
	s, _ := triagingRun(t, authoredIssue(2, ann))
	v := duplicate(2, 2)
	v.Detail = "On Linux."
	s.judgedAsAsked(2*time.Minute, v)

	q := s.state.Triage.Issues[2].Verdict.Question
	assert.Contains(t, q, "Its author, ann, is not part of the project.")
	assert.Contains(t, q, "On Linux.")
}

// A duplicate that an older version closed stays closed when the log is replayed, also when the log has the authors.
func TestTriage_DuplicateOfAStrangerClosedByAnEarlierVersion(t *testing.T) {
	ann := &Author{Login: "ann", Relation: "none"}
	s := strangerRun(t, ann, "On Linux.")
	s.do(5*time.Minute, EventVerdictApplied, VerdictSettled{Issue: 2, Decision: TriageDuplicate, Outcome: VerdictClosedDuplicate})

	assert.Equal(t, VerdictClosedDuplicate, s.state.Triage.Issues[2].Outcome)
	assert.Equal(t, TriageDuplicate, s.state.Triage.Verdicts[0].Decision)
}
