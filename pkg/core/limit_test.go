package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// limited is what a session reports that ended at a limit called name that resets at the time reset after startTime, or at
// a time that is not known when reset is 0.
func limited(name string, reset time.Duration) TriageFinished {
	limit := UsageLimit{Name: name}
	if reset != 0 {
		limit.ResetsAt = startTime.Add(reset)
	}

	return TriageFinished{Reason: "You've hit your " + name, Limit: &limit}
}

func TestUsageLimitError(t *testing.T) {
	cause := errors.New("You've hit your weekly limit")
	err := fmt.Errorf("triage: %w", &UsageLimitError{Limit: UsageLimit{Name: "weekly limit"}, Err: cause})

	var limit *UsageLimitError

	require.ErrorAs(t, err, &limit)
	require.ErrorIs(t, err, cause)
	require.EqualError(t, limit, "You've hit your weekly limit")
	assert.EqualError(t, &UsageLimitError{Limit: limit.Limit}, "usage limit reached: weekly limit")
}

// The session ends 10 minutes after the start of the run.
func TestTriageLimit_Cap(t *testing.T) {
	const ended = 10 * time.Minute

	tests := []struct {
		name  string
		reset time.Duration
		until time.Duration // 0 when the issue is left to the user
	}{
		{name: "soon", reset: ended + time.Hour, until: ended + time.Hour},
		{name: "exactly 6 hours", reset: ended + 6*time.Hour, until: ended + 6*time.Hour},
		{name: "just above", reset: ended + 6*time.Hour + time.Second},
		{name: "not known"},
		{name: "in a moment", reset: ended + time.Second, until: ended + 5*time.Minute},
		{name: "just past", reset: ended - 5*time.Minute, until: ended + 5*time.Minute},
		{name: "long past", reset: ended - 5*time.Minute - time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := triagingRun(t, untriagedIssue(1))
			assert.Empty(t, s.judged(ended-time.Minute, []int{1}, limited("session limit", tt.reset)))

			l, ok := TriageLimited(&s.state)
			require.True(t, ok)
			assert.Equal(t, "session limit", l.Name)
			assert.Equal(t, tt.until != 0, l.Waits())
			assert.Zero(t, s.state.Triage.Issues[1].Tries, "it is no try")

			cmds := s.reads(ended+time.Second, untriagedIssue(1))

			if tt.until == 0 {
				assert.Equal(t, []string{"finish_run"}, cmds)
				assert.Len(t, issueAttention(&s.state), 1, "the user hears of it at once")
				assert.Empty(t, WaitingForLimit(&s.state))
				assert.False(t, TriageWaitOver(&s.state, startTime.Add(1000*time.Hour)))

				return
			}

			assert.Empty(t, cmds, "the run stays open")
			assert.Empty(t, issueAttention(&s.state))
			assert.Equal(t, []int{1}, WaitingForLimit(&s.state))
			assert.False(t, Triaging(&s.state))
			assert.True(t, startTime.Add(tt.until).Equal(l.Until), l.Until)

			assert.False(t, TriageWaitOver(&s.state, l.Until.Add(-time.Second)))
			assert.Empty(t, s.reads(tt.until-time.Second, untriagedIssue(1)))
			assert.True(t, TriageWaitOver(&s.state, l.Until))
			assert.Equal(t, []string{"run_triage"}, s.reads(tt.until, untriagedIssue(1)))
			assert.False(t, TriageWaitOver(&s.state, l.Until))
		})
	}
}

// A new issue joins the next session, and one that is ready starts meanwhile.
func TestTriageLimit_WaitGoesOnBesideTheRest(t *testing.T) {
	s, _ := triagingRun(t, untriagedIssue(1))
	s.judged(time.Minute, []int{1}, limited("session limit", time.Hour))

	assert.Equal(t, []string{"start_worker/3"},
		s.reads(5*time.Minute, untriagedIssue(1), untriagedIssue(2), TaskObserved{Number: 3, Title: "Issue"}))
	assert.Equal(t, []int{1, 2}, WaitingForLimit(&s.state))
	assert.Empty(t, issueAttention(&s.state))

	cmds := s.reads(time.Hour, untriagedIssue(1), untriagedIssue(2), TaskObserved{Number: 3, Title: "Issue"})
	assert.Contains(t, cmds, "run_triage")
	assert.Equal(t, []TriageTask{{Issue: 1}, {Issue: 2}}, payload[RunTriage](t, &s.state, "run_triage").Tasks)
}

