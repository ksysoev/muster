package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// ErrPushed means something was pushed to a pull request while it was read.
var ErrPushed = errors.New("the pull request changed while it was read")

// gateTimeout limits a read of what the merge gate needs to know.
const gateTimeout = 30 * time.Second

// gateQuery reads everything the merge gate needs to know in one request, so that it is all about the same commit. Only
// the checks may need more pages.
const gateQuery = `query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      url viewerDidAuthor state isDraft mergeable mergeStateStatus reviewDecision createdAt updatedAt headRefOid baseRefName isInMergeQueue
      autoMergeRequest { enabledAt }
      baseRef { target { ... on Commit { statusCheckRollup { state } } } }
      latestOpinionatedReviews(first: 100) { nodes { author { login } state submittedAt } }
      closingIssuesReferences(first: 50) { nodes { number repository { nameWithOwner } } }
      commits(last: 1) { nodes { commit {
        oid committedDate
        checkSuites(first: 100) { nodes {
          databaseId status conclusion app { slug } workflowRun { event workflow { databaseId name } }
        } }
        statusCheckRollup { contexts(first: 100, after: $after) {
          pageInfo { hasNextPage endCursor }
          nodes {
            ... on CheckRun {
              name status conclusion isRequired(pullRequestNumber: $number)
              checkSuite { databaseId app { slug } workflowRun { event workflow { databaseId name } } }
            }
            ... on StatusContext { context state isRequired(pullRequestNumber: $number) }
          }
        } }
      } } }
    }
  }
}`

// gateResponse is GitHub's answer to gateQuery.
type gateResponse struct {
	Data struct {
		Repository struct {
			PullRequest *gatePullRequest `json:"pullRequest"`
		} `json:"repository"`
	} `json:"data"`
}

