package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/core/mocks"
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/store"
)

// triageFixture is a fixture whose run triages.
type triageFixture struct {
	*fixture
	advisor *mocks.MockAdvisor
	changes *mocks.MockTriageTracker
	inline  bool
	// backlogEvery is the interval between reads of the backlog, the default when zero.
	backlogEvery time.Duration
}

func newTriageFixture(t *testing.T) *triageFixture {
	t.Helper()

	return &triageFixture{
		fixture: newFixture(t, store.NewMemory(fixedClock{})), advisor: mocks.NewMockAdvisor(t), changes: mocks.NewMockTriageTracker(t),
		inline: true,
	}
}

// run runs a new engine that triages.
func (f *triageFixture) run(ctx context.Context) error {
	cfg := testConfig()
	cfg.Triage = true

	return New(Config{
		Store: f.store, Tracker: f.tracker, Forge: f.forge, Runtime: f.runtime, Advisor: f.advisor, TriageTracker: f.changes,
		PollInterval: time.Millisecond, PullRequestInterval: time.Nanosecond, BacklogInterval: f.backlogEvery,
		Clock: &tickingClock{}, Hints: claude.Hints{},
		inline: f.inline,
		OnEvent: func(e core.Event, s *core.State) {
			f.events = append(f.events, e)
			f.state = *s
		},
	}).Run(ctx, cfg)
}

// labeled makes the tracker report issue 7, which the user opened, with labels, for one read.
func (f *triageFixture) labeled(labels ...string) *mock.Call {
	return f.labeledBy(core.Author{Login: "me", Relation: core.AuthorOwner}, labels...)
}

// labeledBy makes the tracker report issue 7, which author opened, with labels, for one read.
func (f *triageFixture) labeledBy(author core.Author, labels ...string) *mock.Call {
	return f.tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(core.BacklogRead{
		Backlog: core.BacklogObserved{Repo: "o/r", Viewer: "me", OpenIssues: []int{7}, Tasks: []int{7}},
		Tasks:   []core.TaskObserved{{Number: 7, Title: "Issue", Labels: labels, Author: &author}},
	}, nil).Once()
}

// judges expects one session about issue 7.
func (f *triageFixture) judges(err error, verdicts ...core.TriageVerdict) {
	facts := core.TriageFacts{Issues: map[int]core.IssueFacts{7: {Number: 7}}}
	seven := mock.MatchedBy(func(cmd core.RunTriage) bool { return len(cmd.Tasks) == 1 && cmd.Tasks[0].Issue == 7 })

	f.changes.EXPECT().ReadTriageFacts(mock.Anything, seven).Return(facts, nil).Once()
	f.advisor.EXPECT().Triage(mock.Anything, seven, &facts).Return(verdicts, err).Once()

	// The issue is looked at again before a verdict is applied.
	if len(verdicts) > 0 {
		f.labeled("needs-triage")
	}
}

// looks expects one look at issue 7 before its verdict is applied.
func (f *triageFixture) looks(state *core.IssueState, err error) {
	f.changes.EXPECT().ReadIssue(mock.Anything, "o/r", 7, mock.Anything).Return(*state, err).Once()
}

// changed returns the names of the calls that changed GitHub, in order.
func (f *triageFixture) changed() []string {
	var names []string

	for i := range f.changes.Calls {
		if name := f.changes.Calls[i].Method; name != "ReadIssue" && name != "ReadTriageFacts" {
			names = append(names, name)
		}
	}

	return names
}

var (
	waitsForTriage = core.IssueState{Open: true, Labels: []string{"Needs-Triage"}}
	reviewSeven    = core.TriageVerdict{Issue: 7, Decision: core.TriageReview, Question: "Do we want it?", Reason: "Unclear."}
	duplicateSeven = core.TriageVerdict{Issue: 7, Decision: core.TriageDuplicate, Original: 3, Reason: "Same crash.", Detail: "On Linux."}
	acceptSeven    = core.TriageVerdict{Issue: 7, Decision: core.TriageAccept, Reason: "A real bug."}
)

func TestEngine_Triage_AcceptedIssueStarts(t *testing.T) {
	f := newTriageFixture(t)
	f.labeled("needs-triage")
	f.judges(nil, acceptSeven)
	f.looks(&waitsForTriage, nil)
	f.changes.EXPECT().CommentIssue(mock.Anything, "o/r", 7, mock.Anything).Return(nil).Once()
	f.changes.EXPECT().RemoveLabel(mock.Anything, "o/r", 7, "needs-triage").Return(nil).Once()
	f.labeled().Times(2)
	f.starts(7, core.WorkerRef{ID: testID}, nil)
	f.observes(7, nil, finished(7, core.ResultStopped))

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, core.ReasonDone, f.state.Run.FinishReason)
	assert.Subset(t, f.types(), []core.EventType{
		core.EventTriageStarted, core.EventTriageFinished, core.EventVerdictApplied, core.EventWorkerStarted,
	})
	assert.Equal(t, []string{"CommentIssue", "RemoveLabel"}, f.changed())
	assert.Equal(t, f.state.Triage, f.replayed(t).Triage)
}

