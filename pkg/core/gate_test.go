package core

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// clock is a fake clock.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// pushTime is when the pull request of passing was pushed.
var pushTime = startTime.Add(-time.Hour)

// passing are the facts about a pull request of issue 1 that passes, pushed at pushTime.
func passing(change func(o *GateObserved)) GateObserved {
	o := GateObserved{
		Issue: 1, URL: "https://x/1", State: PullRequestOpen, Mergeable: MergeableYes, MergeStatus: "clean", Base: "main",
		Head: "abc", HeadAt: pushTime, UpdatedAt: pushTime, BaseHasChecks: true, Checks: []Check{{Name: "test", State: CheckPassed}},
	}

	if change != nil {
		change(&o)
	}

	return o
}

func TestGate(t *testing.T) {
	before, after := pushTime.Add(-time.Minute), pushTime.Add(time.Minute)

	checks := func(checks ...Check) func(o *GateObserved) {
		return func(o *GateObserved) { o.Checks = checks }
	}

	tests := []struct {
		change func(o *GateObserved)
		name   string
		want   string
	}{
		{name: "pass", want: "pass abc"},
		{name: "unknown", want: "unknown no network", change: func(o *GateObserved) { *o = GateObserved{Issue: 1, Reason: "no network"} }},
		{name: "merged", want: "merged", change: func(o *GateObserved) { o.State, o.Mergeable = PullRequestMerged, MergeableUnknown }},
		{name: "closed", want: "closed", change: func(o *GateObserved) { o.State, o.Draft = PullRequestClosed, true }},
		{name: "draft", want: "draft", change: func(o *GateObserved) { o.Draft, o.Mergeable = true, MergeableConflicting }},
		{
			name: "conflict before anything that the worker can also fix", want: "conflict main",
			change: func(o *GateObserved) {
				o.Mergeable = MergeableConflicting
				o.Checks[0].State = CheckFailed
				o.Reviews = []Review{{ChangesRequested: true, At: after}}
			},
		},
		{name: "dirty", want: "conflict main", change: func(o *GateObserved) { o.MergeStatus = MergeStatusDirty }},
		{
			name: "changes requested without review rules", want: "changes-requested",
			change: func(o *GateObserved) {
				o.Checks[0].State = CheckFailed
				o.Reviews = []Review{{Author: "a", At: after}, {Author: "b", At: after, ChangesRequested: true}}
			},
		},
		{
			name: "changes requested by the rules", want: "changes-requested",
			change: func(o *GateObserved) {
				o.ReviewDecision = ReviewChangesRequested
				o.Reviews = []Review{{ChangesRequested: true, At: pushTime}}
			},
		},
		{
			name: "changes requested before the last push", want: "pending review",
			change: func(o *GateObserved) { o.Reviews = []Review{{ChangesRequested: true, At: before}} },
		},
		{
			name: "changes requested, but the rules are met", want: "pass abc",
			change: func(o *GateObserved) {
				o.ReviewDecision = ReviewApproved
				o.Reviews = []Review{{ChangesRequested: true, At: after}}
			},
		},
		{name: "approved", want: "pass abc", change: func(o *GateObserved) { o.Reviews = []Review{{At: after}} }},
		{
			name: "red", want: "red a,c", change: checks(Check{Name: "c", State: CheckFailed}, Check{Name: "b", State: CheckPending},
				Check{Name: "a", State: CheckFailed}, Check{Name: "a", State: CheckFailed}),
		},
		{
			name: "a required check failed", want: "red a",
			change: checks(Check{Name: "a", State: CheckFailed, Required: true}, Check{Name: "b", State: CheckFailed}),
		},
		{
			name: "only checks that are not required failed", want: "pass abc",
			change: checks(
				Check{Name: "a", State: CheckPassed, Required: true}, Check{Name: "b", State: CheckFailed},
				Check{Name: "c", State: CheckPending},
			),
		},
		{
			name: "a required check is missing", want: "pending ci a",
			change: checks(Check{Name: "a", State: CheckPending, Required: true}, Check{Name: "b", State: CheckPassed}),
		},
		{
			name: "pending checks", want: "pending ci b,c",
			change: checks(Check{Name: "c", State: CheckPending}, Check{Name: "a", State: CheckPassed}, Check{Name: "b", State: CheckPending}),
		},
		{
			name: "only a check that waits for a person", want: "pending approval a",
			change: checks(Check{Name: "a", State: CheckNeedsUser}, Check{Name: "b", State: CheckPassed}),
		},
		{
			name: "checks that wait for a person", want: "pending approval a,b",
			change: checks(
				Check{Name: "b", State: CheckNeedsUser}, Check{Name: "a", State: CheckNeedsUser},
				Check{Name: "a", State: CheckNeedsUser},
			),
		},
		{
			name: "a failure wins over a wait for a person", want: "red c",
			change: checks(Check{Name: "a", State: CheckNeedsUser}, Check{Name: "c", State: CheckFailed}),
		},
		{
			name: "a check that runs comes before a wait for a person", want: "pending ci b",
			change: checks(Check{Name: "a", State: CheckNeedsUser}, Check{Name: "b", State: CheckPending}),
		},
		{
			name: "a wait for a person on a check that is not required", want: "pass abc",
			change: checks(Check{Name: "a", State: CheckPassed, Required: true}, Check{Name: "b", State: CheckNeedsUser}),
		},
		{
			name: "a required check that waits for a person while blocked", want: "pending approval test",
			change: func(o *GateObserved) { o.Checks[0].State, o.MergeStatus = CheckNeedsUser, MergeStatusBlocked },
		},
		{name: "behind", want: "behind main", change: func(o *GateObserved) { o.MergeStatus = MergeStatusBehind }},
		{
			name: "behind with checks that run", want: "pending ci test",
			change: func(o *GateObserved) { o.MergeStatus, o.Checks[0].State = MergeStatusBehind, CheckPending },
		},
		{
			name: "review required", want: "pending review",
			change: func(o *GateObserved) { o.MergeStatus, o.ReviewDecision = MergeStatusBlocked, ReviewRequired },
		},
		{name: "mergeable not known yet", want: "pending mergeable", change: func(o *GateObserved) { o.Mergeable = MergeableUnknown }},
		{name: "merge status not known yet", want: "pending mergeable", change: func(o *GateObserved) { o.MergeStatus = MergeStatusUnknown }},
		{name: "blocked", want: "pending blocked", change: func(o *GateObserved) { o.MergeStatus = MergeStatusBlocked }},
		{name: "unstable", want: "pass abc", change: func(o *GateObserved) { o.MergeStatus = "unstable" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := passing(tt.change)
			v := Gate(&o, startTime)

			assert.Equal(t, tt.want, v.String())
		})
	}
}

