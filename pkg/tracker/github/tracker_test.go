package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"regexp"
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

// fakeGitHub answers the gh commands Tracker runs from canned data, a page of pageSize nodes at a time.
type fakeGitHub struct {
	viewerErr      error
	graphQLErr     error
	issueMilestone map[int]int
	viewer         string
	nameWithOwner  string
	milestones     []map[string]any
	issues         []map[string]any
	errors         []string
	// blockers are the issues that a query for blockers finds, by URL without "https://github.com/". The value is their JSON.
	blockers map[string]string
	calls    [][]string
	pageSize int
	noRepo   bool
}

// runner returns a mock Runner that answers through f.
func (f *fakeGitHub) runner(t *testing.T) *MockRunner {
	t.Helper()

	gh := NewMockRunner(t)
	gh.EXPECT().Run(mock.Anything, mock.Anything).RunAndReturn(f.run).Maybe()

	return gh
}

func (f *fakeGitHub) run(_ context.Context, args ...string) ([]byte, error) {
	f.calls = append(f.calls, args)

	if slices.Equal(args, []string{"api", "user", "--jq", ".login"}) {
		if f.viewerErr != nil {
			return nil, f.viewerErr
		}

		return []byte(f.viewer + "\n"), nil
	}

	if len(args) < 2 || args[0] != "api" || args[1] != "graphql" {
		return nil, errors.New("unexpected gh command: " + strings.Join(args, " "))
	}

	if f.graphQLErr != nil {
		return nil, f.graphQLErr
	}

	if strings.Contains(args[3], "resource(") {
		return f.resources(args[3])
	}

	vars := map[string]string{}

	for i := 2; i+1 < len(args); i += 2 {
		if args[i] != "-f" {
			return nil, errors.New("unexpected flag " + args[i])
		}

		k, v, _ := strings.Cut(args[i+1], "=")
		vars[k] = v
	}

	if vars["owner"] != "o" || vars["name"] != "r" {
		return nil, errors.New("unexpected repository " + vars["owner"] + "/" + vars["name"])
	}

	return f.page(vars)
}

// resourceRe matches one issue that a query for blockers asks for: its alias and its URL.
var resourceRe = regexp.MustCompile(`(\w+): resource\(url: "https://github\.com/([^"]+)"\)`)

// resources answers a query for blockers, with null for an issue that is not there.
func (f *fakeGitHub) resources(query string) ([]byte, error) {
	data := map[string]json.RawMessage{}

	for _, m := range resourceRe.FindAllStringSubmatch(query, -1) {
		data[m[1]] = json.RawMessage(cmp.Or(f.blockers[m[2]], "null"))
	}

	return json.Marshal(map[string]any{"data": data})
}

// page returns the page of the connection the query asks for, starting at the cursor (an offset).
func (f *fakeGitHub) page(vars map[string]string) ([]byte, error) {
	query := vars["query"]

	var nodes []map[string]any

	switch {
	case strings.Contains(query, "milestones("):
		nodes = f.milestones
	case strings.Contains(query, "subIssuesSummary"):
		ms, filtered := vars["milestone"]
		if strings.Contains(query, "filterBy") != filtered {
			return nil, errors.New("filterBy and $milestone must come together")
		}

		for _, n := range f.issues {
			if !filtered || strconv.Itoa(f.issueMilestone[number(n)]) == ms {
				nodes = append(nodes, n)
			}
		}
	default:
		for _, n := range f.issues {
			nodes = append(nodes, map[string]any{"number": n["number"]})
		}
	}

	size := f.pageSize
	if size == 0 {
		size = 100
	}

	start := 0
	if c, ok := vars["cursor"]; ok {
		start, _ = strconv.Atoi(c)
	}

	end := min(start+size, len(nodes))
	page := map[string]any{
		"nodes":    nodes[start:end],
		"pageInfo": map[string]any{"hasNextPage": end < len(nodes), "endCursor": strconv.Itoa(end)},
	}

	repository := map[string]any{"page": page}
	if f.nameWithOwner != "" {
		repository["nameWithOwner"] = f.nameWithOwner
	}

	resp := map[string]any{"data": map[string]any{"repository": repository}}
	if f.noRepo {
		resp["data"] = map[string]any{"repository": nil}
	}

	if len(f.errors) > 0 {
		var errs []map[string]any
		for _, e := range f.errors {
			errs = append(errs, map[string]any{"message": e})
		}

		resp = map[string]any{"data": nil, "errors": errs}
	}

	return json.Marshal(resp)
}

