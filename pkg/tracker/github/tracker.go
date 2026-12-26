package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// Errors wrapped by the errors Tracker returns.
var (
	// ErrNotLoggedIn means gh runs but is not logged in to GitHub.
	ErrNotLoggedIn = errors.New("gh is not logged in: run gh auth login")
	// ErrMilestoneNotFound means the repository has no milestone with the given title or number.
	ErrMilestoneNotFound = errors.New("milestone not found")
	// ErrGraphQL means GitHub answered a GraphQL query with errors or with data muster cannot read.
	ErrGraphQL = errors.New("GitHub GraphQL query failed")
)

// ghExitAuth is the exit status gh uses when it needs authentication.
const ghExitAuth = 4

// authTimeout limits the check of the login, which asks GitHub.
const authTimeout = 30 * time.Second

var (
	_ core.Tracker       = (*Tracker)(nil)
	_ core.TriageTracker = (*Tracker)(nil)
)

// Tracker reads a GitHub repository's backlog, and changes the issues that were triaged, through gh. It implements
// core.Tracker and core.TriageTracker.
type Tracker struct {
	gh Runner
}

// New returns a Tracker that runs gh through gh.
func New(gh Runner) *Tracker {
	return &Tracker{gh: gh}
}

// ReadBacklog returns the open issues of repo ("owner/repo") in scope, with every page read: the issues of
// milestone, matched by number first when number is not 0 and else by exact title or number, or every open issue when milestone is empty.
// When number is not 0 and a milestone has it, that milestone is read whatever its title is now: a run records the
// number, so that it goes on after the milestone is renamed, and does not switch to another milestone that took the
// title later. Without such a milestone the title is matched.
// It also reads the login of the user gh is logged in as, the numbers of every open issue of repo and which blockers were
// closed as a duplicate of what. The backlog's
// Repo is the repository's canonical name as GitHub reports it, which may differ from repo in case or after a
// rename or transfer.
//
// It returns an error wrapping ErrGHNotFound when gh is not installed, ErrNotLoggedIn when gh is not logged in,
// ErrMilestoneNotFound when repo has no such milestone and ErrGraphQL when a query fails.
func (t *Tracker) ReadBacklog(ctx context.Context, repo, milestone string, number int) (core.BacklogRead, error) {
	r, err := t.query(repo)
	if err != nil {
		return core.BacklogRead{}, err
	}

	viewer, err := t.viewer(ctx)
	if err != nil {
		return core.BacklogRead{}, err
	}

	var ms *milestoneNode

	if milestone = strings.TrimSpace(milestone); milestone != "" {
		if ms, err = r.milestone(ctx, milestone, number); err != nil {
			return core.BacklogRead{}, err
		}
	}

	issues, err := r.issues(ctx, ms)
	if err != nil {
		return core.BacklogRead{}, fmt.Errorf("failed to read open issues of %s: %w", repo, err)
	}

	read := core.BacklogRead{
		Tasks:   make([]core.TaskObserved, 0, len(issues)),
		Backlog: core.BacklogObserved{Repo: repo, Viewer: viewer, Tasks: make([]int, 0, len(issues))},
	}

	for i := range issues {
		task, err := issues[i].task()
		if err != nil {
			return core.BacklogRead{}, fmt.Errorf("failed to read open issues of %s: %w", repo, err)
		}

		read.Tasks = append(read.Tasks, task)
		read.Backlog.Tasks = append(read.Backlog.Tasks, issues[i].Number)
	}

	if ms == nil {
		read.Backlog.OpenIssues = slices.Clone(read.Backlog.Tasks)
	} else {
		read.Backlog.Milestone, read.Backlog.MilestoneNumber = ms.Title, ms.Number

		if read.Backlog.OpenIssues, err = r.openNumbers(ctx); err != nil {
			return core.BacklogRead{}, fmt.Errorf("failed to read open issues of %s: %w", repo, err)
		}
	}

	// The backlog is recorded under the name GitHub gives the repository, not the one typed, so a renamed or
	// transferred repository, or one typed in another case, compares equal to the names in blockers and pull requests.
	if r.nameWithOwner != "" {
		read.Backlog.Repo = r.nameWithOwner
	}

	slices.SortFunc(read.Tasks, func(a, b core.TaskObserved) int { return cmp.Compare(a.Number, b.Number) })
	slices.Sort(read.Backlog.Tasks)
	slices.Sort(read.Backlog.OpenIssues)
	read.Backlog.Tasks = slices.Compact(read.Backlog.Tasks)
	read.Backlog.OpenIssues = slices.Compact(read.Backlog.OpenIssues)

	if err := r.readDuplicates(ctx, issues, &read.Backlog); err != nil {
		return core.BacklogRead{}, fmt.Errorf("failed to read the closed blockers of %s: %w", repo, err)
	}

	return read, nil
}