// An issue of a stranger that the session accepts gets the label for a review, and no worker, before the user removes it.
func TestEngine_Triage_AcceptedIssueOfAStranger(t *testing.T) {
	stranger := core.Author{Login: "ann", Relation: "none"}

	f := newTriageFixture(t)
	f.labeledBy(stranger, "needs-triage")
	f.judges(nil, acceptSeven)
	f.looks(&waitsForTriage, nil)
	f.changes.EXPECT().CommentIssue(mock.Anything, "o/r", 7, mock.MatchedBy(func(body string) bool {
		return strings.Contains(body, "ann, is not part of the project") && strings.Contains(body, acceptSeven.Reason)
	})).Return(nil).Once()
	f.changes.EXPECT().AddLabel(mock.Anything, "o/r", 7, mock.MatchedBy(func(l core.Label) bool { return l.Name == "needs-review" })).
		Return(nil).Once()
	f.changes.EXPECT().RemoveLabel(mock.Anything, "o/r", 7, "needs-triage").Return(nil).Once()
	f.labeledBy(stranger, "needs-review")

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, core.ReasonNothingReady, f.state.Run.FinishReason)
	assert.NotContains(t, f.types(), core.EventWorkerStarting)
	assert.Equal(t, f.state.Triage, f.replayed(t).Triage)

	f.labeledBy(stranger).Times(2)
	f.starts(7, core.WorkerRef{ID: testID}, nil)
	f.observes(7, nil, finished(7, core.ResultStopped))

	require.NoError(t, f.run(t.Context()))
	assert.Contains(t, f.types(), core.EventWorkerStarted, "the user removed the label")
}

func TestEngine_Triage_ReviewSwapsTheLabelsLast(t *testing.T) {
	f := newTriageFixture(t)
	f.labeled("needs-triage")
	f.judges(nil, reviewSeven)
	f.looks(&waitsForTriage, nil)
	f.changes.EXPECT().CommentIssue(mock.Anything, "o/r", 7, mock.Anything).Return(nil).Once()
	f.changes.EXPECT().AddLabel(mock.Anything, "o/r", 7, mock.MatchedBy(func(l core.Label) bool { return l.Name == "needs-review" })).
		Return(nil).Once()
	f.changes.EXPECT().RemoveLabel(mock.Anything, "o/r", 7, "needs-triage").Return(nil).Once()
	f.labeled("needs-review")

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, []string{"CommentIssue", "AddLabel", "RemoveLabel"}, f.changed())
	assert.Contains(t, f.types(), core.EventAttentionOpened)
}

// A run that was stopped after the comment goes on with the labels, and says nothing twice.
func TestEngine_Triage_ResumedAfterTheComment(t *testing.T) {
	f := newTriageFixture(t)
	ctx, cancel := context.WithCancel(t.Context())

	f.labeled("needs-triage")
	f.judges(nil, reviewSeven)
	f.looks(&waitsForTriage, nil)

	var marker string

	f.changes.EXPECT().CommentIssue(mock.Anything, "o/r", 7, mock.Anything).Return(nil).Once()
	f.changes.EXPECT().AddLabel(mock.Anything, "o/r", 7, mock.Anything).
		RunAndReturn(func(ctx context.Context, _ string, _ int, _ core.Label) error {
			cancel()

			return ctx.Err()
		}).Once()

	require.NoError(t, f.run(ctx))
	require.Error(t, ctx.Err())

	f.labeled("needs-triage")
	f.changes.EXPECT().ReadIssue(mock.Anything, "o/r", 7, mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, _ int, m string) (core.IssueState, error) {
			marker = m
			s := waitsForTriage
			s.Commented = true

			return s, nil
		}).Once()
	f.changes.EXPECT().AddLabel(mock.Anything, "o/r", 7, mock.Anything).Return(nil).Once()
	f.changes.EXPECT().RemoveLabel(mock.Anything, "o/r", 7, "needs-triage").Return(nil).Once()
	f.labeled("needs-review")

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, []string{"CommentIssue", "AddLabel", "AddLabel", "RemoveLabel"}, f.changed())

	for i := range f.changes.Calls {
		if call := &f.changes.Calls[i]; call.Method == "CommentIssue" {
			assert.Contains(t, call.Arguments.String(3), marker, "the marker that is looked for is that of the comment")
		}
	}
}

