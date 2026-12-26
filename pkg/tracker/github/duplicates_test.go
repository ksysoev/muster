package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// blockerJSON is an issue as a query for blockers returns it. original is the JSON of its original, or null.
func blockerJSON(repo string, number int, state, reason, original string) string {
	return fmt.Sprintf(`{"number":%d,"state":%q,"stateReason":%q,"repository":{"nameWithOwner":%q},"duplicateOf":%s}`,
		number, state, reason, repo, original)
}

// openIssue and duplicateOf are an open issue and one that was closed as a duplicate of the issue original.
func openIssue(repo string, number int) string {
	return blockerJSON(repo, number, "OPEN", "", "null")
}

func duplicateOf(repo string, number int, original string) string {
	return blockerJSON(repo, number, "CLOSED", "DUPLICATE", original)
}

// waiting is issue 40, whose native blockers are the issues native and whose body is body.
func waiting(body string, native ...string) map[string]any {
	issue := plainIssue(40)
	issue["body"] = body
	issue["blockedBy"] = json.RawMessage(`{"nodes":[` + strings.Join(native, ",") + `]}`)

	return issue
}

func TestTracker_ReadBacklog_Duplicates(t *testing.T) {
	// dup is issue number of o/r, which was closed as a duplicate of issue original there.
	dup := func(number, original int, open bool) core.ClosedDuplicate {
		return core.ClosedDuplicate{Repo: "o/r", Number: number, Original: core.IssueRef{Repo: "o/r", Number: original, Open: open}}
	}

	tests := []struct {
		issue    map[string]any
		blockers map[string]string
		name     string
		want     []core.ClosedDuplicate
		requests int
	}{
		{name: "native", issue: waiting("", duplicateOf("o/r", 34, openIssue("o/r", 12))), want: []core.ClosedDuplicate{dup(34, 12, true)}},
		{
			name: "native, original closed", issue: waiting("", duplicateOf("o/r", 34, blockerJSON("o/r", 12, "CLOSED", "COMPLETED", "null"))),
			want: []core.ClosedDuplicate{dup(34, 12, false)},
		},
		{
			name: "native, original elsewhere", issue: waiting("", duplicateOf("o/r", 34, openIssue("a/b", 5))),
			want: []core.ClosedDuplicate{{Repo: "o/r", Number: 34, Original: core.IssueRef{Repo: "a/b", Number: 5, Open: true}}},
		},
		{
			name: "no closed duplicate",
			issue: waiting("Blocked by: #40", openIssue("o/r", 41), duplicateOf("o/r", 34, "null"),
				blockerJSON("o/r", 35, "CLOSED", "NOT_PLANNED", "null"),
				blockerJSON("o/r", 36, "OPEN", "REOPENED", openIssue("o/r", 12))),
		},
		{
			name: "text", issue: waiting("Blocked by: #34, #35, #36, #37, #0, #99999999999"), requests: 1,
			blockers: map[string]string{
				"o/r/issues/34": duplicateOf("o/r", 34, openIssue("o/r", 12)),
				"o/r/issues/35": blockerJSON("o/r", 35, "CLOSED", "COMPLETED", "null"),
				"o/r/issues/36": `{}`,
			},
			want: []core.ClosedDuplicate{dup(34, 12, true)},
		},
		{
			name: "text and native", issue: waiting("Blocked by: #34", duplicateOf("o/r", 34, openIssue("o/r", 12))),
			want: []core.ClosedDuplicate{dup(34, 12, true)},
		},
		{
			name: "text, transferred", issue: waiting("Blocked by: #34"), requests: 1,
			blockers: map[string]string{"o/r/issues/34": duplicateOf("a/b", 1, openIssue("a/b", 5))},
			want:     []core.ClosedDuplicate{{Repo: "o/r", Number: 34, Original: core.IssueRef{Repo: "a/b", Number: 5, Open: true}}},
		},
		{
			name:     "chain",
			issue:    waiting("Blocked by: #50", duplicateOf("o/r", 34, duplicateOf("o/r", 33, "null"))),
			requests: 2,
			blockers: map[string]string{
				"o/r/issues/50": duplicateOf("o/r", 50, openIssue("o/r", 12)),
				"o/r/issues/33": duplicateOf("o/r", 33, duplicateOf("o/r", 32, "null")),
				"o/r/issues/32": duplicateOf("o/r", 32, openIssue("o/r", 12)),
			},
			want: []core.ClosedDuplicate{dup(32, 12, true), dup(33, 32, false), dup(34, 33, false), dup(50, 12, true)},
		},
		{
			name: "circle", issue: waiting("", duplicateOf("o/r", 34, duplicateOf("o/r", 33, "null"))), requests: 1,
			blockers: map[string]string{"o/r/issues/33": duplicateOf("o/r", 33, duplicateOf("o/r", 34, "null"))},
			want:     []core.ClosedDuplicate{dup(33, 34, false), dup(34, 33, false)},
		},
		{
			name: "original reopened meanwhile", issue: waiting("", duplicateOf("o/r", 34, duplicateOf("o/r", 33, "null"))), requests: 1,
			blockers: map[string]string{"o/r/issues/33": blockerJSON("o/r", 33, "OPEN", "REOPENED", openIssue("o/r", 12))},
			want:     []core.ClosedDuplicate{dup(34, 33, true)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeGitHub{viewer: "me", nameWithOwner: "o/r", issues: []map[string]any{tt.issue}, blockers: tt.blockers}

			got, err := New(f.runner(t)).ReadBacklog(t.Context(), "o/r", "", 0)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Backlog.Duplicates)
			assert.Equal(t, tt.requests, f.graphQLCalls("resource("))
		})
	}
}