// MilestoneTitle returns the title, without surrounding white space, of milestone in repo ("owner/repo"). milestone
// is matched like ReadBacklog matches it: by exact title first and else by number, among open and closed milestones.
//
// It returns an error wrapping ErrGHNotFound when gh is not installed, ErrNotLoggedIn when gh is not logged in,
// ErrMilestoneNotFound when repo has no such milestone and ErrGraphQL when the query fails.
func (t *Tracker) MilestoneTitle(ctx context.Context, repo, milestone string) (string, error) {
	r, err := t.query(repo)
	if err != nil {
		return "", err
	}

	ms, err := r.milestone(ctx, strings.TrimSpace(milestone), 0)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(ms.Title), nil
}

// MilestoneTitleByNumber returns the title, without surrounding white space, of the milestone of repo ("owner/repo")
// numbered number, among open and closed milestones. The errors are those of MilestoneTitle.
func (t *Tracker) MilestoneTitleByNumber(ctx context.Context, repo string, number int) (string, error) {
	r, err := t.query(repo)
	if err != nil {
		return "", err
	}

	nodes, err := paginate[milestoneNode](ctx, r, milestonesQuery)
	if err != nil {
		return "", fmt.Errorf("failed to read milestones of %s/%s: %w", r.owner, r.name, err)
	}

	for i := range nodes {
		if nodes[i].Number == number {
			return strings.TrimSpace(nodes[i].Title), nil
		}
	}

	return "", fmt.Errorf("%w: number %d in %s/%s", ErrMilestoneNotFound, number, r.owner, r.name)
}

// MilestoneNumber returns the number of milestone in repo ("owner/repo"), which a rename of the milestone keeps.
// milestone is matched like MilestoneTitle matches it. The errors are those of MilestoneTitle.
func (t *Tracker) MilestoneNumber(ctx context.Context, repo, milestone string) (int, error) {
	r, err := t.query(repo)
	if err != nil {
		return 0, err
	}

	ms, err := r.milestone(ctx, strings.TrimSpace(milestone), 0)
	if err != nil {
		return 0, err
	}

	return ms.Number, nil
}

// RepoID returns the GitHub ID of repo ("owner/repo"), which a rename or transfer of the repository keeps. GitHub
// answers for a name the repository had before as well, so the old and the new name give the same ID.
//
// It returns an error wrapping ErrGHNotFound when gh is not installed, ErrNotLoggedIn when gh is not logged in and
// ErrGraphQL when GitHub does not answer with an ID.
func (t *Tracker) RepoID(ctx context.Context, repo string) (string, error) {
	r, err := t.query(repo)
	if err != nil {
		return "", err
	}

	out, err := t.gh.Run(ctx, "api", "repos/"+r.owner+"/"+r.name, "--jq", ".id")
	if err != nil {
		return "", r.queryError(err)
	}

	id := strings.TrimSpace(string(out))
	if id == "" {
		return "", fmt.Errorf("%w: no ID for repository %s/%s", ErrGraphQL, r.owner, r.name)
	}

	return id, nil
}