func TestEngine_Triage_ChangeIssue(t *testing.T) {
	failure := errors.New("HTTP 502")
	done := core.IssueState{Open: true, Commented: true}

	tests := []struct {
		read    error
		comment error
		name    string
		want    core.VerdictOutcome
		state   core.IssueState
	}{
		{name: "closed", state: core.IssueState{Labels: []string{"needs-triage"}}, want: core.VerdictLeftAlone},
		{name: "lost the label", state: core.IssueState{Open: true}, want: core.VerdictLeftAlone},
		{name: "not recorded before", state: done, want: core.VerdictApplied},
		{name: "not read", read: failure},
		{name: "not commented", state: waitsForTriage, comment: failure},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTriageFixture(t)
			f.looks(&tt.state, tt.read)

			if tt.comment != nil {
				f.changes.EXPECT().CommentIssue(mock.Anything, "o/r", 7, "text").Return(tt.comment).Once()
			}

			e := New(Config{TriageTracker: f.changes})
			got, err := e.changeIssue(t.Context(), &core.ApplyVerdict{Repo: "o/r", Issue: 7, Comment: "text", RemoveLabel: "needs-triage"},
				&core.VerdictScope{})

			assert.Equal(t, tt.want, got.Outcome)

			if tt.want == "" {
				require.ErrorIs(t, err, failure)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// GitHub refuses the calls of the triage for a while: that is no try of a session and no failure of a verdict.
func TestEngine_Triage_RateLimited(t *testing.T) {
	// The clock of the engine moves on by a millisecond with each look at it.
	limit := func(reset time.Duration) error {
		return &core.RateLimitError{Err: errors.New("secondary rate limit"), Reset: startTime.Add(reset)}
	}

	f := newTriageFixture(t)
	f.labeled("needs-triage")
	f.changes.EXPECT().ReadTriageFacts(mock.Anything, mock.Anything).Return(core.TriageFacts{}, limit(40*time.Millisecond)).Once()
	f.judges(nil, reviewSeven)
	f.looks(&core.IssueState{}, limit(400*time.Millisecond))
	f.looks(&waitsForTriage, nil)
	f.changes.EXPECT().CommentIssue(mock.Anything, "o/r", 7, mock.Anything).Return(nil).Once()
	f.changes.EXPECT().AddLabel(mock.Anything, "o/r", 7, mock.Anything).Return(nil).Once()
	f.changes.EXPECT().RemoveLabel(mock.Anything, "o/r", 7, "needs-triage").Return(nil).Once()
	f.labeled("needs-triage").Times(2)
	f.labeled("needs-review")

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	require.NoError(t, f.run(ctx))
	require.NoError(t, ctx.Err())
	assert.Contains(t, f.types(), core.EventProviderDegraded)
	assert.NotContains(t, f.types(), core.EventVerdictFailed)
	assert.Empty(t, f.state.Degraded)
	assert.Zero(t, f.state.Triage.Issues[7].Tries)
	assert.Equal(t, core.VerdictApplied, f.state.Triage.Issues[7].Outcome)
}

// Whatever goes wrong with the session, the issue is judged once more and then left to the user.
func TestEngine_Triage_SessionFails(t *testing.T) {
	f := newTriageFixture(t)
	f.labeled("needs-triage").Times(0) // any number
	f.judges(errors.New("no luck"))
	f.changes.EXPECT().ReadTriageFacts(mock.Anything, mock.Anything).Return(core.TriageFacts{}, errors.New("HTTP 502")).
		Times(maxFactsFailures)

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, core.ReasonNothingReady, f.state.Run.FinishReason)
	assert.Equal(t, 2, f.state.Triage.Issues[7].Tries)
	assert.Equal(t, "HTTP 502", f.state.Triage.Issues[7].Reason, "a read that fails again and again counts as well")
	assert.Empty(t, f.changed())
}

// While a verdict is applied beside the loop the backlog is not read: it could show the issue halfway.
func TestEngine_Triage_BacklogWaitsForVerdicts(t *testing.T) {
	f := newTriageFixture(t)
	f.inline, f.backlogEvery = false, time.Nanosecond

	applying := atomic.Bool{}

	f.tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).
		RunAndReturn(func(context.Context, string, string, int) (core.BacklogRead, error) {
			assert.False(t, applying.Load())

			label := "needs-triage"
			if len(f.state.Triage.Verdicts) > 0 {
				label = "needs-review"
			}

			return core.BacklogRead{
				Backlog: core.BacklogObserved{Repo: "o/r", Viewer: "me", OpenIssues: []int{7}, Tasks: []int{7}},
				Tasks:   []core.TaskObserved{{Number: 7, Title: "Issue", Labels: []string{label}}},
			}, nil
		})
	f.changes.EXPECT().ReadTriageFacts(mock.Anything, mock.Anything).Return(core.TriageFacts{}, nil).Once()
	f.advisor.EXPECT().Triage(mock.Anything, mock.Anything, mock.Anything).Return([]core.TriageVerdict{reviewSeven}, nil).Once()
	f.looks(&waitsForTriage, nil)
	f.changes.EXPECT().CommentIssue(mock.Anything, "o/r", 7, mock.Anything).
		RunAndReturn(func(context.Context, string, int, string) error {
			applying.Store(true)
			time.Sleep(30 * time.Millisecond)
			applying.Store(false)

			return nil
		}).Once()
	f.changes.EXPECT().AddLabel(mock.Anything, "o/r", 7, mock.Anything).Return(nil).Once()
	f.changes.EXPECT().RemoveLabel(mock.Anything, "o/r", 7, "needs-triage").Return(nil).Once()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	require.NoError(t, f.run(ctx))
	require.NoError(t, ctx.Err())
	assert.Equal(t, core.ReasonNothingReady, f.state.Run.FinishReason)
}

// The run is interrupted while a session goes on beside the loop. That is no try, and the next run starts a new one.
func TestEngine_Triage_Interrupted(t *testing.T) {
	f := newTriageFixture(t)
	f.inline = false

	ctx, cancel := context.WithCancel(t.Context())

	f.labeled("needs-triage")
	f.changes.EXPECT().ReadTriageFacts(mock.Anything, mock.Anything).Return(core.TriageFacts{}, nil).Once()
	f.advisor.EXPECT().Triage(mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(ctx context.Context, _ core.RunTriage, _ *core.TriageFacts) ([]core.TriageVerdict, error) {
			cancel()
			<-ctx.Done()

			return nil, ctx.Err()
		}).Once()

	require.NoError(t, f.run(ctx))
	require.Error(t, ctx.Err())
	assert.NotContains(t, f.types(), core.EventTriageFinished)
	assert.Equal(t, []int{7}, f.state.Triage.Judging)
}

// changedIssues returns the calls that changed GitHub with the issue they changed, in order.
func (f *triageFixture) changedIssues() []string {
	var calls []string

	for i := range f.changes.Calls {
		c := &f.changes.Calls[i]
		if c.Method != "ReadIssue" && c.Method != "ReadTriageFacts" {
			calls = append(calls, fmt.Sprintf("%s %d", c.Method, c.Arguments.Int(2)))
		}
	}

	return calls
}

// allows expects any changes of issues and the read of the original of the duplicate.
func (f *triageFixture) allows(original *core.IssueState) {
	f.changes.EXPECT().ReadIssue(mock.Anything, "o/r", 3, mock.Anything).Return(*original, nil).Maybe()
	f.changes.EXPECT().CommentIssue(mock.Anything, "o/r", mock.Anything, mock.Anything).Return(nil).Maybe()
	f.changes.EXPECT().AddLabel(mock.Anything, "o/r", 7, mock.Anything).Return(nil).Maybe()
	f.changes.EXPECT().RemoveLabel(mock.Anything, "o/r", 7, "needs-triage").Return(nil).Maybe()
}

// gone makes the tracker report that issue 7 is closed, for one read.
func (f *triageFixture) gone() {
	f.tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).
		Return(core.BacklogRead{Backlog: core.BacklogObserved{Repo: "o/r", Viewer: "me"}}, nil).Once()
}