// graphQLCalls counts the GraphQL queries run whose query contains marker.
func (f *fakeGitHub) graphQLCalls(marker string) int {
	n := 0

	for _, c := range f.calls {
		if slices.ContainsFunc(c, func(a string) bool { return strings.HasPrefix(a, "query=") && strings.Contains(a, marker) }) {
			n++
		}
	}

	return n
}

func number(n map[string]any) int {
	v, _ := n["number"].(int)

	return v
}

// plainIssue returns an open issue with only a number and a title.
func plainIssue(n int) map[string]any {
	return map[string]any{"number": n, "title": "Issue " + strconv.Itoa(n)}
}

func TestTracker_ReadBacklog_MapsFacts(t *testing.T) {
	due := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
	f := &fakeGitHub{
		viewer: "me",
		issues: []map[string]any{
			{
				"number": 7, "title": "Seven", "body": "Blocked by: #6",
				"authorAssociation": "FIRST_TIME_CONTRIBUTOR", "author": map[string]any{"login": "Ann"},
				"milestone":        map[string]any{"title": "v1", "dueOn": "2027-01-31T00:00:00Z"},
				"assignees":        map[string]any{"nodes": []any{map[string]any{"login": "me"}, map[string]any{"login": "bob"}}},
				"labels":           map[string]any{"nodes": []any{map[string]any{"name": "Zeta"}, map[string]any{"name": "alpha"}}},
				"subIssuesSummary": map[string]any{"total": 5, "completed": 2},
				"blockedBy": map[string]any{"nodes": []any{
					map[string]any{"number": 6, "state": "OPEN", "repository": map[string]any{"nameWithOwner": "o/r"}},
					map[string]any{"number": 2, "state": "CLOSED", "repository": map[string]any{"nameWithOwner": "a/b"}},
				}},
				"closedByPullRequestsReferences": map[string]any{"nodes": []any{
					map[string]any{"number": 30, "state": "OPEN", "repository": map[string]any{"nameWithOwner": "o/r"}},
					map[string]any{"number": 31, "state": "MERGED", "repository": map[string]any{"nameWithOwner": "x/y"}},
				}},
			},
			{
				"number": 3, "title": "Three", "milestone": map[string]any{"title": "Someday", "dueOn": nil},
				"authorAssociation": "NONE", "author": nil,
			},
		},
	}

	got, err := New(f.runner(t)).ReadBacklog(context.Background(), "o/r", "", 0)

	require.NoError(t, err)
	assert.Equal(t, core.BacklogRead{
		Tasks: []core.TaskObserved{
			{Number: 3, Title: "Three", Milestone: &core.Milestone{Title: "Someday"}, Author: &core.Author{Relation: "none"}},
			{
				Number: 7, Title: "Seven", Body: "Blocked by: #6",
				Author:    &core.Author{Login: "Ann", Relation: "first_time_contributor"},
				Milestone: &core.Milestone{Title: "v1", DueOn: &due},
				Assignees: []string{"me", "bob"}, Labels: []string{"Zeta", "alpha"}, OpenSubIssues: 3,
				BlockedBy:  []core.IssueRef{{Repo: "o/r", Number: 6, Open: true}, {Repo: "a/b", Number: 2}},
				ClosingPRs: []core.PullRef{{Repo: "o/r", Number: 30, Open: true}, {Repo: "x/y", Number: 31}},
			},
		},
		Backlog: core.BacklogObserved{Repo: "o/r", Viewer: "me", OpenIssues: []int{3, 7}, Tasks: []int{3, 7}},
	}, got)
	assert.Equal(t, 0, f.graphQLCalls("milestones("), "no milestone lookup without a milestone")
	assert.Equal(t, 1, f.graphQLCalls("subIssuesSummary"))
	assert.Equal(t, 1, len(f.calls)-1, "open numbers come from the same read")
}

