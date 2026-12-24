package github

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

const (
	testPR   = "https://github.com/o/r/pull/40"
	testHead = "abc"
)

var (
	createdAt = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	pushedAt  = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
)

// checkRun is a check run in GitHub's answer, in check suite number suite of a workflow that a pull request started.
func checkRun(name, status, conclusion string, suite int, required bool) string {
	return fmt.Sprintf(`{"name":%q,"status":%q,"conclusion":%q,"isRequired":%t,"checkSuite":{"databaseId":%d,
		"app":{"slug":"github-actions"},"workflowRun":{"event":"pull_request","workflow":{"databaseId":5,"name":"CI"}}}}`,
		name, status, conclusion, required, suite)
}

// page is GitHub's answer about an open pull request with these fields besides and one page of checks.
func page(fields, head, next string, checks ...string) string {
	rollup := "null"
	if len(checks) > 0 {
		rollup = fmt.Sprintf(`{"contexts":{"pageInfo":{"hasNextPage":%t,"endCursor":%q},"nodes":[%s]}}`,
			next != "", next, strings.Join(checks, ","))
	}

	if fields == "" {
		fields = `"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","reviewDecision":null`
	}

	return fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"url":%q,"viewerDidAuthor":true,"createdAt":"2026-12-17T09:00:00Z",`+
		`"updatedAt":"2026-12-17T10:00:00Z","headRefOid":"abc",
		"baseRefName":"main","baseRef":{"target":{"statusCheckRollup":{"state":"SUCCESS"}}},%s,
		"commits":{"nodes":[{"commit":{"oid":%q,"committedDate":"2026-12-17T10:00:00Z","statusCheckRollup":%s}}]}}}}}`,
		testPR, fields, head, rollup)
}

func TestForge_ReadGate(t *testing.T) {
	// open is what is the same in every answer about an open pull request.
	open := func(change func(o *core.GateObserved)) core.GateObserved {
		o := core.GateObserved{
			State: core.PullRequestOpen, Mergeable: core.MergeableYes, MergeStatus: "clean", Base: "main", Head: testHead,
			HeadAt: pushedAt, CreatedAt: createdAt, UpdatedAt: pushedAt, BaseHasChecks: true,
		}
		change(&o)

		return o
	}

	tests := []struct {
		name string
		out  string
		want core.GateObserved
	}{
		{
			name: "every kind of check", want: open(func(o *core.GateObserved) {
				o.Checks = []core.Check{
					{Name: "ok", State: core.CheckPassed, Required: true}, {Name: "skipped", State: core.CheckPassed},
					{Name: "failed", State: core.CheckFailed}, {Name: "canceled", State: core.CheckNeedsUser},
					{Name: "odd", State: core.CheckFailed}, {Name: "runs", State: core.CheckPending},
					{Name: "status", State: core.CheckPassed, Required: true}, {Name: "waits", State: core.CheckPending},
					{Name: "broken", State: core.CheckFailed},
				}
			}),
			out: page("", testHead, "", checkRun("ok", "COMPLETED", "SUCCESS", 1, true), checkRun("skipped", "COMPLETED", "SKIPPED", 1, false),
				checkRun("failed", "COMPLETED", "FAILURE", 1, false), checkRun("canceled", "COMPLETED", "CANCELLED", 1, false),
				checkRun("odd", "COMPLETED", "", 1, false), checkRun("runs", "IN_PROGRESS", "", 1, false),
				`{"context":"status","state":"SUCCESS","isRequired":true}`,
				`{"context":"waits","state":"EXPECTED"}`, `{"context":"broken","state":"ERROR"}`),
		},
		{
			name: "no checks, with reviews", want: open(func(o *core.GateObserved) {
				o.Draft, o.BaseHasChecks, o.Mergeable, o.MergeStatus = true, false, core.MergeableConflicting, core.MergeStatusDirty
				o.ReviewDecision = core.ReviewChangesRequested
				o.Reviews = []core.Review{{Author: "a", At: pushedAt, ChangesRequested: true}, {At: pushedAt}}
			}),
			out: page(`"state":"OPEN","isDraft":true,"mergeable":"CONFLICTING","mergeStateStatus":"DIRTY","reviewDecision":"CHANGES_REQUESTED",
				"baseRef":{"target":{"statusCheckRollup":null}},"latestOpinionatedReviews":{"nodes":[
				{"author":{"login":"a"},"state":"CHANGES_REQUESTED","submittedAt":"2026-12-17T10:00:00Z"},
				{"author":null,"state":"APPROVED","submittedAt":"2026-12-17T10:00:00Z"}]}`, testHead, ""),
		},
		{
			name: "of someone else, for other issues", want: open(func(o *core.GateObserved) { o.OtherAuthor, o.Closes = true, []int{8, 9} }),
			out: page(`"state":"OPEN","viewerDidAuthor":false,"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","closingIssuesReferences":{"nodes":[
				{"number":8,"repository":{"nameWithOwner":"o/r"}},{"number":9,"repository":{"nameWithOwner":"O/R"}},
				{"number":7,"repository":{"nameWithOwner":"o/other"}}]}`, testHead, ""),
		},
		{
			name: "in a merge queue", want: open(func(o *core.GateObserved) { o.Queued, o.MergeStatus = true, core.MergeStatusBlocked }),
			out: page(`"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED","isInMergeQueue":true`, testHead, ""),
		},
		{
			name: "auto-merge", want: open(func(o *core.GateObserved) { o.Queued = true }),
			out: page(`"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","autoMergeRequest":{"enabledAt":"2026-12-17T10:00:00Z"}`,
				testHead, ""),
		},
		{
			name: "merged, with another last commit", out: page(`"state":"MERGED","mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN"`, "def", ""),
			want: core.GateObserved{
				State: core.PullRequestMerged, Mergeable: core.MergeableUnknown, MergeStatus: "unknown", Base: "main", Head: testHead,
				CreatedAt: createdAt, UpdatedAt: pushedAt, BaseHasChecks: true,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := NewMockRunner(t)
			gh.EXPECT().Run(mock.Anything, []string{
				"api", "graphql", "-f", "query=" + gateQuery, "-f", "owner=o", "-f", "name=r", "-F", "number=40",
			}).Return([]byte(tt.out), nil).Once()

			got, err := New(gh).ReadGate(t.Context(), "o/r", testPR)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// suite is a check suite in GitHub's answer, number id, of a run of the workflow number workflow on a pull request.
func suite(id, workflow int, name, status, conclusion string) string {
	return fmt.Sprintf(`{"databaseId":%d,"status":%q,"conclusion":%q,"app":{"slug":"github-actions"},
		"workflowRun":{"event":"pull_request","workflow":{"databaseId":%d,"name":%q}}}`, id, status, conclusion, workflow, name)
}

// Workflow 5 is the one that the checks belong to.
func TestForge_ReadGate_Suites(t *testing.T) {
	const done = "COMPLETED"

	passed := func(name string, suite int) string { return checkRun(name, done, "SUCCESS", suite, false) }
	failed := func(name string, suite int) string { return checkRun(name, done, "FAILURE", suite, false) }

	tests := []struct {
		name   string
		suites []string
		checks []string
		want   []core.Check
	}{
		{
			name: "a canceled run and a later one", checks: []string{checkRun("a", done, "CANCELLED", 1, false), passed("a", 2)},
			want: []core.Check{{Name: "a", State: core.CheckPassed}},
		},
		{
			name: "a canceled job that the later run does not have yet", suites: []string{suite(2, 5, "CI", "QUEUED", "")},
			checks: []string{checkRun("a", done, "CANCELLED", 1, false)}, want: []core.Check{{Name: "CI", State: core.CheckPending}},
		},
		{
			name: "canceled for good", suites: []string{suite(1, 5, "CI", done, "CANCELLED")},
			checks: []string{checkRun("a", done, "CANCELLED", 1, false)}, want: []core.Check{{Name: "a", State: core.CheckNeedsUser}},
		},
		{
			name: "a failure and a later success, listed in any order", checks: []string{passed("a", 2), failed("a", 1)},
			want: []core.Check{{Name: "a", State: core.CheckPassed}},
		},
		{
			name: "a later run that skips a failed job", checks: []string{failed("a", 1), checkRun("a", done, "SKIPPED", 2, false)},
			want: []core.Check{{Name: "a", State: core.CheckFailed}, {Name: "a", State: core.CheckPassed}},
		},
		{
			name: "a later run without the failed job", checks: []string{failed("a", 1), passed("b", 2)},
			want: []core.Check{{Name: "a", State: core.CheckFailed}, {Name: "b", State: core.CheckPassed}},
		},
		{
			name: "two jobs of one name", checks: []string{passed("a", 1), failed("a", 1)},
			want: []core.Check{{Name: "a", State: core.CheckPassed}, {Name: "a", State: core.CheckFailed}},
		},
		{
			name: "two workflows of one name", suites: []string{suite(2, 6, "CI", "QUEUED", ""), suite(1, 5, "CI", done, "FAILURE")},
			checks: []string{failed("a", 1), strings.Replace(passed("a", 3), `"databaseId":5`, `"databaseId":6`, 1)},
			want:   []core.Check{{Name: "a", State: core.CheckFailed}, {Name: "a", State: core.CheckPassed}},
		},
		{
			name: "workflows without jobs yet", checks: []string{passed("a", 1)},
			suites: []string{
				`{"databaseId":9,"status":"QUEUED","app":{"slug":"other"},"workflowRun":null}`, suite(1, 5, "CI", done, "SUCCESS"),
				suite(2, 6, "Tests", "QUEUED", ""),
			},
			want: []core.Check{{Name: "a", State: core.CheckPassed}, {Name: "Tests", State: core.CheckPending}},
		},
		{
			name: "only the latest run of a workflow", suites: []string{suite(1, 5, "CI", "QUEUED", ""), suite(2, 5, "CI", done, "SUCCESS")},
			checks: []string{passed("a", 2)}, want: []core.Check{{Name: "a", State: core.CheckPassed}},
		},
		{
			name: "workflows that did not start", suites: []string{
				suite(1, 5, "CI", done, "STARTUP_FAILURE"), suite(2, 6, "Tests", done, "ACTION_REQUIRED"),
				suite(3, 7, "Docs", done, "STARTUP_FAILURE"), suite(4, 7, "Docs", done, "SUCCESS"),
				suite(5, 8, "Broken", done, "FAILURE"), suite(6, 9, "Canceled", done, "CANCELLED"), suite(7, 10, "Skipped", done, "SKIPPED"),
			},
			checks: []string{passed("a", 1)},
			want: []core.Check{
				{Name: "a", State: core.CheckPassed}, {Name: "CI", State: core.CheckFailed}, {Name: "Tests", State: core.CheckNeedsUser},
				{Name: "Broken", State: core.CheckFailed}, {Name: "Canceled", State: core.CheckNeedsUser},
			},
		},
		{
			name: "a wait that a job shows", suites: []string{suite(1, 5, "CI", done, "ACTION_REQUIRED")},
			checks: []string{checkRun("a", done, "ACTION_REQUIRED", 1, false)}, want: []core.Check{{Name: "a", State: core.CheckNeedsUser}},
		},
		{
			name: "timed out and startup failure stay failures", suites: []string{suite(1, 5, "CI", done, "TIMED_OUT")},
			checks: []string{checkRun("a", done, "TIMED_OUT", 1, false), checkRun("b", done, "STARTUP_FAILURE", 1, false)},
			want:   []core.Check{{Name: "a", State: core.CheckFailed}, {Name: "b", State: core.CheckFailed}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := strings.Replace(page("", testHead, "", tt.checks...), `"statusCheckRollup":{"contexts"`,
				`"checkSuites":{"nodes":[`+strings.Join(tt.suites, ",")+`]},"statusCheckRollup":{"contexts"`, 1)

			got, err := New(pages(t, out)).ReadGate(t.Context(), "o/r", testPR)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Checks)
		})
	}
}

// pages makes gh answer one page of checks after the other.
func pages(t *testing.T, out ...string) *MockRunner {
	t.Helper()

	gh := NewMockRunner(t)

	for i := range out {
		gh.EXPECT().Run(mock.Anything, mock.MatchedBy(func(args []string) bool {
			return i == 0 && len(args) == 10 || args[len(args)-1] == fmt.Sprintf("after=%d", i)
		})).Return([]byte(out[i]), nil).Once()
	}

	return gh
}

func TestForge_ReadGate_ManyChecks(t *testing.T) {
	a, b := checkRun("a", "COMPLETED", "SUCCESS", 1, false), checkRun("b", "COMPLETED", "FAILURE", 1, false)

	got, err := New(pages(t, page("", testHead, "1", a), page("", testHead, "", b))).ReadGate(t.Context(), "o/r", testPR)
	require.NoError(t, err)
	assert.Equal(t, []core.Check{{Name: "a", State: core.CheckPassed}, {Name: "b", State: core.CheckFailed}}, got.Checks)

	_, err = New(pages(t, page("", testHead, "1", a), page("", "def", "", b))).ReadGate(t.Context(), "o/r", testPR)
	require.ErrorIs(t, err, ErrPushed)
}

func TestForge_ReadGate_Errors(t *testing.T) {
	broken := errors.New("gh broke")
	limited := &core.RateLimitError{Err: broken}

	tests := []struct {
		ghErr   error
		wantErr error
		name    string
		url     string
		out     string
	}{
		{name: "not read", url: testPR, ghErr: broken, wantErr: broken},
		{name: "rate limited", url: testPR, ghErr: limited, wantErr: limited},
		{
			name: "not found", url: testPR,
			//nolint:revive // error-strings: the message of gh, word for word
			ghErr:   errors.New("gh: Could not resolve to a PullRequest with the number of 40."),
			wantErr: core.ErrNoPullRequest,
		},
		{name: "not JSON", url: testPR, out: "", wantErr: ErrBadResponse},
		{name: "no pull request", url: testPR, out: `{"data":{}}`, wantErr: ErrBadResponse},
		{name: "unknown state", url: testPR, out: page(`"state":"ODD"`, testHead, ""), wantErr: ErrUnexpectedState},
		{name: "pushed meanwhile", url: testPR, out: page("", "def", ""), wantErr: ErrPushed},
		{name: "another repository", url: "https://github.com/o/x/pull/40", out: page("", testHead, ""), wantErr: ErrOtherRepository},
		{name: "not a pull request", url: "https://github.com/o/r", wantErr: ErrNotPullRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := NewMockRunner(t)
			if !errors.Is(tt.wantErr, ErrNotPullRequest) {
				gh.EXPECT().Run(mock.Anything, mock.Anything).Return([]byte(tt.out), tt.ghErr).Once()
			}

			_, err := New(gh).ReadGate(t.Context(), "o/r", tt.url)

			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}