func TestEngine_Triage_DuplicateIsClosed(t *testing.T) {
	f := newTriageFixture(t)
	f.labeled("needs-triage")
	f.judges(nil, duplicateSeven)
	f.looks(&waitsForTriage, nil)
	f.allows(&core.IssueState{Exists: true, Open: true})
	f.changes.EXPECT().CloseDuplicate(mock.Anything, "o/r", 7, 3).Return(nil).Once()
	f.gone()

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, core.ReasonDone, f.state.Run.FinishReason)
	assert.Equal(t, []string{"CommentIssue 3", "CommentIssue 7", "CloseDuplicate 7", "RemoveLabel 7"}, f.changedIssues())
	assert.NotContains(t, f.types(), core.EventIssueChanged, "it is not reported as gone as well")
	assert.Equal(t, f.state.Triage, f.replayed(t).Triage)
}

// The original was closed since it was judged: a person is asked, and nothing is closed.
func TestEngine_Triage_OriginalWasClosed(t *testing.T) {
	f := newTriageFixture(t)
	f.labeled("needs-triage").Times(2)
	f.judges(nil, duplicateSeven)
	f.looks(&waitsForTriage, nil)
	f.looks(&waitsForTriage, nil)
	f.allows(&core.IssueState{Exists: true})
	f.labeled("needs-review")

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, []string{"CommentIssue 7", "AddLabel 7", "RemoveLabel 7"}, f.changedIssues())
	assert.Equal(t, "#3 is closed. Does it really cover this issue?", f.state.Triage.Verdicts[0].Question)
}

// The original got a pull request that the backlog did not show yet: a person is asked, and the original is not touched.
func TestEngine_Triage_OriginalIsInProgress(t *testing.T) {
	const url = "https://github.com/o/r/pull/40"

	f := newTriageFixture(t)
	f.labeled("needs-triage").Times(2)
	f.judges(nil, duplicateSeven)
	f.looks(&waitsForTriage, nil)
	f.looks(&waitsForTriage, nil)
	f.allows(&core.IssueState{Exists: true, Open: true, HasPR: true, PRURL: url})
	f.labeled("needs-review")

	require.NoError(t, f.run(t.Context()))
	assert.Equal(t, []string{"CommentIssue 7", "AddLabel 7", "RemoveLabel 7"}, f.changedIssues())
	assert.Equal(t, "#3 is already being worked on in "+url+". Does that cover this, which is to be checked and not a "+
		"requirement: On Linux.", f.state.Triage.Verdicts[0].Question)
	assert.Equal(t, f.state.Triage, f.replayed(t).Triage)
}