// Core knows GitHub's names of those who belong to the project. An answer without an author still has one that is not known.
func TestTracker_ReadBacklog_Authors(t *testing.T) {
	f := &fakeGitHub{viewer: "me"}

	for i, association := range []string{"OWNER", "MEMBER", "COLLABORATOR"} {
		issue := plainIssue(i + 1)
		issue["authorAssociation"], issue["author"] = association, map[string]any{"login": "ann"}
		f.issues = append(f.issues, issue)
	}

	f.issues = append(f.issues, plainIssue(4))

	got, err := New(f.runner(t)).ReadBacklog(t.Context(), "o/r", "", 0)
	require.NoError(t, err)
	require.Len(t, got.Tasks, 4)

	for i, relation := range []core.AuthorRelation{core.AuthorOwner, core.AuthorMember, core.AuthorCollaborator} {
		assert.Equal(t, &core.Author{Login: "ann", Relation: relation}, got.Tasks[i].Author)
	}

	assert.Equal(t, &core.Author{}, got.Tasks[3].Author)
}

func TestTracker_ReadBacklog_Pagination(t *testing.T) {
	tests := []struct {
		name          string
		milestone     string
		wantMilestone string
		inMilestone   int
		open          int
		wantPages     int
		wantNumPages  int
	}{
		{name: "all open issues", open: 150, wantPages: 2},
		{name: "exactly one page", open: 100, wantPages: 1},
		{
			name: "milestone", milestone: "Big", wantMilestone: "Big", open: 250, inMilestone: 120,
			wantPages: 2, wantNumPages: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeGitHub{
				viewer:         "me",
				milestones:     []map[string]any{{"number": 4, "title": "Big", "dueOn": nil}},
				issueMilestone: map[int]int{},
			}

			// Issues are created out of number order, so the reader must sort them.
			for i := tt.open; i >= 1; i-- {
				f.issues = append(f.issues, plainIssue(i))
				if i <= tt.inMilestone {
					f.issueMilestone[i] = 4
				}
			}

			got, err := New(f.runner(t)).ReadBacklog(context.Background(), "o/r", tt.milestone, 0)

			require.NoError(t, err)

			want := tt.open
			if tt.inMilestone > 0 {
				want = tt.inMilestone
			}

			require.Len(t, got.Tasks, want)
			assert.Len(t, got.Backlog.Tasks, want)
			assert.Len(t, got.Backlog.OpenIssues, tt.open)
			assert.True(t, slices.IsSorted(got.Backlog.Tasks))
			assert.True(t, slices.IsSorted(got.Backlog.OpenIssues))
			assert.Equal(t, 1, got.Tasks[0].Number)
			assert.Equal(t, want, got.Tasks[want-1].Number)
			assert.Equal(t, tt.wantMilestone, got.Backlog.Milestone)
			assert.Equal(t, tt.wantPages, f.graphQLCalls("subIssuesSummary"))
			assert.Equal(t, tt.wantNumPages, f.graphQLCalls("page: issues(states: OPEN, first: 100, after: $cursor) {"))
		})
	}
}

