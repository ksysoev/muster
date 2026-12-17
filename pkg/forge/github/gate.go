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
      url state isDraft mergeable mergeStateStatus reviewDecision updatedAt headRefOid baseRefName isInMergeQueue
      autoMergeRequest { enabledAt }
      baseRef { target { ... on Commit { statusCheckRollup { state } } } }
      latestOpinionatedReviews(first: 100) { nodes { author { login } state submittedAt } }
      commits(last: 1) { nodes { commit { oid committedDate statusCheckRollup { contexts(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes {
          ... on CheckRun {
            name status conclusion startedAt isRequired(pullRequestNumber: $number)
            checkSuite { workflowRun { event workflow { name } } }
          }
          ... on StatusContext { context state isRequired(pullRequestNumber: $number) }
        }
      } } } } }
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
	Commits struct {
		Nodes []struct {
			Commit gateCommit `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
	IsDraft        bool `json:"isDraft"`
	IsInMergeQueue bool `json:"isInMergeQueue"`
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
	OID string `json:"oid"`
}

// gateCheck is a check run, which has a name, or a commit status, which has a context.
type gateCheck struct {
	StartedAt  time.Time `json:"startedAt"`
	CheckSuite struct {
		WorkflowRun struct {
			Event    string `json:"event"`
			Workflow struct {
				Name string `json:"name"`
			} `json:"workflow"`
		} `json:"workflowRun"`
	} `json:"checkSuite"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Context    string `json:"context"`
	State      string `json:"state"`
	IsRequired bool   `json:"isRequired"`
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
		Base:           pr.BaseRefName, Head: pr.HeadRefOid, UpdatedAt: pr.UpdatedAt,
		BaseHasChecks: pr.BaseRef != nil && pr.BaseRef.Target.StatusCheckRollup != nil,
		Queued:        pr.IsInMergeQueue || pr.AutoMergeRequest != nil,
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

	facts.HeadAt, facts.Checks = commit.CommittedDate, latestRuns(checks)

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

// latestRuns returns the checks without the runs that a later one took the place of, such as one that was canceled
// because of a push or started again.
func latestRuns(checks []gateCheck) []core.Check {
	type key struct{ name, workflow, event string }

	type run struct {
		startedAt time.Time
		index     int
	}

	var out []core.Check

	latest := make(map[key]run)

	for i := range checks {
		c := &checks[i]
		check := core.Check{Name: c.Name, State: c.state(), Required: c.IsRequired}

		if c.Context != "" {
			check.Name = c.Context
			out = append(out, check)

			continue
		}

		k := key{name: c.Name, workflow: c.CheckSuite.WorkflowRun.Workflow.Name, event: c.CheckSuite.WorkflowRun.Event}

		before, ok := latest[k]

		switch {
		case !ok || c.StartedAt.Equal(before.startedAt):
			// Of two that started at the same time both count.
			latest[k] = run{startedAt: c.StartedAt, index: len(out)}
			out = append(out, check)
		case c.StartedAt.IsZero() || (!before.startedAt.IsZero() && c.StartedAt.After(before.startedAt)):
			// One that has not started yet is the latest.
			latest[k] = run{startedAt: c.StartedAt, index: before.index}
			out[before.index] = check
		}
	}

	return out
}

// state returns how the check went. A conclusion that muster does not know is a failure.
func (c *gateCheck) state() core.CheckState {
	result := c.Conclusion

	switch {
	case c.Context != "":
		result = c.State
	case c.Status != "COMPLETED":
		return core.CheckPending
	}

	switch result {
	case "SUCCESS", "NEUTRAL", "SKIPPED":
		return core.CheckPassed
	case "PENDING", "EXPECTED":
		return core.CheckPending
	default:
		return core.CheckFailed
	}
}
