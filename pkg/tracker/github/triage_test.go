package github

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// answered is what gh answers to a call.
type answered struct {
	err  error
	data string
}

// script returns a Tracker whose gh gives the first answer in answers whose key is part of the call, and the calls it
// got. A call without one fails the test.
func script(t *testing.T, answers map[string]answered) (tracker *Tracker, calls *[]string) {
	t.Helper()

	calls = new([]string)
	gh := NewMockRunner(t)
	gh.EXPECT().Run(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, args ...string) ([]byte, error) {
		call := strings.Join(args, " ")
		*calls = append(*calls, call)

		for key, a := range answers {
			if strings.Contains(call, key) {
				return []byte(a.data), a.err
			}
		}

		assert.Fail(t, "unexpected call", call)

		return nil, errors.New("unexpected call")
	}).Maybe()

	return New(gh), calls
}

// page is the answer to a query whose page is data.
func page(data string) answered {
	return answered{data: `{"data":{"repository":{"nameWithOwner":"o/r","page":` + data + `}}}`}
}

// ghFailure is the error of a gh call that wrote stderr.
func ghFailure(stderr string) error {
	return &CommandError{Args: []string{"api"}, Stderr: stderr, ExitCode: 1}
}

var noIssue = answered{err: ghFailure("gh: Could not resolve to an Issue with the number of 13.")}

func TestTracker_ReadTriageFacts(t *testing.T) {
	since := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

	tracker, calls := script(t, map[string]answered{
		"issue(number: 31)": page(`{"number":31,"title":"Crash","body":"It crashes.","state":"OPEN","createdAt":"2026-12-01T09:00:00Z",
			"author":{"login":"ann"},"milestone":{"title":"v1","description":"Make it work."},"labels":{"nodes":[{"name":"needs-triage"}]},
			"comments":{"nodes":[{"body":"Me too.","createdAt":"2026-12-02T09:00:00Z","author":null}]}}`),
		"issue(number: 12)": page(`{"number":12,"title":"Source","state":"CLOSED","closedAt":"2026-11-30T09:00:00Z",
			"milestone":{"title":"v1","description":"Make it work."},
			"closedByPullRequestsReferences":{"nodes":[{"title":"Fix","body":"Done.","state":"MERGED","url":"https://x/1"}]}}`),
		"issue(number: 13)": noIssue,
		"states: OPEN":      page(`{"nodes":[{"number":31,"title":"Crash","state":"OPEN"},{"number":32,"title":"Two","state":"OPEN"}]}`),
		"states: CLOSED": page(`{"nodes":[
			{"number":3,"state":"CLOSED","closedAt":"2026-08-31T00:00:00Z"},
			{"number":4,"state":"CLOSED","closedAt":"2026-10-01T00:00:00Z"},
			{"number":5,"state":"CLOSED","closedAt":"2026-11-01T00:00:00Z"}]}`),
	})

	facts, err := tracker.ReadTriageFacts(t.Context(), core.RunTriage{
		Repo: "o/r", ClosedSince: since, Tasks: []core.TriageTask{{Issue: 31, Source: 12}, {Issue: 13, Source: 20260101123456}},
	})
	require.NoError(t, err)

	assert.Equal(t, map[int]core.IssueFacts{
		31: {
			Number: 31, Title: "Crash", Body: "It crashes.", Author: "ann", Open: true, Milestone: "v1", Labels: []string{"needs-triage"},
			CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
			Comments:  []core.CommentFacts{{Author: "ghost", At: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC), Body: "Me too."}},
		},
		12: {
			Number: 12, Title: "Source", Author: "ghost", Milestone: "v1", Labels: []string{},
			ClosedAt:     time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC),
			PullRequests: []core.PullRequestFacts{{Title: "Fix", Body: "Done.", State: "MERGED", URL: "https://x/1"}},
		},
	}, facts.Issues, "an issue that is not there is left out")
	assert.Equal(t, []core.MilestoneFacts{{Title: "v1", Description: "Make it work."}}, facts.Milestones, "each once")
	assert.Len(t, facts.Open, 2)
	require.Len(t, facts.Closed, 2, "issues that were closed earlier are left out")
	assert.Equal(t, 5, facts.Closed[0].Number, "the last one first")
	assert.Len(t, *calls, 5, "each issue is read once")
	assert.True(t, slices.ContainsFunc(*calls, func(c string) bool { return strings.Contains(c, `since: "2026-09-01T00:00:00Z"`) }))
}