func TestTracker_ReadBacklog_Milestone(t *testing.T) {
	milestones := []map[string]any{
		{"number": 1, "title": "Muster: 1 - Local orchestrator", "dueOn": "2027-01-31T00:00:00Z"},
		{"number": 2, "title": "1", "dueOn": nil},
		{"number": 3, "title": "Done", "dueOn": nil},
	}

	tests := []struct {
		name      string
		milestone string
		want      string
		wantVar   string
		wantErr   string
		pageSize  int
	}{
		{name: "by title", milestone: "Muster: 1 - Local orchestrator", want: "Muster: 1 - Local orchestrator", wantVar: "1"},
		{name: "title wins over number", milestone: "1", want: "1", wantVar: "2"},
		{name: "by number", milestone: "3", want: "Done", wantVar: "3"},
		{name: "on a later page", milestone: "Done", want: "Done", wantVar: "3", pageSize: 1},
		{name: "spaces trimmed", milestone: "  Done ", want: "Done", wantVar: "3"},
		{name: "unknown title", milestone: "v9", wantErr: `milestone not found: "v9" in o/r`},
		{name: "unknown number", milestone: "9", wantErr: `milestone not found: "9" in o/r`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeGitHub{
				viewer: "me", milestones: milestones, pageSize: tt.pageSize,
				issues:         []map[string]any{plainIssue(1), plainIssue(2), plainIssue(3)},
				issueMilestone: map[int]int{1: 1, 2: 2, 3: 3},
			}

			got, err := New(f.runner(t)).ReadBacklog(context.Background(), "o/r", tt.milestone, 0)

			if tt.wantErr != "" {
				require.ErrorIs(t, err, ErrMilestoneNotFound)
				assert.EqualError(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Backlog.Milestone)

			n, _ := strconv.Atoi(tt.wantVar)
			assert.Equal(t, n, got.Backlog.MilestoneNumber)
			assert.Equal(t, []int{n}, got.Backlog.Tasks)
			assert.Equal(t, []int{1, 2, 3}, got.Backlog.OpenIssues)
		})
	}
}