// Many closed blockers are read with few requests, and of those that one body names only the first ones.
// The next one is told as unread, unless another issue had it read.
func TestTracker_ReadBacklog_DuplicatesInBatches(t *testing.T) {
	f := &fakeGitHub{viewer: "me", nameWithOwner: "o/r", blockers: map[string]string{}}

	// Three issues name 60 closed blockers each.
	for i := range 3 {
		var body strings.Builder

		for n := 100 * (i + 1); n < 100*(i+1)+60; n++ {
			fmt.Fprintf(&body, "Blocked by: #%d\n", n)
			f.blockers[fmt.Sprintf("o/r/issues/%d", n)] = duplicateOf("o/r", n, openIssue("o/r", 12))
		}

		issue := waiting(body.String())
		issue["number"] = 40 + i
		f.issues = append(f.issues, issue)
	}

	other := waiting("Blocked by: #350")
	other["number"] = 50
	f.issues = append(f.issues, other)

	got, err := New(f.runner(t)).ReadBacklog(t.Context(), "o/r", "", 0)

	require.NoError(t, err)
	assert.Equal(t, []int{150, 250}, got.Backlog.Unread)
	require.Len(t, got.Backlog.Duplicates, 151)
	assert.Equal(t, 149, got.Backlog.Duplicates[49].Number)
	assert.Equal(t, 200, got.Backlog.Duplicates[50].Number)
	assert.Equal(t, 2, f.graphQLCalls("resource("))
}

// The read fails when it is not known what a blocker was closed as.
func TestTracker_ReadBacklog_DuplicatesUnreadable(t *testing.T) {
	chain := waiting("", duplicateOf("o/r", 34, duplicateOf("o/r", 33, "null")))

	tests := []struct {
		err    error
		issue  map[string]any
		name   string
		answer string
		want   string
	}{
		{
			name: "gh fails", issue: waiting("Blocked by: #34"), err: newCommandError([]string{"api", "graphql"}, 1, "gh: HTTP 502"),
			want: "gh: HTTP 502",
		},
		{
			name: "errors next to data", issue: waiting("Blocked by: #34"),
			answer: `{"data":{"issue0":null},"errors":[{"message":"Something went wrong"}]}`, want: "Something went wrong",
		},
		{name: "no answer", issue: waiting("Blocked by: #34"), answer: `{"data":{}}`, want: "no answer for issue o/r#34"},
		{name: "original in a chain is gone", issue: chain, answer: `{"data":{"issue0":null}}`, want: "no answer for issue o/r#33"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeGitHub{viewer: "me", nameWithOwner: "o/r", issues: []map[string]any{tt.issue}}
			gh := NewMockRunner(t)
			gh.EXPECT().Run(mock.Anything, mock.Anything).RunAndReturn(func(ctx context.Context, args ...string) ([]byte, error) {
				if strings.Contains(strings.Join(args, " "), "resource(") {
					return []byte(tt.answer), tt.err
				}

				return f.run(ctx, args...)
			})

			got, err := New(gh).ReadBacklog(t.Context(), "o/r", "", 0)

			require.ErrorIs(t, err, ErrGraphQL)
			require.ErrorContains(t, err, "failed to read the closed blockers of o/r: ")
			require.ErrorContains(t, err, tt.want)
			assert.Empty(t, got)
		})
	}
}