func TestTracker_ReadTriageFacts_ClosedIsLimited(t *testing.T) {
	node := `{"number":1,"state":"CLOSED","closedAt":"2026-11-01T00:00:00Z"}`
	hundred := strings.TrimSuffix(strings.Repeat(node+",", 100), ",")

	closedReads := 0
	gh := NewMockRunner(t)
	gh.EXPECT().Run(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, args ...string) ([]byte, error) {
		if !strings.Contains(strings.Join(args, " "), "states: CLOSED") {
			return []byte(page(`{"nodes":[]}`).data), nil
		}

		closedReads++
		next := strconv.Itoa(closedReads)

		return []byte(page(`{"nodes":[` + hundred + `],"pageInfo":{"hasNextPage":true,"endCursor":"` + next + `"}}`).data), nil
	})

	tracker := New(gh)

	facts, err := tracker.ReadTriageFacts(t.Context(), core.RunTriage{Repo: "o/r"})
	require.NoError(t, err)
	assert.Len(t, facts.Closed, maxClosed)
	assert.Equal(t, maxClosed/100, closedReads)
}

func TestTracker_ReadTriageFacts_Fails(t *testing.T) {
	failure := answered{err: ghFailure("gh: HTTP 502")}
	empty := page(`{"nodes":[]}`)

	for name, answers := range map[string]map[string]answered{
		"issue":  {"issue(number: 31)": failure},
		"open":   {"issue(number: 31)": noIssue, "states: OPEN": failure},
		"closed": {"issue(number: 31)": noIssue, "states: OPEN": empty, "states: CLOSED": failure},
	} {
		t.Run(name, func(t *testing.T) {
			tracker, _ := script(t, answers)

			_, err := tracker.ReadTriageFacts(t.Context(), core.RunTriage{Repo: "o/r", Tasks: []core.TriageTask{{Issue: 31}}})
			require.ErrorIs(t, err, failure.err)
		})
	}

	tracker, _ := script(t, nil)
	_, err := tracker.ReadTriageFacts(t.Context(), core.RunTriage{Repo: "nonsense"})
	require.Error(t, err)
}

func TestTracker_ReadIssue(t *testing.T) {
	issue := func(comment string) answered {
		return page(`{"number":7,"state":"OPEN","labels":{"nodes":[{"name":"needs-triage"}]},"comments":{"nodes":[` + comment + `]}}`)
	}
	open := core.IssueState{Exists: true, Open: true, Labels: []string{"needs-triage"}}
	commented := open
	commented.Commented = true

	withPR := func(state string) answered {
		return page(`{"number":7,"state":"OPEN","repository":{"nameWithOwner":"O/r"},"labels":{"nodes":[{"name":"needs-triage"}]},
			"openPRs":{"nodes":[{"state":"MERGED","url":"u1"},{"state":"` + state + `","url":"u2"},{"state":"` + state + `","url":"u3"}]}}`)
	}
	hasPR := open
	hasPR.HasPR, hasPR.PRURL = true, "u2"

	taken := open
	taken.Assignees, taken.Milestone, taken.MilestoneNumber = []string{"ann", "me"}, "v1", 4

	reopenedAt := func(at string) answered {
		return page(`{"number":7,"state":"OPEN","labels":{"nodes":[{"name":"needs-triage"}]},
			"comments":{"nodes":[{"body":"<!-- m -->","viewerDidAuthor":true,"createdAt":"2026-12-02T09:00:00Z"}]},
			"reopened":{"nodes":[{"createdAt":"` + at + `"}]}}`)
	}
	reopened := commented
	reopened.Reopened = true

	tests := []struct {
		name   string
		answer answered
		want   core.IssueState
		fails  bool
	}{
		{name: "not commented", answer: issue(`{"body":"Hello","viewerDidAuthor":true}`), want: open},
		{name: "commented", answer: issue(`{"body":"Yes <!-- m -->","viewerDidAuthor":true}`), want: commented},
		{name: "quoted by someone else", answer: issue(`{"body":"Yes <!-- m -->","viewerDidAuthor":false}`), want: open},
		{name: "closed", answer: page(`{"number":7,"state":"CLOSED"}`), want: core.IssueState{Exists: true, Labels: []string{}}},
		{name: "reopened after the comment", answer: reopenedAt("2026-12-02T09:01:00Z"), want: reopened},
		{name: "reopened before the comment", answer: reopenedAt("2026-12-01T09:00:00Z"), want: commented},
		{name: "open pull request", answer: withPR("OPEN"), want: hasPR},
		{
			name: "assigned and in a milestone", want: taken,
			answer: page(`{"number":7,"state":"OPEN","labels":{"nodes":[{"name":"needs-triage"}]},"milestone":{"number":4,"title":"v1"},
				"assignees":{"nodes":[{"login":"ann"},{"login":"me"}]}}`),
		},
		{name: "merged pull request", answer: withPR("MERGED"), want: open},
		{name: "transferred", answer: page(`{"number":1,"state":"OPEN","repository":{"nameWithOwner":"o/other"}}`)},
		{name: "not there", answer: noIssue},
		{name: "fails", answer: answered{err: ghFailure("gh: HTTP 502")}, fails: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tracker, calls := script(t, map[string]answered{"issue(number: 7)": tt.answer})

			got, err := tracker.ReadIssue(t.Context(), "o/r", 7, "<!-- m -->")
			assert.Equal(t, tt.fails, err != nil)
			assert.Equal(t, tt.want, got)
			require.Len(t, *calls, 1)
			assert.Contains(t, (*calls)[0], "milestone { number title description }")
			assert.Contains(t, (*calls)[0], "assignees(first: 10) { nodes { login } }")
		})
	}
}

