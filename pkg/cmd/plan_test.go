package cmd

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/core/mocks"
	"github.com/ksysoev/muster/pkg/tracker/github"
)

// mixedBacklog is a read of ksysoev/muster with one issue of every status.
func mixedBacklog() core.BacklogRead {
	due := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
	m1 := &core.Milestone{Title: "Muster: 1 - Local orchestrator", DueOn: &due}

	return core.BacklogRead{
		Tasks: []core.TaskObserved{
			{Number: 3, Title: "Has a PR", ClosingPRs: []core.PullRef{{Number: 21, Open: true}}},
			{Number: 4, Title: "Not doing this", Labels: []string{"wontfix"}},
			{Number: 6, Title: "muster plan", Milestone: m1},
			{Number: 7, Title: "Run one worker", Milestone: m1, Body: "## Dependencies\n\n- #6\n"},
			{Number: 8, Title: "Someone else's", Assignees: []string{"alice"}},
			{Number: 9, Title: "Epic", OpenSubIssues: 3},
			{Number: 11, Title: "Merge gate", Milestone: m1, Body: "Blocked by: #7, #12"},
			{Number: 12, Title: "Attention items", Milestone: m1},
			{Number: 20, Title: "Old follow-up", Labels: []string{"follow-up", "needs-triage"}, Body: "Found in #5."},
			{Number: 22, Title: "Review me", Labels: []string{"needs-review"}, Body: "Blocked by: #7"},
		},
		Backlog: core.BacklogObserved{
			Repo: "ksysoev/muster", Viewer: "me",
			OpenIssues: []int{3, 4, 6, 7, 8, 9, 11, 12, 20, 22},
			Tasks:      []int{3, 4, 6, 7, 8, 9, 11, 12, 20, 22},
		},
	}
}

func TestRunPlan(t *testing.T) {
	tests := []struct {
		name      string
		milestone string
		want      string
		read      core.BacklogRead
		parallel  int
	}{
		{
			name:     "mixed backlog",
			read:     mixedBacklog(),
			parallel: 2,
			want: `repo: ksysoev/muster
scope: all open issues
issues: 10 (skipped 1, has-pr 1, assigned 1, tracking 1, needs-triage 1, needs-review 1, blocked 2, ready 2)

Ready, in start order:
  #6   muster plan
  #12  Attention items
With --parallel 2, 2 would run at once: #6, #12

Blocked:
  #7   blocked by #6      Run one worker
  #11  blocked by #7,#12  Merge gate

Waiting for you (never started):
  #20  needs-triage  follow-up of #5  Old follow-up
  #22  needs-review  blocked by #7    Review me

Excluded:
  #3  has-pr    #21                Has a PR
  #4  skipped   wontfix            Not doing this
  #8  assigned  alice              Someone else's
  #9  tracking  3 open sub-issues  Epic
`,
		},
		{
			name:      "more workers than ready issues",
			milestone: "1",
			read: core.BacklogRead{
				Tasks: []core.TaskObserved{{Number: 6, Title: "muster plan"}},
				Backlog: core.BacklogObserved{
					Repo: "ksysoev/muster", Milestone: "Muster: 1 - Local orchestrator", Viewer: "me",
					OpenIssues: []int{6, 30}, Tasks: []int{6},
				},
			},
			parallel: 5,
			want: `repo: ksysoev/muster
scope: milestone "Muster: 1 - Local orchestrator"
issues: 1 (ready 1)

Ready, in start order:
  #6  muster plan
With --parallel 5, 1 would run at once: #6
`,
		},
		{
			name: "nothing ready",
			read: core.BacklogRead{
				Tasks: []core.TaskObserved{{Number: 6, Title: "Waits", Labels: []string{"needs-triage"}}},
				Backlog: core.BacklogObserved{
					Repo: "ksysoev/muster", Viewer: "me", OpenIssues: []int{6}, Tasks: []int{6},
				},
			},
			parallel: 1,
			want: `repo: ksysoev/muster
scope: all open issues
issues: 1 (needs-triage 1)

With --parallel 1, nothing is ready to run.

Waiting for you (never started):
  #6  needs-triage  -  Waits
`,
		},
		{
			name: "empty backlog",
			read: core.BacklogRead{
				Backlog: core.BacklogObserved{Repo: "ksysoev/muster", Viewer: "me", OpenIssues: []int{}, Tasks: []int{}},
			},
			parallel: 1,
			want:     "repo: ksysoev/muster\nscope: all open issues\nNo open issues in scope.\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tracker := mocks.NewMockTracker(t)
			tracker.EXPECT().ReadBacklog(mock.Anything, "ksysoev/muster", tt.milestone, 0).Return(tt.read, nil)

			var out bytes.Buffer

			err := runPlan(context.Background(), &out, tracker, &fixedClock{}, "ksysoev/muster", tt.milestone, tt.parallel)

			require.NoError(t, err)
			assert.Equal(t, tt.want, out.String())
		})
	}
}