// Wherever a run is stopped, the next one makes the steps that are missing, and no comment twice.
func TestEngine_Triage_DuplicateSteps(t *testing.T) {
	failure := errors.New("HTTP 502")
	open := core.IssueState{Exists: true, Open: true}
	commented := core.IssueState{Exists: true, Open: true, Commented: true}
	labels := []string{"needs-triage"}

	tests := []struct {
		fails         string
		name          string
		want          core.VerdictOutcome
		wantPR        string
		wantMilestone string
		calls         []string
		issue         core.IssueState
		original      core.IssueState
		milestone     int
		noDetail      bool
		outsider      bool
		inProgress    bool
		waits         bool
	}{
		{
			name: "from the start", issue: core.IssueState{Exists: true, Open: true, Labels: labels}, original: open,
			calls: []string{"CommentIssue 3", "CommentIssue 7", "CloseDuplicate 7", "RemoveLabel 7"}, want: core.VerdictClosedDuplicate,
		},
		{
			name: "nothing new for the original", issue: core.IssueState{Exists: true, Open: true, Labels: labels}, original: open,
			noDetail: true, calls: []string{"CommentIssue 7", "CloseDuplicate 7", "RemoveLabel 7"}, want: core.VerdictClosedDuplicate,
		},
		{
			name: "after the comment on the original", issue: core.IssueState{Exists: true, Open: true, Labels: labels}, original: commented,
			calls: []string{"CommentIssue 7", "CloseDuplicate 7", "RemoveLabel 7"}, want: core.VerdictClosedDuplicate,
		},
		{
			name: "after both comments", issue: core.IssueState{Exists: true, Open: true, Commented: true, Labels: labels}, original: commented,
			calls: []string{"CloseDuplicate 7", "RemoveLabel 7"}, want: core.VerdictClosedDuplicate,
		},
		{
			name: "after the close", issue: core.IssueState{Exists: true, Commented: true, Labels: labels},
			calls: []string{"RemoveLabel 7"}, want: core.VerdictClosedDuplicate,
		},
		{name: "after everything", issue: core.IssueState{Exists: true, Commented: true}, want: core.VerdictClosedDuplicate},
		{name: "closed by someone else", issue: core.IssueState{Exists: true, Labels: labels}, want: core.VerdictLeftAlone},
		{name: "lost the label", issue: commented, want: core.VerdictLeftAlone},
		{
			name: "reopened after an earlier close", want: core.VerdictLeftAlone, calls: []string{"RemoveLabel 7"},
			issue: core.IssueState{Exists: true, Open: true, Commented: true, Reopened: true, Labels: labels},
		},
		{
			name: "has a pull request", issue: core.IssueState{Exists: true, Open: true, HasPR: true, Labels: labels},
			want: core.VerdictLeftAlone,
		},
		{
			name: "original closed", issue: core.IssueState{Exists: true, Open: true, Commented: true, Labels: labels},
			original: core.IssueState{Exists: true, Commented: true}, want: core.VerdictOriginalClosed,
		},
		{name: "no original", issue: core.IssueState{Exists: true, Open: true, Labels: labels}, want: core.VerdictOriginalMissing},
		{
			name: "original has a worker", issue: core.IssueState{Exists: true, Open: true, Labels: labels}, original: open,
			inProgress: true, want: core.VerdictOriginalInProgress, wantPR: "the run's",
		},
		{
			name: "original got a pull request", issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Open: true, HasPR: true, PRURL: "GitHub's"},
			want:     core.VerdictOriginalInProgress, wantPR: "GitHub's",
		},
		{
			name: "original has a worker and a pull request", issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Open: true, HasPR: true, PRURL: "GitHub's"}, inProgress: true,
			want: core.VerdictOriginalInProgress, wantPR: "GitHub's",
		},
		{
			name:  "original is worked on after both comments",
			issue: core.IssueState{Exists: true, Open: true, Commented: true, Labels: labels}, original: commented,
			inProgress: true, want: core.VerdictOriginalInProgress, wantPR: "the run's",
		},
		{
			name: "nothing new for an original with a pull request", issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Open: true, HasPR: true, PRURL: "GitHub's"}, noDetail: true,
			calls: []string{"CommentIssue 7", "CloseDuplicate 7", "RemoveLabel 7"}, want: core.VerdictClosedDuplicate,
		},
		{
			name: "closed original with a worker", issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true}, inProgress: true, want: core.VerdictOriginalClosed,
		},
		{
			name: "after the close, original has a worker", issue: core.IssueState{Exists: true, Commented: true}, inProgress: true,
			want: core.VerdictClosedDuplicate,
		},
		{
			name: "original in the milestone of the run, whatever its title is now", milestone: 1,
			issue:    core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Open: true, Milestone: "renamed", MilestoneNumber: 1},
			calls:    []string{"CommentIssue 3", "CommentIssue 7", "CloseDuplicate 7", "RemoveLabel 7"}, want: core.VerdictClosedDuplicate,
		},
		{
			name: "original in another milestone", milestone: 1, issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Open: true, Milestone: "v2", MilestoneNumber: 2},
			want:     core.VerdictOriginalOutside, wantMilestone: "v2",
		},
		{
			name: "original in no milestone", milestone: 1, issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: open, noDetail: true, want: core.VerdictOriginalOutside,
		},
		{
			name: "original in another milestone has a worker", milestone: 1, inProgress: true,
			issue:    core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Open: true, Milestone: "v2", MilestoneNumber: 2},
			want:     core.VerdictOriginalOutside, wantMilestone: "v2",
		},
		{
			name: "closed original in another milestone", milestone: 1, issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Milestone: "v2", MilestoneNumber: 2}, want: core.VerdictOriginalClosed,
		},
		{
			name: "after the close, original in another milestone", milestone: 1, issue: core.IssueState{Exists: true, Commented: true},
			original: core.IssueState{Exists: true, Open: true, Milestone: "v2", MilestoneNumber: 2}, want: core.VerdictClosedDuplicate,
		},
		{
			name: "run without a milestone", issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Open: true, Milestone: "v2", MilestoneNumber: 2},
			calls:    []string{"CommentIssue 3", "CommentIssue 7", "CloseDuplicate 7", "RemoveLabel 7"}, want: core.VerdictClosedDuplicate,
		},
		{
			name: "author outside the project", issue: core.IssueState{Exists: true, Open: true, Labels: labels}, original: open,
			outsider: true, want: core.VerdictAuthorOutside,
		},
		{
			name: "author outside the project, original closed", issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true}, outsider: true, want: core.VerdictOriginalClosed,
		},
		{
			name: "author outside the project, after the close", issue: core.IssueState{Exists: true, Commented: true},
			original: open, outsider: true, want: core.VerdictClosedDuplicate,
		},
		{
			name: "original has the review label", issue: core.IssueState{Exists: true, Open: true, Labels: labels, Milestone: "v1"},
			original: core.IssueState{Exists: true, Open: true, Labels: []string{"Needs-Review"}}, noDetail: true,
			want: core.VerdictOriginalWaits,
		},
		{
			name: "original has the review label and a worker", inProgress: true, issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Open: true, Labels: []string{"needs-review"}}, want: core.VerdictOriginalWaits,
		},
		{
			name: "original was left to a person by an earlier session", waits: true, noDetail: true,
			issue: core.IssueState{Exists: true, Open: true, Labels: labels}, original: open, want: core.VerdictOriginalWaits,
		},
		{
			name: "original has the review label and is outside the milestone", milestone: 1,
			issue:    core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Open: true, Labels: []string{"needs-review"}, Milestone: "v2", MilestoneNumber: 2},
			want:     core.VerdictOriginalOutside, wantMilestone: "v2",
		},
		{
			name: "original had the review label removed since", issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Open: true, Labels: []string{"bug"}},
			calls:    []string{"CommentIssue 3", "CommentIssue 7", "CloseDuplicate 7", "RemoveLabel 7"}, want: core.VerdictClosedDuplicate,
		},
		{
			name: "closed original has the review label", issue: core.IssueState{Exists: true, Open: true, Labels: labels},
			original: core.IssueState{Exists: true, Labels: []string{"needs-review"}}, want: core.VerdictOriginalClosed,
		},
		{
			name: "after the close, original has the review label", issue: core.IssueState{Exists: true, Commented: true},
			original: core.IssueState{Exists: true, Open: true, Labels: []string{"needs-review"}}, want: core.VerdictClosedDuplicate,
		},
		{
			name: "not closed", issue: core.IssueState{Exists: true, Open: true, Labels: labels}, original: open, fails: "CloseDuplicate",
			calls: []string{"CommentIssue 3", "CommentIssue 7", "CloseDuplicate 7"},
		},
		{
			name: "label stays", issue: core.IssueState{Exists: true, Commented: true, Labels: labels}, fails: "RemoveLabel",
			calls: []string{"RemoveLabel 7"},
		},
		{
			name: "original not commented", issue: core.IssueState{Exists: true, Open: true, Labels: labels}, original: open,
			fails: "CommentIssue", calls: []string{"CommentIssue 3"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := func(method string) error {
				if tt.fails == method {
					return failure
				}

				return nil
			}

			tt.issue.MilestoneNumber = tt.milestone
			scope := core.NewVerdictScope(&core.State{Backlog: core.Backlog{Milestone: "v1", MilestoneNumber: tt.milestone}})

			if tt.milestone == 0 {
				scope = core.VerdictScope{}
			}

			f := newTriageFixture(t)
			f.changes.EXPECT().ReadIssue(mock.Anything, "o/r", 7, "m7").Return(tt.issue, nil).Once()
			f.changes.EXPECT().ReadIssue(mock.Anything, "o/r", 3, "m3").Return(tt.original, nil).Maybe()
			f.changes.EXPECT().CommentIssue(mock.Anything, "o/r", 3, "detail").Return(result("CommentIssue")).Maybe()
			f.changes.EXPECT().CommentIssue(mock.Anything, "o/r", 7, "reason").Return(nil).Maybe()
			f.changes.EXPECT().CloseDuplicate(mock.Anything, "o/r", 7, 3).Return(result("CloseDuplicate")).Maybe()
			f.changes.EXPECT().RemoveLabel(mock.Anything, "o/r", 7, "needs-triage").Return(result("RemoveLabel")).Maybe()

			p := core.ApplyVerdict{
				Repo: "o/r", Issue: 7, Decision: core.TriageDuplicate, Comment: "reason", Marker: "m7", RemoveLabel: "needs-triage",
				Duplicate: &core.DuplicateOf{Original: 3, Comment: "detail", Marker: "m3"},
			}
			if tt.noDetail {
				p.Duplicate.Comment = ""
			}

			if tt.inProgress {
				p.Duplicate.InProgress, p.Duplicate.PullRequest = true, "the run's"
			}

			p.Duplicate.Waits = tt.waits
			p.Duplicate.Outsider = tt.outsider

			e := New(Config{TriageTracker: f.changes})
			got, err := e.changeIssue(t.Context(), &p, &scope)

			assert.Equal(t, tt.want, got.Outcome)
			assert.Equal(t, tt.wantPR, got.PullRequest)
			assert.Equal(t, tt.wantMilestone, got.Milestone)
			assert.Equal(t, tt.calls, f.changedIssues())

			if tt.fails == "" {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, failure)
			}
		})
	}
}