// CheckAuth returns an error unless gh is logged in to github.com. The error wraps ErrGHNotFound when gh is not
// installed and ErrNotLoggedIn when gh is logged out. gh auth status also fails for another account than the active
// one and without a network, so when it does, reading the user decides.
func (t *Tracker) CheckAuth(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, authTimeout)
	defer cancel()

	_, err := t.gh.Run(ctx, "auth", "status", "--hostname", "github.com")

	var cmdErr *CommandError

	switch {
	case err == nil:
		return nil
	case errors.As(err, &cmdErr):
		_, err = t.viewer(ctx)

		return err
	default:
		return fmt.Errorf("failed to check the GitHub login: %w", err)
	}
}

// query returns a repoQuery for repo, or an error when repo is not "owner/repo".
func (t *Tracker) query(repo string) (*repoQuery, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return nil, fmt.Errorf("invalid repository %q: must be owner/repo", repo)
	}

	return &repoQuery{gh: t.gh, owner: owner, name: name}, nil
}

// viewer returns the login of the user gh is logged in as.
func (t *Tracker) viewer(ctx context.Context) (string, error) {
	out, err := t.gh.Run(ctx, "api", "user", "--jq", ".login")
	if err != nil {
		if errors.Is(err, ErrGHNotFound) {
			return "", err
		}

		var cmdErr *CommandError
		if errors.As(err, &cmdErr) && notLoggedIn(cmdErr) {
			return "", fmt.Errorf("%w (%w)", ErrNotLoggedIn, err)
		}

		return "", fmt.Errorf("failed to read the GitHub user gh is logged in as: %w", err)
	}

	login := strings.TrimSpace(string(out))
	if login == "" {
		return "", fmt.Errorf("%w: gh api user returned no login", ErrGraphQL)
	}

	return login, nil
}

// notLoggedIn reports whether a failed gh command failed because gh is not logged in.
func notLoggedIn(e *CommandError) bool {
	stderr := strings.ToLower(e.Stderr)

	return e.ExitCode == ghExitAuth || strings.Contains(stderr, "gh auth login") || strings.Contains(stderr, "not logged")
}

// repoQuery runs GraphQL queries against one repository.
type repoQuery struct {
	gh    Runner
	owner string
	name  string
	// nameWithOwner is the repository's canonical "owner/repo" as GitHub last reported it, empty until a query
	// returns it. It differs from owner/name in case, or after a rename or transfer.
	nameWithOwner string
}

// pageInfo tells whether a connection has more pages.
type pageInfo struct {
	EndCursor   string `json:"endCursor"`
	HasNextPage bool   `json:"hasNextPage"`
}

// connection is one page of a GraphQL connection.
type connection[T any] struct {
	Nodes    []T      `json:"nodes"`
	PageInfo pageInfo `json:"pageInfo"`
}