func TestRunPlan_TrackerError(t *testing.T) {
	tests := []struct {
		err  error
		name string
		want string
	}{
		{
			name: "gh not installed",
			err:  github.ErrGHNotFound,
			want: "failed to read the backlog of o/r: gh (GitHub CLI) not found in PATH: install it from https://cli.github.com",
		},
		{
			name: "gh logged out",
			err:  github.ErrNotLoggedIn,
			want: "failed to read the backlog of o/r: gh is not logged in: run gh auth login",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tracker := mocks.NewMockTracker(t)
			tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(core.BacklogRead{}, tt.err)

			var out bytes.Buffer

			err := runPlan(context.Background(), &out, tracker, &fixedClock{}, "o/r", "", 1)

			require.ErrorIs(t, err, tt.err)
			require.EqualError(t, err, tt.want)
			assert.Empty(t, out.String())
		})
	}
}

func TestCleanText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain", in: "muster plan: read the backlog", want: "muster plan: read the backlog"},
		{name: "tabs and line breaks", in: "a\tb\nc\r\nd e", want: "a b c  d e"},
		{name: "ANSI color", in: "\x1b[31mred\x1b[0m", want: "[31mred[0m"},
		{name: "OSC title and bell", in: "\x1b]0;pwned\x07title", want: "]0;pwnedtitle"},
		{name: "C1 control", in: "a\u009bb", want: "ab"},
		{name: "unicode kept", in: "Won’t fix — café", want: "Won’t fix — café"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, cleanText(tt.in))
		})
	}
}

func TestRunPlan_CleansGitHubText(t *testing.T) {
	tracker := mocks.NewMockTracker(t)
	tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(core.BacklogRead{
		Tasks: []core.TaskObserved{
			{Number: 1, Title: "Evil\x1b]0;pwned\x07\ttitle\nsecond line"},
			{Number: 2, Title: "Taken", Assignees: []string{"al\x1b[2Jice"}},
		},
		Backlog: core.BacklogObserved{Repo: "o/r", Viewer: "me", OpenIssues: []int{1, 2}, Tasks: []int{1, 2}},
	}, nil)

	var out bytes.Buffer

	require.NoError(t, runPlan(context.Background(), &out, tracker, &fixedClock{}, "o/r", "", 1))

	assert.NotContains(t, out.String(), "\x1b")
	assert.NotContains(t, out.String(), "\x07")
	assert.Contains(t, out.String(), "  #1  Evil]0;pwned title second line\n")
	assert.Contains(t, out.String(), "  #2  assigned  al[2Jice  Taken\n")
}

func TestRunPlan_InvalidObservation(t *testing.T) {
	tracker := mocks.NewMockTracker(t)
	tracker.EXPECT().ReadBacklog(mock.Anything, "o/r", "", 0).Return(core.BacklogRead{
		Tasks:   []core.TaskObserved{{Number: 0, Title: "no number"}},
		Backlog: core.BacklogObserved{Repo: "o/r"},
	}, nil)

	var out bytes.Buffer

	err := runPlan(context.Background(), &out, tracker, &fixedClock{}, "o/r", "", 1)

	require.ErrorIs(t, err, core.ErrInvalidEvent)
	require.ErrorContains(t, err, "failed to replay the observed backlog: invalid event task_observed (seq 1)")
	assert.NotContains(t, err.Error(), "run's event log")
}

// planCmd executes "muster plan" with args and returns its output and error.
func planCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()

	cmd := InitCommand(BuildInfo{Version: "dev", AppName: "app"})

	var out bytes.Buffer

	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"plan", "--log-level=error"}, args...))

	err := cmd.Execute()

	return out.String(), err
}

func TestPlanCommand_InvalidSettings(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		wantErr string
		args    []string
	}{
		{name: "parallel too high", args: []string{"o/r", "--parallel", "9"}, wantErr: "invalid parallel 9: must be a whole number from 1 to 5"},
		{name: "parallel zero", args: []string{"o/r", "--parallel", "0"}, wantErr: "invalid parallel 0: must be a whole number from 1 to 5"},
		{name: "parallel not a number", args: []string{"o/r", "--parallel", "two"}, wantErr: `invalid parallel "two"`},
		{name: "parallel from env", env: "7", args: []string{"o/r"}, wantErr: "invalid parallel 7"},
		{name: "bad repository", args: []string{"not a repo"}, wantErr: `invalid repository "not a repo"`},
		{name: "too many arguments", args: []string{"o/r", "x/y"}, wantErr: "accepts at most 1 arg(s)"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.env != "" {
				t.Setenv("MUSTER_PARALLEL", tt.env)
			}

			_, err := planCmd(t, tt.args...)

			require.Error(t, err)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