// gatePullRequest is the pull request in GitHub's answer to gateQuery.
type gatePullRequest struct {
	CreatedAt        time.Time `json:"createdAt"`
	UpdatedAt        time.Time `json:"updatedAt"`
	AutoMergeRequest *struct{} `json:"autoMergeRequest"`
	BaseRef          *struct {
		Target struct {
			StatusCheckRollup *struct{} `json:"statusCheckRollup"`
		} `json:"target"`
	} `json:"baseRef"`
	URL              string `json:"url"`
	State            string `json:"state"`
	Mergeable        string `json:"mergeable"`
	MergeStateStatus string `json:"mergeStateStatus"`
	ReviewDecision   string `json:"reviewDecision"`
	HeadRefOid       string `json:"headRefOid"`
	BaseRefName      string `json:"baseRefName"`
	Reviews          struct {
		Nodes []gateReview `json:"nodes"`
	} `json:"latestOpinionatedReviews"`
	ClosingIssues struct {
		Nodes []struct {
			Repository struct {
				NameWithOwner string `json:"nameWithOwner"`
			} `json:"repository"`
			Number int `json:"number"`
		} `json:"nodes"`
	} `json:"closingIssuesReferences"`
	Commits struct {
		Nodes []struct {
			Commit gateCommit `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
	ViewerDidAuthor bool `json:"viewerDidAuthor"`
	IsDraft         bool `json:"isDraft"`
	IsInMergeQueue  bool `json:"isInMergeQueue"`
}

// gateReview is a review that approves, requests changes or was dismissed, the latest of its author.
type gateReview struct {
	SubmittedAt time.Time `json:"submittedAt"`
	Author      struct {
		Login string `json:"login"`
	} `json:"author"`
	State string `json:"state"`
}

// gateCommit is the last commit of a pull request with one page of its checks.
type gateCommit struct {
	CommittedDate     time.Time `json:"committedDate"`
	StatusCheckRollup *struct {
		Contexts struct {
			PageInfo struct {
				EndCursor   string `json:"endCursor"`
				HasNextPage bool   `json:"hasNextPage"`
			} `json:"pageInfo"`
			Nodes []gateCheck `json:"nodes"`
		} `json:"contexts"`
	} `json:"statusCheckRollup"`
	OID         string `json:"oid"`
	CheckSuites struct {
		Nodes []checkSuite `json:"nodes"`
	} `json:"checkSuites"`
}

// checkSuite holds the checks that one app, or one run of a GitHub Actions workflow, made for a commit. A later one has a
// higher id.
type checkSuite struct {
	App struct {
		Slug string `json:"slug"`
	} `json:"app"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	// WorkflowRun is empty for other apps than GitHub Actions.
	WorkflowRun struct {
		Event    string `json:"event"`
		Workflow struct {
			Name       string `json:"name"`
			DatabaseID int64  `json:"databaseId"`
		} `json:"workflow"`
	} `json:"workflowRun"`
	DatabaseID int64 `json:"databaseId"`
}

// suiteSource is what makes check suites. A later suite of the same source takes the place of an earlier one.
type suiteSource struct {
	app, event string
	workflow   int64
}

// source returns what made the suite.
func (s *checkSuite) source() suiteSource {
	return suiteSource{app: s.App.Slug, event: s.WorkflowRun.Event, workflow: s.WorkflowRun.Workflow.DatabaseID}
}

// gateCheck is a check run, which has a name, or a commit status, which has a context.
type gateCheck struct {
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	Conclusion string     `json:"conclusion"`
	Context    string     `json:"context"`
	State      string     `json:"state"`
	CheckSuite checkSuite `json:"checkSuite"`
	IsRequired bool       `json:"isRequired"`
}

// ReadGate reads what the merge gate needs to know about the pull request at url. It returns the errors of
// PullRequestState, and one wrapping ErrPushed when the checks it read are not those of the head commit.
func (f *Forge) ReadGate(ctx context.Context, repo, url string) (core.GateObserved, error) {
	named, number, err := parsePullRequest(url)
	if err != nil {
		return core.GateObserved{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, gateTimeout)
	defer cancel()

	pr, err := f.readGatePage(ctx, repo, number, "")
	if err != nil {
		return core.GateObserved{}, err
	}

	if err := checkRepository(repo, named, pr.URL); err != nil {
		return core.GateObserved{}, err
	}

	facts := core.GateObserved{
		Draft: pr.IsDraft, Mergeable: core.Mergeable(strings.ToLower(pr.Mergeable)),
		MergeStatus:    core.MergeStatus(strings.ToLower(pr.MergeStateStatus)),
		ReviewDecision: core.ReviewDecision(strings.ToLower(pr.ReviewDecision)),
		Base:           pr.BaseRefName, Head: pr.HeadRefOid, CreatedAt: pr.CreatedAt, UpdatedAt: pr.UpdatedAt,
		BaseHasChecks: pr.BaseRef != nil && pr.BaseRef.Target.StatusCheckRollup != nil,
		Queued:        pr.IsInMergeQueue || pr.AutoMergeRequest != nil,
		OtherAuthor:   !pr.ViewerDidAuthor,
	}

	for _, issue := range pr.ClosingIssues.Nodes {
		if m := pullRequestPattern.FindStringSubmatch(pr.URL); len(m) > 0 && strings.EqualFold(m[1], issue.Repository.NameWithOwner) {
			facts.Closes = append(facts.Closes, issue.Number)
		}
	}

	if facts.State, err = parseState(pr.State); err != nil {
		return core.GateObserved{}, err
	}

	for _, r := range pr.Reviews.Nodes {
		facts.Reviews = append(facts.Reviews, core.Review{
			Author: r.Author.Login, At: r.SubmittedAt, ChangesRequested: r.State == "CHANGES_REQUESTED",
		})
	}

	// What else there is to know about a pull request that is not open does not matter.
	if facts.State != core.PullRequestOpen {
		return facts, nil
	}

	commit, checks, err := f.readChecks(ctx, repo, number, pr)
	if err != nil {
		return core.GateObserved{}, err
	}

	facts.HeadAt, facts.Checks = commit.CommittedDate, countedChecks(commit.CheckSuites.Nodes, checks)

	return facts, nil
}

// readChecks returns the head commit of pr, the first page of its answer, and all its checks.
func (f *Forge) readChecks(ctx context.Context, repo, number string, pr *gatePullRequest) (*gateCommit, []gateCheck, error) {
	var checks []gateCheck

	for head := pr.HeadRefOid; ; {
		if len(pr.Commits.Nodes) != 1 || pr.Commits.Nodes[0].Commit.OID != head {
			return nil, nil, ErrPushed
		}

		commit := &pr.Commits.Nodes[0].Commit
		if commit.StatusCheckRollup == nil {
			return commit, checks, nil
		}

		page := &commit.StatusCheckRollup.Contexts
		checks = append(checks, page.Nodes...)

		if !page.PageInfo.HasNextPage {
			return commit, checks, nil
		}

		var err error
		if pr, err = f.readGatePage(ctx, repo, number, page.PageInfo.EndCursor); err != nil {
			return nil, nil, err
		}
	}
}

// readGatePage runs gateQuery for the checks after the cursor after, or the first ones when it is empty.
func (f *Forge) readGatePage(ctx context.Context, repo, number, after string) (*gatePullRequest, error) {
	// -f passes a string and -F a number.
	const text = "-f"

	owner, name, _ := strings.Cut(repo, "/")

	args := []string{"api", "graphql", text, "query=" + gateQuery, text, "owner=" + owner, text, "name=" + name, "-F", "number=" + number}
	if after != "" {
		args = append(args, text, "after="+after)
	}

	out, err := f.gh.Run(ctx, args...)
	if err != nil {
		return nil, readError(err)
	}

	var res gateResponse
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadResponse, err)
	}

	if res.Data.Repository.PullRequest == nil {
		return nil, fmt.Errorf("%w: no pull request", ErrBadResponse)
	}

	return res.Data.Repository.PullRequest, nil
}

// countedChecks returns the checks of a commit with the check suites suites that tell how it is now.
//
// Those of a suite that a later one took the place of, because the workflow was triggered again, are left out when they
// were canceled or when a later suite has a check of the same name that was not skipped. GitHub lists a job that was run
// again only once, so checks of one name in one suite are different jobs, and all of them count.
//
// The latest run of a workflow is a check of its own, named after the workflow, while it is unfinished, as it may have no
// jobs yet, and when it failed without a job that says so, such as for a broken workflow file. Suites of other apps are
// not, as some never report anything.
func countedChecks(suites []checkSuite, checks []gateCheck) []core.Check {
	type job struct {
		name   string
		source suiteSource
	}

	var (
		latest    = make(map[suiteSource]int64)
		latestJob = make(map[job]int64)
		failed    = make(map[int64]bool)
		out       []core.Check
	)

	for i := range suites {
		source := suites[i].source()
		latest[source] = max(latest[source], suites[i].DatabaseID)
	}

	for i := range checks {
		c := &checks[i]
		id, source := c.CheckSuite.DatabaseID, c.CheckSuite.source()
		latest[source] = max(latest[source], id)
		failed[id] = failed[id] || c.state() == core.CheckFailed || c.state() == core.CheckNeedsUser

		if c.Conclusion != "SKIPPED" {
			j := job{name: c.Name, source: source}
			latestJob[j] = max(latestJob[j], id)
		}
	}

	for i := range checks {
		c := &checks[i]
		id, source := c.CheckSuite.DatabaseID, c.CheckSuite.source()

		switch {
		case c.Context != "":
			out = append(out, core.Check{Name: c.Context, State: c.state(), Required: c.IsRequired})
		case id < latest[source] && c.Conclusion == "CANCELLED", id < latestJob[job{name: c.Name, source: source}]:
		default:
			out = append(out, core.Check{Name: c.Name, State: c.state(), Required: c.IsRequired})
		}
	}

	for i := range suites {
		suite := &suites[i]
		workflow := &suite.WorkflowRun.Workflow

		switch {
		case workflow.Name == "" || suite.DatabaseID < latest[suite.source()]:
		case suite.Status != "COMPLETED":
			out = append(out, core.Check{Name: workflow.Name, State: core.CheckPending})
		case isBad(stateOf(suite.Conclusion)) && !failed[suite.DatabaseID]:
			out = append(out, core.Check{Name: workflow.Name, State: stateOf(suite.Conclusion)})
		}
	}

	return out
}

// isBad reports whether a check in the state did not pass and is not running, so that a suite which ended so without a job
// saying it must count.
func isBad(state core.CheckState) bool {
	return state == core.CheckFailed || state == core.CheckNeedsUser
}

// state returns how the check went.
func (c *gateCheck) state() core.CheckState {
	result := c.Conclusion

	switch {
	case c.Context != "":
		result = c.State
	case c.Status != "COMPLETED":
		return core.CheckPending
	}

	return stateOf(result)
}

// stateOf returns what a conclusion, or the state of a commit status, means. ACTION_REQUIRED and CANCELLED wait for a
// person; TIMED_OUT, STARTUP_FAILURE and any one that muster does not know are failures.
func stateOf(result string) core.CheckState {
	switch result {
	case "SUCCESS", "NEUTRAL", "SKIPPED":
		return core.CheckPassed
	case "PENDING", "EXPECTED":
		return core.CheckPending
	case "ACTION_REQUIRED", "CANCELLED":
		return core.CheckNeedsUser
	default:
		return core.CheckFailed
	}
}