func TestTracker_ReadBacklog_Errors(t *testing.T) {
	tests := []struct {
		wantIs  error
		name    string
		repo    string
		wantMsg string
		fake    fakeGitHub
	}{
		{
			name: "gh not installed", repo: "o/r", fake: fakeGitHub{viewerErr: ErrGHNotFound},
			wantIs: ErrGHNotFound, wantMsg: "gh (GitHub CLI) not found in PATH",
		},
		{
			name: "logged out by exit code", repo: "o/r",
			fake:   fakeGitHub{viewerErr: newCommandError([]string{"api", "user"}, 4, "")},
			wantIs: ErrNotLoggedIn, wantMsg: "gh is not logged in: run gh auth login",
		},
		{
			name: "logged out by message", repo: "o/r",
			fake: fakeGitHub{viewerErr: newCommandError([]string{"api", "user"}, 1,
				"To get started with GitHub CLI, please run:  gh auth login")},
			wantIs: ErrNotLoggedIn, wantMsg: "gh is not logged in: run gh auth login",
		},
		{
			name: "user lookup fails otherwise", repo: "o/r",
			fake:    fakeGitHub{viewerErr: newCommandError([]string{"api", "user"}, 1, "connection refused")},
			wantMsg: "failed to read the GitHub user gh is logged in as: gh api user failed (exit 1): connection refused",
		},
		{
			name: "no login", repo: "o/r", fake: fakeGitHub{viewer: ""},
			wantIs: ErrGraphQL, wantMsg: "returned no login",
		},
		{
			name: "GraphQL errors", repo: "o/r",
			fake:   fakeGitHub{viewer: "me", errors: []string{"Field 'blockedBy' doesn't exist", "second"}},
			wantIs: ErrGraphQL,
			wantMsg: "failed to read open issues of o/r: GitHub GraphQL query failed: " +
				"Field 'blockedBy' doesn't exist; second",
		},
		{
			name: "gh graphql fails", repo: "o/r",
			fake:   fakeGitHub{viewer: "me", graphQLErr: newCommandError([]string{"api", "graphql"}, 1, "gh: rate limited")},
			wantIs: ErrGraphQL,
			wantMsg: "failed to read open issues of o/r: GitHub GraphQL query failed: " +
				"gh api graphql failed (exit 1): gh: rate limited",
		},
		{
			name: "gh graphql cannot resolve the repository", repo: "o/r",
			fake: fakeGitHub{viewer: "me", graphQLErr: newCommandError([]string{"api", "graphql"}, 1,
				"gh: Could not resolve to a Repository with the name 'o/r'.")},
			wantIs:  ErrGraphQL,
			wantMsg: "failed to read open issues of o/r: GitHub GraphQL query failed: repository o/r not found",
		},
		{
			name: "repository not found", repo: "o/r", fake: fakeGitHub{viewer: "me", noRepo: true},
			wantIs: ErrGraphQL, wantMsg: "repository o/r not found",
		},
		{name: "invalid repository", repo: "o", fake: fakeGitHub{viewer: "me"}, wantMsg: `invalid repository "o"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := New(tt.fake.runner(t)).ReadBacklog(context.Background(), tt.repo, "", 0)

			require.Error(t, err)

			if tt.wantIs != nil {
				require.ErrorIs(t, err, tt.wantIs)
			}

			assert.Contains(t, err.Error(), tt.wantMsg)
			assert.Equal(t, core.BacklogRead{}, got)
		})
	}
}

func TestTracker_ReadBacklog_TruncatedLists(t *testing.T) {
	more := map[string]any{"pageInfo": map[string]any{"hasNextPage": true}, "nodes": []any{}}

	tests := []struct {
		name  string
		field string
		want  string
	}{
		{name: "labels", field: "labels", want: "issue #5 has more labels than muster reads"},
		{name: "blocking issues", field: "blockedBy", want: "issue #5 has more blocking issues than muster reads"},
		{
			name: "closing pull requests", field: "closedByPullRequestsReferences",
			want: "issue #5 has more closing pull requests than muster reads",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			issue := plainIssue(5)
			issue[tt.field] = more
			f := &fakeGitHub{viewer: "me", issues: []map[string]any{plainIssue(4), issue}}

			got, err := New(f.runner(t)).ReadBacklog(context.Background(), "o/r", "", 0)

			require.ErrorIs(t, err, ErrGraphQL)
			require.ErrorContains(t, err, tt.want)
			assert.Equal(t, core.BacklogRead{}, got)
		})
	}
}

func TestTracker_ReadBacklog_GraphQLCommandErrorKept(t *testing.T) {
	f := &fakeGitHub{viewer: "me", graphQLErr: newCommandError([]string{"api", "graphql"}, 1, "gh: Something went wrong")}

	_, err := New(f.runner(t)).ReadBacklog(context.Background(), "o/r", "", 0)

	var cmdErr *CommandError

	require.ErrorIs(t, err, ErrGraphQL)
	require.ErrorAs(t, err, &cmdErr)
	assert.Equal(t, "gh: Something went wrong", cmdErr.Stderr)
}

// A rate limit that gh ran into is found by the caller.
func TestTracker_ReadBacklog_RateLimited(t *testing.T) {
	reset := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	limited := &core.RateLimitError{Reset: reset, Err: newCommandError([]string{"api", "graphql"}, 1, "GraphQL: API rate limit exceeded")}
	f := &fakeGitHub{viewer: "me", graphQLErr: limited}

	_, err := New(f.runner(t)).ReadBacklog(context.Background(), "o/r", "", 0)

	var got *core.RateLimitError

	require.ErrorAs(t, err, &got)
	assert.Equal(t, reset, got.Reset)
}

func TestTracker_MilestoneTitle(t *testing.T) {
	milestones := []map[string]any{
		{"number": 1, "title": " Muster: 1 "},
		{"number": 2, "title": "1"},
		{"number": 3, "title": "Done"},
	}

	tests := []struct {
		graphQLErr error
		wantErrIs  error
		name       string
		repo       string
		milestone  string
		want       string
		wantErr    string
		pageSize   int
	}{
		{name: "by number", milestone: "3", want: "Done"},
		{name: "by number on a later page", milestone: "3", want: "Done", pageSize: 1},
		{name: "title wins over number", milestone: "1", want: "1"},
		{name: "by title, spaces trimmed", milestone: "  Muster: 1", want: "Muster: 1"},
		{
			name: "unknown", milestone: "9",
			wantErrIs: ErrMilestoneNotFound, wantErr: `milestone not found: "9" in o/r`,
		},
		{
			name: "gh missing", milestone: "3", graphQLErr: ErrGHNotFound,
			wantErrIs: ErrGHNotFound, wantErr: "failed to read milestones of o/r: gh (GitHub CLI) not found",
		},
		{
			name: "gh logged out", milestone: "3", graphQLErr: newCommandError([]string{"api", "graphql"}, ghExitAuth, ""),
			wantErrIs: ErrNotLoggedIn, wantErr: "failed to read milestones of o/r: gh is not logged in: run gh auth login",
		},
		{name: "bad repository", repo: "o", milestone: "3", wantErr: `invalid repository "o": must be owner/repo`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeGitHub{milestones: milestones, pageSize: tt.pageSize, graphQLErr: tt.graphQLErr}

			repo := tt.repo
			if repo == "" {
				repo = "o/r"
			}

			got, err := New(f.runner(t)).MilestoneTitle(t.Context(), repo, tt.milestone)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)

				if tt.wantErrIs != nil {
					require.ErrorIs(t, err, tt.wantErrIs)
				}

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestTracker_ReadBacklog_CanonicalRepo(t *testing.T) {
	tests := []struct {
		name          string
		nameWithOwner string
		milestone     string
		want          string
	}{
		{name: "renamed repository", nameWithOwner: "new-owner/new-name", want: "new-owner/new-name"},
		{name: "other case", nameWithOwner: "O/R", want: "O/R"},
		{name: "with a milestone", nameWithOwner: "new-owner/new-name", milestone: "v1", want: "new-owner/new-name"},
		{name: "not reported", want: "o/r"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeGitHub{
				viewer: "me", nameWithOwner: tt.nameWithOwner,
				milestones:     []map[string]any{{"number": 1, "title": "v1", "dueOn": nil}},
				issues:         []map[string]any{plainIssue(1)},
				issueMilestone: map[int]int{1: 1},
			}

			got, err := New(f.runner(t)).ReadBacklog(context.Background(), "o/r", tt.milestone, 0)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Backlog.Repo)
		})
	}
}

func TestTracker_ReadBacklog_StopsOnMissingCursor(t *testing.T) {
	gh := NewMockRunner(t)
	gh.EXPECT().Run(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, args ...string) ([]byte, error) {
		if args[1] == "user" {
			return []byte("me"), nil
		}

		return []byte(`{"data":{"repository":{"page":{"nodes":[],"pageInfo":{"hasNextPage":true,"endCursor":""}}}}}`), nil
	})

	_, err := New(gh).ReadBacklog(context.Background(), "o/r", "", 0)

	require.ErrorIs(t, err, ErrGraphQL)
	assert.ErrorContains(t, err, "next page has no new cursor")
}

func TestTracker_CheckAuth(t *testing.T) {
	args := []string{"auth", "status", "--hostname", "github.com"}
	user := []string{"api", "user", "--jq", ".login"}
	statusErr := newCommandError(args, 1, "The token in keyring is invalid.")

	tests := []struct {
		runErr   error
		userErr  error
		wantErr  error
		name     string
		text     string
		not      string
		askUser  bool
		wantFail bool
	}{
		{name: "logged in"},
		{name: "another account is broken", runErr: statusErr, askUser: true},
		{
			name: "logged out", runErr: statusErr, askUser: true, wantFail: true,
			userErr: newCommandError(user, ghExitAuth, "To get started with GitHub CLI, please run: gh auth login"),
			wantErr: ErrNotLoggedIn, text: "run gh auth login",
		},
		{
			name: "no network", runErr: statusErr, askUser: true, wantFail: true,
			userErr: newCommandError(user, 1, "error connecting to api.github.com"),
			text:    "error connecting to api.github.com", not: "not logged in",
		},
		{name: "not installed", runErr: ErrGHNotFound, wantFail: true, wantErr: ErrGHNotFound, text: "https://cli.github.com"},
		{
			name: "no answer", runErr: context.DeadlineExceeded, wantFail: true,
			wantErr: context.DeadlineExceeded, text: "GitHub login",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := NewMockRunner(t)
			gh.EXPECT().Run(mock.Anything, args).Return(nil, tt.runErr).Once()

			if tt.askUser {
				gh.EXPECT().Run(mock.Anything, user).Return([]byte("me\n"), tt.userErr).Once()
			}

			err := New(gh).CheckAuth(t.Context())

			if !tt.wantFail {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.text)

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			}

			if tt.not != "" {
				assert.NotContains(t, err.Error(), tt.not)
			}
		})
	}
}

func TestTracker_ReadBacklog_RecordedNumber(t *testing.T) {
	milestones := []map[string]any{{"number": 1, "title": "B", "dueOn": nil}, {"number": 2, "title": "Other", "dueOn": nil}}

	tests := []struct {
		name      string
		milestone string
		want      string
		number    int
		wantErr   bool
	}{
		{name: "renamed milestone is read by its number", milestone: "A", number: 1, want: "B"},
		{name: "the number wins while the title matches another milestone", milestone: "Other", number: 1, want: "B"},
		{name: "the title matches when the number is 0", milestone: "Other", want: "Other"},
		{name: "no number, no milestone", milestone: "A", wantErr: true},
		{name: "number of no milestone", milestone: "A", number: 9, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeGitHub{
				viewer: "me", milestones: milestones,
				issues:         []map[string]any{plainIssue(1), plainIssue(2)},
				issueMilestone: map[int]int{1: 1, 2: 2},
			}

			got, err := New(f.runner(t)).ReadBacklog(context.Background(), "o/r", tt.milestone, tt.number)

			if tt.wantErr {
				require.ErrorIs(t, err, ErrMilestoneNotFound)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Backlog.Milestone)
		})
	}
}

// A milestone renamed to B, then another one titled A: the backlog read of the run that recorded number 1 reads the
// issues of milestone 1, not those of the new A.
func TestTracker_ReadBacklog_RecordedNumberOverReusedTitle(t *testing.T) {
	f := &fakeGitHub{
		viewer:         "me",
		milestones:     []map[string]any{{"number": 1, "title": "B", "dueOn": nil}, {"number": 2, "title": "A", "dueOn": nil}},
		issues:         []map[string]any{plainIssue(1), plainIssue(2)},
		issueMilestone: map[int]int{1: 1, 2: 2},
	}

	got, err := New(f.runner(t)).ReadBacklog(context.Background(), "o/r", "A", 1)
	require.NoError(t, err)
	assert.Equal(t, "B", got.Backlog.Milestone)
	assert.Equal(t, 1, got.Backlog.MilestoneNumber)
	require.Len(t, got.Tasks, 1)
	assert.Equal(t, 1, got.Tasks[0].Number)
}

func TestTracker_MilestoneTitleByNumber(t *testing.T) {
	f := &fakeGitHub{milestones: []map[string]any{{"number": 4, "title": " B ", "dueOn": nil}, {"number": 5, "title": "4", "dueOn": nil}}}

	title, err := New(f.runner(t)).MilestoneTitleByNumber(context.Background(), "o/r", 4)
	require.NoError(t, err)
	assert.Equal(t, "B", title)

	_, err = New(f.runner(t)).MilestoneTitleByNumber(context.Background(), "o/r", 9)
	require.ErrorIs(t, err, ErrMilestoneNotFound)
}

func TestTracker_MilestoneNumber(t *testing.T) {
	f := &fakeGitHub{milestones: []map[string]any{{"number": 4, "title": "B", "dueOn": nil}}}

	n, err := New(f.runner(t)).MilestoneNumber(context.Background(), "o/r", "B")
	require.NoError(t, err)
	assert.Equal(t, 4, n)

	_, err = New(f.runner(t)).MilestoneNumber(context.Background(), "o/r", "A")
	require.ErrorIs(t, err, ErrMilestoneNotFound)
}

func TestTracker_RepoID(t *testing.T) {
	tests := []struct {
		err     error
		wantErr error
		name    string
		out     string
		want    string
	}{
		{name: "id", out: "123456\n", want: "123456"},
		{name: "empty answer", out: "\n", wantErr: ErrGraphQL},
		{name: "not found", err: &CommandError{ExitCode: 1, Stderr: "gh: Not Found (HTTP 404)"}, wantErr: ErrGraphQL},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := NewMockRunner(t)
			gh.EXPECT().Run(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, args ...string) ([]byte, error) {
				assert.Equal(t, []string{"api", "repos/o/r", "--jq", ".id"}, args)

				return []byte(tt.out), tt.err
			})

			got, err := New(gh).RepoID(context.Background(), "o/r")

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	_, err := New(NewMockRunner(t)).RepoID(context.Background(), "bad")
	require.Error(t, err)
}