// The worker of the original goes on while a verdict waits for its turn: what counts is how far it is then.
func TestEngine_Triage_OriginalChangesWhileTheVerdictWaits(t *testing.T) {
	const url = "https://github.com/o/r/pull/40"

	stale := core.ApplyVerdict{
		Repo: "o/r", Issue: 7, Decision: core.TriageDuplicate, Comment: "reason", Marker: "m7", RemoveLabel: "needs-triage",
		Duplicate: &core.DuplicateOf{Original: 3, Comment: "detail", Marker: "m3", InProgress: true},
	}

	for name, tt := range map[string]struct {
		result core.WorkerFinished
		want   []string
		asks   bool
	}{
		"pull request": {result: core.WorkerFinished{Status: core.ResultPROpen, PRURL: url}, asks: true},
		"stopped": {
			result: core.WorkerFinished{Status: core.ResultStopped},
			want:   []string{"CommentIssue 3", "CommentIssue 7", "CloseDuplicate 7", "RemoveLabel 7"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTriageFixture(t)
			f.looks(&waitsForTriage, nil)
			f.allows(&core.IssueState{Exists: true, Open: true})
			f.changes.EXPECT().CloseDuplicate(mock.Anything, "o/r", 7, 3).Return(nil).Maybe()

			verdict := duplicateSeven
			e := New(Config{Store: f.store, TriageTracker: f.changes, Clock: &tickingClock{}, inline: true})
			e.state.Run = core.Run{Started: true, Config: core.RunConfig{Triage: true}}
			e.state.Workers = map[int]core.Worker{3: {Issue: 3, Phase: core.PhaseFinished, Result: &tt.result}}
			e.state.Triage.Issues = map[int]core.TriagedIssue{7: {Verdict: &verdict, Key: "k"}}

			p := stale
			duplicate := *stale.Duplicate
			p.Duplicate = &duplicate
			e.verdicts = []core.ApplyVerdict{p}

			require.NoError(t, e.nextVerdict(t.Context()))
			assert.Equal(t, tt.want, f.changedIssues())

			if tt.asks {
				assert.Contains(t, e.state.Triage.Issues[7].Verdict.Question, "#3 is already being worked on in "+url+". ")
			}
		})
	}
}