// More checks may come after the last change of a pull request, for longer when it has none while its base branch has.
func TestGate_AwaitsChecks(t *testing.T) {
	passed, required := []Check{{Name: "a", State: CheckPassed}}, []Check{{Name: "a", State: CheckPassed, Required: true}}

	tests := []struct {
		name          string
		want          string
		checks        []Check
		after         time.Duration
		updated       time.Duration
		baseHasChecks bool
	}{
		{name: "just pushed", baseHasChecks: true, want: "pending ci"},
		{name: "almost 15 minutes", baseHasChecks: true, after: 15*time.Minute - time.Second, want: "pending ci"},
		{name: "15 minutes", baseHasChecks: true, after: 15 * time.Minute, want: "pass abc"},
		{name: "an old commit pushed late", baseHasChecks: true, after: 20 * time.Minute, updated: 10 * time.Minute, want: "pending ci"},
		{name: "no checks in the repository, just pushed", after: 119 * time.Second, want: "pending ci"},
		{name: "no checks in the repository", after: 2 * time.Minute, want: "pass abc"},
		{name: "a check passed, just pushed", checks: passed, baseHasChecks: true, after: 119 * time.Second, want: "pending ci"},
		{name: "a check passed", checks: passed, baseHasChecks: true, after: 2 * time.Minute, want: "pass abc"},
		{name: "a required check passed, just pushed", checks: required, baseHasChecks: true, want: "pass abc"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := clock{now: pushTime}
			o := passing(func(o *GateObserved) {
				o.Checks, o.BaseHasChecks, o.UpdatedAt = tt.checks, tt.baseHasChecks, pushTime.Add(tt.updated)
			})

			c.now = c.now.Add(tt.after)
			v := Gate(&o, c.Now())

			assert.Equal(t, tt.want, v.String())
		})
	}
}
