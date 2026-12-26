package github

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// maxClosed is how many recently closed issues are read for a triage at most, not counting the rest of the last page.
const maxClosed = 300

// issueFactsQuery reads one issue with its last comments and the pull requests that close it. The number is passed as
// a string of the query, as fieldFlag passes no numbers.
const issueFactsQuery = `query($owner: String!, $name: String!) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    page: issue(number: %d) {
      repository { nameWithOwner }
      reopened: timelineItems(last: 1, itemTypes: REOPENED_EVENT) { nodes { ... on ReopenedEvent { createdAt } } }
      openPRs: closedByPullRequestsReferences(first: 10, includeClosedPrs: false) { nodes { state url } }
      number title body state createdAt closedAt
      author { login }
      milestone { number title description }
      assignees(first: 10) { nodes { login } }
      labels(first: 100) { nodes { name } }
      comments(last: 100) { nodes { body createdAt viewerDidAuthor author { login } } }
      closedByPullRequestsReferences(first: 10, includeClosedPrs: true) { nodes { title body state url } }
    }
  }
}`

// issueIDQuery reads the node ID of one issue, whose number is passed as in issueFactsQuery.
const issueIDQuery = `query($owner: String!, $name: String!) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    page: issue(number: %d) { id }
  }
}`

// closeDuplicateMutation closes an issue as a duplicate of another one, both given by their node IDs.
const closeDuplicateMutation = `mutation($issue: ID!, $original: ID!) {
  closeIssue(input: {issueId: $issue, stateReason: DUPLICATE, duplicateIssueId: $original}) { issue { state } }
}`

// listFactsQuery lists issues of a repository, the last updated first. %s is what selects them.
const listFactsQuery = `query($owner: String!, $name: String!, $cursor: String) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    page: issues(%s, first: 100, after: $cursor, orderBy: {field: UPDATED_AT, direction: DESC}) {
      pageInfo { hasNextPage endCursor }
      nodes {
        number title body state createdAt closedAt
        author { login }
        milestone { title }
        labels(first: 100) { nodes { name } }
      }
    }
  }
}`

// login is an account as GraphQL returns it. It is null when the account is gone.
type login struct {
	Login string `json:"login"`
}

// name returns the login, or "ghost", as GitHub shows an account that is gone.
func (l *login) name() string {
	if l == nil {
		return "ghost"
	}

	return l.Login
}