func TestEngine_Triage_OriginalNotRead(t *testing.T) {
	failure := errors.New("HTTP 502")

	f := newTriageFixture(t)
	f.looks(&waitsForTriage, nil)
	f.changes.EXPECT().ReadIssue(mock.Anything, "o/r", 3, "m3").Return(core.IssueState{}, failure).Once()

	e := New(Config{TriageTracker: f.changes})
	_, err := e.changeIssue(t.Context(), &core.ApplyVerdict{
		Repo: "o/r", Issue: 7, RemoveLabel: "needs-triage", Duplicate: &core.DuplicateOf{Original: 3, Marker: "m3"},
	}, &core.VerdictScope{})
	require.ErrorIs(t, err, failure)
	assert.Empty(t, f.changedIssues())
}

// appliedTo applies verdict to issue 7, which GitHub shows as issue, in a run of the user "me" and the milestone 4, titled v1
// at the last read of the backlog. It returns the outcome that was recorded.
func (f *triageFixture) appliedTo(t *testing.T, verdict *core.TriageVerdict, issue *core.IssueState) core.VerdictOutcome {
	t.Helper()

	f.looks(issue, nil)
	f.allows(&core.IssueState{Exists: true, Open: true, Milestone: "v1", MilestoneNumber: 4})
	f.changes.EXPECT().CloseDuplicate(mock.Anything, "o/r", 7, 3).Return(nil).Maybe()

	e := New(Config{Store: f.store, TriageTracker: f.changes, Clock: &tickingClock{}, inline: true})
	e.state.Run = core.Run{Started: true, Config: core.RunConfig{Triage: true}}
	e.state.Backlog = core.Backlog{Repo: "o/r", Viewer: "me", Milestone: "v1", MilestoneNumber: 4}
	e.state.Triage.Issues = map[int]core.TriagedIssue{7: {Verdict: verdict, Key: "k"}}

	cmd := core.ApplyVerdict{Repo: "o/r", Issue: 7, Decision: verdict.Decision, Comment: "reason", Marker: "m7", RemoveLabel: "needs-triage"}

	switch verdict.Decision {
	case core.TriageReview:
		cmd.AddLabel = &core.Label{Name: "needs-review"}
	case core.TriageDuplicate:
		cmd.Duplicate = &core.DuplicateOf{Original: 3, Comment: "detail", Marker: "m3"}
	default:
	}

	e.verdicts = []core.ApplyVerdict{cmd}
	require.NoError(t, e.nextVerdict(t.Context()))

	return e.state.Triage.Issues[7].Outcome
}