func TestTracker_CloseDuplicate(t *testing.T) {
	ids := map[string]answered{"issue(number: 7)": page(`{"id":"I_7"}`), "issue(number: 3)": page(`{"id":"I_3"}`), "closeIssue": {}}
	tracker, calls := script(t, ids)

	require.NoError(t, tracker.CloseDuplicate(t.Context(), "o/r", 7, 3))
	require.Len(t, *calls, 3)
	assert.Contains(t, (*calls)[2], "stateReason: DUPLICATE, duplicateIssueId: $original")
	assert.True(t, strings.HasSuffix((*calls)[2], " -f issue=I_7 -f original=I_3"), (*calls)[2])

	for name, key := range map[string]string{"failed to look up issue #3": "issue(number: 3)", "failed to close issue #7": "closeIssue"} {
		answers := maps.Clone(ids)
		answers[key] = answered{err: ghFailure("gh: HTTP 502")}
		tracker, _ = script(t, answers)
		require.ErrorContains(t, tracker.CloseDuplicate(t.Context(), "o/r", 7, 3), name)
	}

	require.Error(t, tracker.CloseDuplicate(t.Context(), "nonsense", 7, 3))
}

func TestTracker_CommentIssue(t *testing.T) {
	tracker, calls := script(t, map[string]answered{"comments": {}})

	require.NoError(t, tracker.CommentIssue(t.Context(), "o/r", 7, "@file is\nno file"))
	assert.Equal(t, []string{"api --method POST repos/o/r/issues/7/comments --silent -f body=@file is\nno file"}, *calls)

	tracker, _ = script(t, map[string]answered{"comments": {err: ghFailure("gh: HTTP 403")}})
	require.ErrorContains(t, tracker.CommentIssue(t.Context(), "o/r", 7, "x"), "failed to comment on issue #7")
	require.Error(t, tracker.CommentIssue(t.Context(), "nonsense", 7, "x"))
}

func TestTracker_AddLabel(t *testing.T) {
	const (
		look   = "api --method GET repos/o/r/labels/needs%20review --silent"
		create = "api --method POST repos/o/r/labels --silent -f name=needs review -f color=d93f0b -f description=Waits"
		add    = "api --method POST repos/o/r/issues/7/labels --silent -f labels[]=needs review"
	)

	missing := answered{err: ghFailure("gh: Not Found (HTTP 404)")}

	tests := []struct {
		answers map[string]answered
		name    string
		want    []string
		fails   bool
	}{
		{name: "there", answers: map[string]answered{look: {}, add: {}}, want: []string{look, add}},
		{name: "missing", answers: map[string]answered{look: missing, create: {}, add: {}}, want: []string{look, create, add}},
		{
			name:    "created by someone else meanwhile",
			answers: map[string]answered{look: missing, create: {err: ghFailure("gh: Validation Failed (HTTP 422)")}, add: {}},
			want:    []string{look, create, add},
		},
		{name: "may not be created", answers: map[string]answered{look: missing, create: missing}, want: []string{look, create}, fails: true},
		{name: "not looked up", answers: map[string]answered{look: {err: ghFailure("gh: HTTP 502")}}, want: []string{look}, fails: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tracker, calls := script(t, tt.answers)

			err := tracker.AddLabel(t.Context(), "o/r", 7, core.Label{Name: "needs review", Color: "d93f0b", Description: "Waits"})
			assert.Equal(t, tt.fails, err != nil, "%v", err)
			assert.Equal(t, tt.want, *calls)
		})
	}
}

func TestTracker_RemoveLabel(t *testing.T) {
	const call = "api --method DELETE repos/o/r/issues/7/labels/needs%2Ftriage --silent"

	for name, tt := range map[string]struct {
		err   error
		fails bool
	}{
		"there":     {},
		"not there": {err: ghFailure("gh: Label does not exist (HTTP 404)")},
		"no access": {err: ghFailure("gh: Not Found (HTTP 404)"), fails: true},
		"fails":     {err: ghFailure("gh: HTTP 502"), fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			tracker, calls := script(t, map[string]answered{call: {err: tt.err}})

			err := tracker.RemoveLabel(t.Context(), "o/r", 7, "needs/triage")
			assert.Equal(t, tt.fails, err != nil)
			assert.Equal(t, []string{call}, *calls)
		})
	}
}