// An issue that comes after the limit was met is the user's as well until the reset, and may be judged then. The ones of the
// session stay the user's.
func TestTriageLimit_LeftToTheUser(t *testing.T) {
	s, _ := triagingRun(t, untriagedIssue(1))
	s.judged(time.Minute, []int{1}, limited("weekly limit", 48*time.Hour))

	late := []TaskObserved{untriagedIssue(1), untriagedIssue(2)}
	assert.Equal(t, []string{"finish_run"}, s.reads(time.Hour, late...))
	assert.Len(t, issueAttention(&s.state), 2)

	assert.Equal(t, []string{"run_triage"}, s.reads(48*time.Hour, late...))
	assert.Equal(t, []TriageTask{{Issue: 2}}, payload[RunTriage](t, &s.state, "run_triage").Tasks)
	assert.Len(t, issueAttention(&s.state), 1)
}

// The verdicts that a session gave before it met the limit are used.
func TestTriageLimit_VerdictsAreKept(t *testing.T) {
	finished := limited("session limit", time.Hour)
	finished.Verdicts = []TriageVerdict{accept(1)}

	s, _ := triagingRun(t, untriagedIssue(1), untriagedIssue(2))
	s.judged(time.Minute, []int{1, 2}, finished)
	assert.True(t, VerdictWaits(&s.state, 1))
	assert.Equal(t, []string{"apply_verdict/1"}, s.reads(3*time.Minute, untriagedIssue(1), untriagedIssue(2)))
	assert.Equal(t, []int{2}, WaitingForLimit(&s.state))
}

// A session that failed otherwise before the limit counts, and so does one after it.
func TestTriageLimit_OtherFailuresCount(t *testing.T) {
	s, _ := triagingRun(t, untriagedIssue(1))
	s.judged(time.Minute, []int{1}, TriageFinished{Reason: "no luck"})
	s.reads(2*time.Minute, untriagedIssue(1))
	s.judged(3*time.Minute, []int{1}, limited("session limit", time.Hour))
	assert.Equal(t, 1, s.state.Triage.Issues[1].Tries)

	assert.Equal(t, []string{"run_triage"}, s.reads(time.Hour, untriagedIssue(1)))
	s.judged(time.Hour, []int{1}, TriageFinished{Reason: "no luck"})
	assert.Equal(t, 2, s.state.Triage.Issues[1].Tries)
	assert.Equal(t, []string{"finish_run"}, s.reads(2*time.Hour, untriagedIssue(1)))
}

func TestTriageLimit_Resumed(t *testing.T) {
	kiro := func(c *RunConfig) { c.Agent = "kiro" }
	off := func(c *RunConfig) { c.Triage = false }

	tests := []struct {
		change func(c *RunConfig)
		name   string
		want   []string
		reset  time.Duration
		at     time.Duration
		waits  bool
	}{
		{name: "before the reset", reset: time.Hour, at: 30 * time.Minute, waits: true},
		{name: "after the reset", reset: time.Hour, at: 2 * time.Hour, want: []string{"run_triage"}},
		{name: "left to the user", reset: 48 * time.Hour, at: time.Hour, want: []string{"run_triage"}},
		{name: "reset not known", at: time.Hour, want: []string{"run_triage"}},
		{name: "with another agent", reset: time.Hour, at: 30 * time.Minute, change: kiro, want: []string{"run_triage"}},
		{name: "without triage", reset: time.Hour, at: 30 * time.Minute, change: off, want: []string{"finish_run"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := triagingRun(t, untriagedIssue(1))
			s.judged(time.Minute, []int{1}, limited("session limit", tt.reset))
			s.reads(3*time.Minute, untriagedIssue(1))
			s.do(4*time.Minute, EventRunFinished, RunFinished{Reason: ReasonInterrupted})

			cfg := s.state.Run.Config
			if tt.change != nil {
				tt.change(&cfg)
			}

			s.do(tt.at, EventRunResumed, RunResumed{Config: cfg})

			_, limited := TriageLimited(&s.state)
			assert.Equal(t, tt.waits, limited)

			if cmds := s.reads(tt.at+time.Second, untriagedIssue(1)); tt.waits {
				assert.Empty(t, cmds)
				assert.Equal(t, []string{"run_triage"}, s.reads(tt.reset, untriagedIssue(1)))
			} else {
				assert.Equal(t, tt.want, cmds)
			}
		})
	}
}

// The engine tries an event on the state before the store gives it a time.
func TestTriageLimit_EventWithoutATime(t *testing.T) {
	for _, reset := range []time.Duration{0, time.Hour, 48 * time.Hour} {
		s, _ := triagingRun(t, untriagedIssue(1))
		s.do(time.Minute, EventTriageStarted, TriageStarted{Issues: []int{1}})

		raw, err := json.Marshal(limited("weekly limit", reset))
		require.NoError(t, err)

		_, _, err = Reduce(s.state, Event{Type: EventTriageFinished, Payload: raw})
		require.NoError(t, err)
	}
}