// repositoryData is the data of a query on a repository with one field, named by the query alias "page", which is
// mostly a paginated connection, and the repository's canonical name.
type repositoryData[P any] struct {
	Repository *struct {
		Page          P      `json:"page"`
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

// graphQLResponse is the body of a GraphQL response.
type graphQLResponse[T any] struct {
	Data   T `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// fieldFlag passes a GraphQL variable to gh api as a string, never converted to a number or boolean.
const fieldFlag = "-f"

// paginate runs query, whose paginated connection is aliased "page" and takes $cursor, once per page with vars
// ("name=value" pairs) and returns the nodes of every page.
func paginate[T any](ctx context.Context, r *repoQuery, query string, vars ...string) ([]T, error) {
	return paginateUntil(ctx, r, query, func([]T) bool { return false }, vars...)
}

// paginateUntil is paginate, but reads no further page once enough returns true for the nodes read so far.
func paginateUntil[T any](ctx context.Context, r *repoQuery, query string, enough func([]T) bool, vars ...string) ([]T, error) {
	var (
		nodes  []T
		cursor string
	)

	for {
		page, err := queryPage[connection[T]](ctx, r, query, cursor, vars)
		if err != nil {
			return nil, err
		}

		nodes = append(nodes, page.Nodes...)

		if !page.PageInfo.HasNextPage || enough(nodes) {
			return nodes, nil
		}

		if page.PageInfo.EndCursor == "" || page.PageInfo.EndCursor == cursor {
			return nil, fmt.Errorf("%w: next page has no new cursor", ErrGraphQL)
		}

		cursor = page.PageInfo.EndCursor
	}
}

// graphQLArgs returns the arguments of gh that run query with vars, each "name=value".
func graphQLArgs(query string, vars ...string) []string {
	args := make([]string, 0, 4+2*len(vars))
	args = append(args, "api", "graphql", fieldFlag, "query="+query)

	for _, v := range vars {
		args = append(args, fieldFlag, v)
	}

	return args
}

// queryPage runs query, as paginate describes it, for the page after cursor, the first one when that is empty, and
// returns the field aliased "page". It records the repository's canonical name in r.
func queryPage[P any](ctx context.Context, r *repoQuery, query, cursor string, vars []string) (*P, error) {
	args := graphQLArgs(query, "owner="+r.owner, "name="+r.name)

	for _, v := range vars {
		args = append(args, fieldFlag, v)
	}

	if cursor != "" {
		args = append(args, fieldFlag, "cursor="+cursor)
	}

	data, err := runQuery[repositoryData[P]](ctx, r, args)
	if err != nil {
		return nil, err
	}

	if data.Repository == nil {
		return nil, fmt.Errorf("%w: repository %s/%s not found", ErrGraphQL, r.owner, r.name)
	}

	if name := data.Repository.NameWithOwner; name != "" {
		r.nameWithOwner = name
	}

	return &data.Repository.Page, nil
}

// runQuery runs gh with args, those of a GraphQL query, and returns the data of the answer. An answer with errors is an
// error, also when it has data.
func runQuery[D any](ctx context.Context, r *repoQuery, args []string) (*D, error) {
	out, err := r.gh.Run(ctx, args...)
	if err != nil {
		return nil, r.queryError(err)
	}

	var resp graphQLResponse[D]
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("%w: bad response: %w", ErrGraphQL, err)
	}

	if len(resp.Errors) > 0 {
		msgs := make([]string, 0, len(resp.Errors))
		for _, e := range resp.Errors {
			msgs = append(msgs, e.Message)
		}

		return nil, fmt.Errorf("%w: %s", ErrGraphQL, strings.Join(msgs, "; "))
	}

	return &resp.Data, nil
}

// repoNotFoundMessage is what GitHub answers when a query names a repository that does not exist or is not visible.
const repoNotFoundMessage = "Could not resolve to a Repository"

// queryError returns the error for a failed "gh api graphql" run. gh exits with a non-zero status when GitHub
// answers with GraphQL errors, so a *CommandError is wrapped with ErrGraphQL and kept in the chain; a repository
// GitHub cannot resolve is reported as not found. A *CommandError because gh is not logged in is wrapped with
// ErrNotLoggedIn instead. Other errors, such as a missing gh, are returned as they are.
func (r *repoQuery) queryError(err error) error {
	var cmdErr *CommandError
	if !errors.As(err, &cmdErr) {
		return err
	}

	if notLoggedIn(cmdErr) {
		return fmt.Errorf("%w (%w)", ErrNotLoggedIn, err)
	}

	if strings.Contains(cmdErr.Stderr, repoNotFoundMessage) {
		return fmt.Errorf("%w: repository %s/%s not found (%w)", ErrGraphQL, r.owner, r.name, err)
	}

	return fmt.Errorf("%w: %w", ErrGraphQL, err)
}

// milestonesQuery lists the milestones of a repository, open and closed.
const milestonesQuery = `query($owner: String!, $name: String!, $cursor: String) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    page: milestones(first: 100, after: $cursor, states: [OPEN, CLOSED]) {
      pageInfo { hasNextPage endCursor }
      nodes { number title dueOn }
    }
  }
}`

// milestoneNode is a milestone as GraphQL returns it.
type milestoneNode struct {
	DueOn  *time.Time `json:"dueOn"`
	Title  string     `json:"title"`
	Number int        `json:"number"`
}

// milestone returns the milestone of the repository numbered number, when that is not 0 and there is one, or else the
// one that findMilestone finds for milestone. It returns an error wrapping ErrMilestoneNotFound when there is none.
func (r *repoQuery) milestone(ctx context.Context, milestone string, number int) (*milestoneNode, error) {
	nodes, err := paginate[milestoneNode](ctx, r, milestonesQuery)
	if err != nil {
		return nil, fmt.Errorf("failed to read milestones of %s/%s: %w", r.owner, r.name, err)
	}

	var ms *milestoneNode

	if number != 0 {
		for i := range nodes {
			if nodes[i].Number == number {
				ms = &nodes[i]

				break
			}
		}
	}

	if ms == nil {
		ms = findMilestone(nodes, milestone)
	}

	if ms == nil {
		return nil, fmt.Errorf("%w: %q in %s/%s", ErrMilestoneNotFound, milestone, r.owner, r.name)
	}

	return ms, nil
}

// findMilestone returns the milestone of nodes whose title is milestone or, when none is, whose number milestone is,
// or nil when there is neither.
func findMilestone(nodes []milestoneNode, milestone string) *milestoneNode {
	for i := range nodes {
		if strings.TrimSpace(nodes[i].Title) == milestone {
			return &nodes[i]
		}
	}

	number, err := strconv.Atoi(milestone)
	if err != nil {
		return nil
	}

	for i := range nodes {
		if nodes[i].Number == number {
			return &nodes[i]
		}
	}

	return nil
}

// issuesQuery lists the open issues of a repository with the facts muster needs. %s is the filterBy argument, empty
// for every open issue.
const issuesQuery = `query($owner: String!, $name: String!, $cursor: String%s) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    page: issues(states: OPEN, first: 100, after: $cursor%s, orderBy: {field: CREATED_AT, direction: ASC}) {
      pageInfo { hasNextPage endCursor }
      nodes {
        number title body
        authorAssociation author { login }
        milestone { title dueOn }
        assignees(first: 10) { nodes { login } }
        labels(first: 100) { pageInfo { hasNextPage } nodes { name } }
        subIssuesSummary { total completed }
        blockedBy(first: 50) { pageInfo { hasNextPage } nodes { ` + blockerFields + ` } }
        closedByPullRequestsReferences(first: 10, includeClosedPrs: false) {
          pageInfo { hasNextPage }
          nodes { number state repository { nameWithOwner } }
        }
      }
    }
  }
}`

// openNumbersQuery lists the numbers of the open issues of a repository.
const openNumbersQuery = `query($owner: String!, $name: String!, $cursor: String) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    page: issues(states: OPEN, first: 100, after: $cursor) {
      pageInfo { hasNextPage endCursor }
      nodes { number }
    }
  }
}`

// stateOpen is the GraphQL state of an open issue or pull request.
const stateOpen = "OPEN"

// issueNode is an issue as issuesQuery returns it.
type issueNode struct {
	Milestone *struct {
		DueOn *time.Time `json:"dueOn"`
		Title string     `json:"title"`
	} `json:"milestone"`
	// Author is nil when the account was deleted.
	Author *struct {
		Login string `json:"login"`
	} `json:"author"`
	AuthorAssociation string `json:"authorAssociation"`
	Title             string `json:"title"`
	Body              string `json:"body"`
	Assignees         struct {
		Nodes []struct {
			Login string `json:"login"`
		} `json:"nodes"`
	} `json:"assignees"`
	Labels struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
		PageInfo pageInfo `json:"pageInfo"`
	} `json:"labels"`
	BlockedBy                      connection[blockerNode] `json:"blockedBy"`
	ClosedByPullRequestsReferences struct {
		Nodes []struct {
			State      string `json:"state"`
			Repository struct {
				NameWithOwner string `json:"nameWithOwner"`
			} `json:"repository"`
			Number int `json:"number"`
		} `json:"nodes"`
		PageInfo pageInfo `json:"pageInfo"`
	} `json:"closedByPullRequestsReferences"`
	SubIssuesSummary struct {
		Total     int `json:"total"`
		Completed int `json:"completed"`
	} `json:"subIssuesSummary"`
	Number int `json:"number"`
}

// issues returns the open issues of the repository, of milestone ms when it is not nil.
func (r *repoQuery) issues(ctx context.Context, ms *milestoneNode) ([]issueNode, error) {
	if ms == nil {
		return paginate[issueNode](ctx, r, fmt.Sprintf(issuesQuery, "", ""))
	}

	q := fmt.Sprintf(issuesQuery, ", $milestone: String", ", filterBy: {milestoneNumber: $milestone}")

	return paginate[issueNode](ctx, r, q, "milestone="+strconv.Itoa(ms.Number))
}

// openNumbers returns the numbers of every open issue of the repository.
func (r *repoQuery) openNumbers(ctx context.Context) ([]int, error) {
	nodes, err := paginate[struct {
		Number int `json:"number"`
	}](ctx, r, openNumbersQuery)
	if err != nil {
		return nil, err
	}

	numbers := make([]int, 0, len(nodes))
	for _, n := range nodes {
		numbers = append(numbers, n.Number)
	}

	return numbers, nil
}

// task maps the issue to the facts core records. It returns an error wrapping ErrGraphQL when a list that decides
// the issue's status (labels, blocking issues, closing pull requests) has more entries than one page holds: a
// status derived from part of a list could be wrong. Assignees are not checked: GitHub allows at most 10.
func (n *issueNode) task() (core.TaskObserved, error) {
	lists := []struct {
		name string
		more bool
	}{
		{name: "labels", more: n.Labels.PageInfo.HasNextPage},
		{name: "blocking issues", more: n.BlockedBy.PageInfo.HasNextPage},
		{name: "closing pull requests", more: n.ClosedByPullRequestsReferences.PageInfo.HasNextPage},
	}

	for _, l := range lists {
		if l.more {
			return core.TaskObserved{}, fmt.Errorf("%w: issue #%d has more %s than muster reads", ErrGraphQL, n.Number, l.name)
		}
	}

	t := core.TaskObserved{
		Number:        n.Number,
		Title:         n.Title,
		Body:          n.Body,
		OpenSubIssues: max(0, n.SubIssuesSummary.Total-n.SubIssuesSummary.Completed),
		// core.AuthorRelation has GitHub's names in lower case.
		Author: &core.Author{Relation: core.AuthorRelation(strings.ToLower(n.AuthorAssociation))},
	}

	if n.Author != nil {
		t.Author.Login = n.Author.Login
	}

	if n.Milestone != nil {
		t.Milestone = &core.Milestone{Title: n.Milestone.Title, DueOn: n.Milestone.DueOn}
	}

	for _, l := range n.Labels.Nodes {
		t.Labels = append(t.Labels, l.Name)
	}

	for _, a := range n.Assignees.Nodes {
		t.Assignees = append(t.Assignees, a.Login)
	}

	for i := range n.BlockedBy.Nodes {
		t.BlockedBy = append(t.BlockedBy, n.BlockedBy.Nodes[i].ref())
	}

	for _, pr := range n.ClosedByPullRequestsReferences.Nodes {
		t.ClosingPRs = append(t.ClosingPRs, core.PullRef{
			Repo: pr.Repository.NameWithOwner, Number: pr.Number, Open: pr.State == stateOpen,
		})
	}

	return t, nil
}