// What happened to an issue since the backlog was read stops every verdict, also one that was cut short after the comment.
func TestEngine_Triage_IssueLeftTheScope(t *testing.T) {
	verdicts := map[core.TriageVerdict][]string{
		acceptSeven:    {"CommentIssue 7", "RemoveLabel 7"},
		reviewSeven:    {"CommentIssue 7", "AddLabel 7", "RemoveLabel 7"},
		duplicateSeven: {"CommentIssue 3", "CommentIssue 7", "CloseDuplicate 7", "RemoveLabel 7"},
	}

	for _, tt := range []struct {
		change func(i *core.IssueState)
		name   string
		stays  bool
	}{
		{name: "nothing happened", change: func(*core.IssueState) {}, stays: true},
		{name: "assigned to the user, too", change: func(i *core.IssueState) { i.Assignees = []string{"ann", "Me"} }, stays: true},
		{name: "milestone renamed", change: func(i *core.IssueState) { i.Milestone = "v2" }, stays: true},
		{name: "assigned to someone else", change: func(i *core.IssueState) { i.Assignees = []string{"ann"} }},
		{name: "open pull request", change: func(i *core.IssueState) { i.HasPR = true }},
		{name: "another milestone", change: func(i *core.IssueState) { i.MilestoneNumber = 5 }},
		{name: "no milestone", change: func(i *core.IssueState) { i.Milestone, i.MilestoneNumber = "", 0 }},
	} {
		for verdict, changes := range verdicts {
			t.Run(tt.name+"/"+string(verdict.Decision), func(t *testing.T) {
				issue := core.IssueState{Exists: true, Open: true, Labels: []string{"needs-triage"}, Milestone: "v1", MilestoneNumber: 4}
				tt.change(&issue)

				f := newTriageFixture(t)
				outcome := f.appliedTo(t, &verdict, &issue)

				if tt.stays {
					assert.NotEqual(t, core.VerdictLeftAlone, outcome)
					assert.Equal(t, changes, f.changedIssues())

					return
				}

				assert.Equal(t, core.VerdictLeftAlone, outcome)
				assert.Empty(t, f.changedIssues())

				issue.Commented = true
				f = newTriageFixture(t)
				assert.Equal(t, core.VerdictLeftAlone, f.appliedTo(t, &verdict, &issue), "after the comment")
				assert.Empty(t, f.changedIssues(), "after the comment")

				if verdict.Decision != core.TriageDuplicate {
					return
				}

				reopened := issue
				reopened.Reopened = true
				f = newTriageFixture(t)
				assert.Equal(t, core.VerdictLeftAlone, f.appliedTo(t, &verdict, &reopened), "reopened after the close")
				assert.Empty(t, f.changedIssues(), "reopened after the close")

				issue.Open = false
				f = newTriageFixture(t)
				assert.Equal(t, core.VerdictClosedDuplicate, f.appliedTo(t, &verdict, &issue), "after the close")
				assert.Equal(t, []string{"RemoveLabel 7"}, f.changedIssues(), "after the close")
			})
		}
	}
}