// factsNode is an issue as issueFactsQuery and listFactsQuery return it.
type factsNode struct {
	CreatedAt time.Time  `json:"createdAt"`
	ClosedAt  *time.Time `json:"closedAt"`
	Author    *login     `json:"author"`
	Milestone *struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Number      int    `json:"number"`
	} `json:"milestone"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	State    string `json:"state"`
	Reopened struct {
		Nodes []struct {
			CreatedAt time.Time `json:"createdAt"`
		} `json:"nodes"`
	} `json:"reopened"`
	OpenPRs struct {
		Nodes []struct {
			State string `json:"state"`
			URL   string `json:"url"`
		} `json:"nodes"`
	} `json:"openPRs"`
	Assignees struct {
		Nodes []login `json:"nodes"`
	} `json:"assignees"`
	Labels struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	Comments struct {
		Nodes []struct {
			CreatedAt       time.Time `json:"createdAt"`
			Author          *login    `json:"author"`
			Body            string    `json:"body"`
			ViewerDidAuthor bool      `json:"viewerDidAuthor"`
		} `json:"nodes"`
	} `json:"comments"`
	ClosedByPullRequestsReferences struct {
		Nodes []struct {
			Title string `json:"title"`
			Body  string `json:"body"`
			State string `json:"state"`
			URL   string `json:"url"`
		} `json:"nodes"`
	} `json:"closedByPullRequestsReferences"`
	Number int `json:"number"`
}

// labels returns the names of the labels of the issue.
func (n *factsNode) labels() []string {
	names := make([]string, 0, len(n.Labels.Nodes))
	for _, l := range n.Labels.Nodes {
		names = append(names, l.Name)
	}

	return names
}

// facts maps the issue to the facts core defines.
func (n *factsNode) facts() core.IssueFacts {
	f := core.IssueFacts{
		Number: n.Number, Title: n.Title, Body: n.Body, Author: n.Author.name(), CreatedAt: n.CreatedAt,
		Open: n.State == stateOpen, Labels: n.labels(),
	}

	if n.ClosedAt != nil {
		f.ClosedAt = *n.ClosedAt
	}

	if n.Milestone != nil {
		f.Milestone = n.Milestone.Title
	}

	for i := range n.Comments.Nodes {
		c := &n.Comments.Nodes[i]
		f.Comments = append(f.Comments, core.CommentFacts{Author: c.Author.name(), At: c.CreatedAt, Body: c.Body})
	}

	for _, pr := range n.ClosedByPullRequestsReferences.Nodes {
		f.PullRequests = append(f.PullRequests, core.PullRequestFacts{Title: pr.Title, Body: pr.Body, State: pr.State, URL: pr.URL})
	}

	return f
}

// ReadTriageFacts reads everything that is needed to judge the issues of cmd: the issues and those they follow up on
// with their last 100 comments and their pull requests, the milestones of the issues, every open issue and those that
// were closed since cmd.ClosedSince, about 300 at most. Issues that are not there are left out.
//
// It returns errors like ReadBacklog.
//
//nolint:gocritic // hugeParam: the signature is core.TriageTracker's
func (t *Tracker) ReadTriageFacts(ctx context.Context, cmd core.RunTriage) (core.TriageFacts, error) {
	r, err := t.query(cmd.Repo)
	if err != nil {
		return core.TriageFacts{}, err
	}

	facts := core.TriageFacts{Issues: make(map[int]core.IssueFacts, len(cmd.Tasks))}

	for _, task := range cmd.Tasks {
		if err := r.addTask(ctx, &facts, task); err != nil {
			return core.TriageFacts{}, err
		}
	}

	open, err := paginate[factsNode](ctx, r, fmt.Sprintf(listFactsQuery, "states: OPEN"))
	if err != nil {
		return core.TriageFacts{}, fmt.Errorf("failed to read open issues of %s: %w", cmd.Repo, err)
	}

	for i := range open {
		facts.Open = append(facts.Open, open[i].facts())
	}

	facts.Closed, err = r.closed(ctx, cmd.ClosedSince)
	if err != nil {
		return core.TriageFacts{}, fmt.Errorf("failed to read closed issues of %s: %w", cmd.Repo, err)
	}

	return facts, nil
}

// addTask adds the issue of task, its milestone and its source to facts, unless they are there.
func (r *repoQuery) addTask(ctx context.Context, facts *core.TriageFacts, task core.TriageTask) error {
	for _, number := range []int{task.Issue, task.Source} {
		if _, known := facts.Issues[number]; known || number == 0 {
			continue
		}

		node, ok, err := r.issue(ctx, number)
		if err != nil {
			return err
		}

		if !ok {
			continue
		}

		facts.Issues[number] = node.facts()

		if node.Milestone == nil {
			continue
		}

		m := core.MilestoneFacts{Title: node.Milestone.Title, Description: node.Milestone.Description}
		if !slices.Contains(facts.Milestones, m) {
			facts.Milestones = append(facts.Milestones, m)
		}
	}

	return nil
}

// closed returns the issues that were closed since the time since, the last one first.
func (r *repoQuery) closed(ctx context.Context, since time.Time) ([]core.IssueFacts, error) {
	// GitHub filters by the last update, which is never before the issue was closed.
	query := fmt.Sprintf(listFactsQuery, `states: CLOSED, filterBy: {since: "`+since.UTC().Format(time.RFC3339)+`"}`)

	nodes, err := paginateUntil(ctx, r, query, func(nodes []factsNode) bool { return len(nodes) >= maxClosed })
	if err != nil {
		return nil, err
	}

	var closed []core.IssueFacts

	for i := range nodes {
		if at := nodes[i].ClosedAt; at != nil && !at.Before(since) {
			closed = append(closed, nodes[i].facts())
		}
	}

	slices.SortStableFunc(closed, func(a, b core.IssueFacts) int { return b.ClosedAt.Compare(a.ClosedAt) })

	return closed, nil
}

// issueNotFoundMessage is what GitHub answers when a query names an issue that does not exist, also when the number is
// that of a pull request.
const issueNotFoundMessage = "Could not resolve to an Issue"

// issue returns the issue numbered number, and false when there is none.
func (r *repoQuery) issue(ctx context.Context, number int) (*factsNode, bool, error) {
	// GitHub takes no such number, which text that names an issue may well have.
	if number > math.MaxInt32 {
		return nil, false, nil
	}

	node, err := queryPage[*factsNode](ctx, r, fmt.Sprintf(issueFactsQuery, number), "", nil)

	var cmdErr *CommandError

	switch {
	case errors.As(err, &cmdErr) && strings.Contains(cmdErr.Stderr, issueNotFoundMessage):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("failed to read issue #%d of %s/%s: %w", number, r.owner, r.name, err)
	default:
		return *node, *node != nil, nil
	}
}

// ReadIssue returns whether the issue numbered issue of repo is open, its labels, assignees and milestone, whether the user
// gh is logged in as wrote one of its last 100 comments with marker in it, whether it was reopened after that, and which
// open pull request closes it. It returns the zero value for an issue that is not there or was transferred to another repository.
func (t *Tracker) ReadIssue(ctx context.Context, repo string, issue int, marker string) (core.IssueState, error) {
	r, err := t.query(repo)
	if err != nil {
		return core.IssueState{}, err
	}

	node, ok, err := r.issue(ctx, issue)
	if err != nil || !ok {
		return core.IssueState{}, err
	}

	// GitHub answers with the issue in its new repository when it was transferred.
	if name := node.Repository.NameWithOwner; name != "" && !strings.EqualFold(name, r.nameWithOwner) {
		return core.IssueState{}, nil
	}

	state := core.IssueState{Exists: true, Open: node.State == stateOpen, Labels: node.labels()}

	if node.Milestone != nil {
		state.Milestone, state.MilestoneNumber = node.Milestone.Title, node.Milestone.Number
	}

	for i := range node.Assignees.Nodes {
		state.Assignees = append(state.Assignees, node.Assignees.Nodes[i].Login)
	}

	for _, pr := range node.OpenPRs.Nodes {
		if pr.State == stateOpen && !state.HasPR {
			state.HasPR, state.PRURL = true, pr.URL
		}
	}

	for i := range node.Comments.Nodes {
		c := &node.Comments.Nodes[i]
		if !c.ViewerDidAuthor || !strings.Contains(c.Body, marker) {
			continue
		}

		state.Commented = true

		for _, event := range node.Reopened.Nodes {
			state.Reopened = event.CreatedAt.After(c.CreatedAt)
		}
	}

	return state, nil
}

// CommentIssue adds a comment with body to the issue numbered issue of repo.
func (t *Tracker) CommentIssue(ctx context.Context, repo string, issue int, body string) error {
	return t.request(ctx, repo, "comment on issue #"+strconv.Itoa(issue), "POST", issuePath(issue, "comments"), fieldFlag, "body="+body)
}

// AddLabel adds label to the issue numbered issue of repo. A label that repo does not have is created first.
func (t *Tracker) AddLabel(ctx context.Context, repo string, issue int, label core.Label) error {
	// Who may label issues may not always create labels, so that is only done when it has to be.
	err := t.request(ctx, repo, "look up the label "+label.Name, "GET", "labels/"+url.PathEscape(label.Name))
	if hasStatus(err, "HTTP 404") {
		err = t.request(ctx, repo, "create the label "+label.Name, "POST", "labels",
			fieldFlag, "name="+label.Name, fieldFlag, "color="+label.Color, fieldFlag, "description="+label.Description)

		// Another process may have created it meanwhile, which GitHub calls invalid.
		if hasStatus(err, "HTTP 422") {
			err = nil
		}
	}

	if err != nil {
		return err
	}

	return t.request(ctx, repo, "label issue #"+strconv.Itoa(issue), "POST", issuePath(issue, "labels"), fieldFlag, "labels[]="+label.Name)
}

// RemoveLabel removes the label called name from the issue numbered issue of repo. An issue without it is fine.
func (t *Tracker) RemoveLabel(ctx context.Context, repo string, issue int, name string) error {
	err := t.request(ctx, repo, "remove the label "+name+" from issue #"+strconv.Itoa(issue), "DELETE",
		issuePath(issue, "labels", url.PathEscape(name)))

	// GitHub also answers with 404 when the account may not change the issue, in other words.
	if hasStatus(err, "Label does not exist") {
		return nil
	}

	return err
}

// CloseDuplicate closes the issue numbered issue of repo as a duplicate of its issue original.
func (t *Tracker) CloseDuplicate(ctx context.Context, repo string, issue, original int) error {
	r, err := t.query(repo)
	if err != nil {
		return err
	}

	var vars []string

	for _, field := range []struct {
		name   string
		number int
	}{{name: "issue", number: issue}, {name: "original", number: original}} {
		node, err := queryPage[struct {
			ID string `json:"id"`
		}](ctx, r, fmt.Sprintf(issueIDQuery, field.number), "", nil)
		if err != nil {
			return fmt.Errorf("failed to look up issue #%d of %s: %w", field.number, repo, err)
		}

		vars = append(vars, field.name+"="+node.ID)
	}

	if _, err := t.gh.Run(ctx, graphQLArgs(closeDuplicateMutation, vars...)...); err != nil {
		return fmt.Errorf("failed to close issue #%d as a duplicate of #%d: %w", issue, original, r.queryError(err))
	}

	return nil
}

// issuePath returns the path of a part of the issue numbered issue, below its repository in GitHub's REST API.
func issuePath(issue int, elem ...string) string {
	return "issues/" + strconv.Itoa(issue) + "/" + strings.Join(elem, "/")
}

// hasStatus reports whether err is from a call that GitHub answered with text, a status such as "HTTP 404" or a message.
func hasStatus(err error, text string) bool {
	var cmdErr *CommandError

	return errors.As(err, &cmdErr) && strings.Contains(cmdErr.Stderr, text)
}

// request sends a request with method to path below repo in GitHub's REST API, with the fields as gh takes them. what
// says for the error what it is to do.
func (t *Tracker) request(ctx context.Context, repo, what, method, path string, fields ...string) error {
	r, err := t.query(repo)
	if err != nil {
		return err
	}

	args := []string{"api", "--method", method, "repos/" + r.owner + "/" + r.name + "/" + path, "--silent"}
	if _, err := t.gh.Run(ctx, append(args, fields...)...); err != nil {
		return fmt.Errorf("failed to %s: %w", what, err)
	}

	return nil
}
