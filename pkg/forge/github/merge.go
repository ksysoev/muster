package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// Errors wrapped by the errors MergePullRequest and DeleteBranch return.
var (
	// ErrNotMergeable means a pull request was closed, so that it cannot be merged.
	ErrNotMergeable = errors.New("the pull request is closed")
	// ErrNoMethod means a repository allows no way to merge that muster knows.
	ErrNoMethod = errors.New("the repository allows neither squash nor merge commits nor rebase")
	// ErrNotMerged means the branch of a pull request that is not merged was to be deleted.
	ErrNotMerged = errors.New("the pull request is not merged")
	// ErrFork means a branch is in a fork and not in the repository.
	ErrFork = errors.New("the branch is in a fork")
	// ErrBranchInUse means other open pull requests merge a branch or are merged into it. Without it GitHub would close
	// them.
	ErrBranchInUse = errors.New("other pull requests use the branch")
	// ErrBranchMoved means a branch has other commits than the merged pull request.
	ErrBranchMoved = errors.New("the branch changed after the merge")
)

const (
	// mergeTimeout limits a merge with the looks before and after it.
	mergeTimeout = 3 * time.Minute
	// branchTimeout limits the deletion of a branch.
	branchTimeout = time.Minute
)

// MergePullRequest merges a pull request at the commit cmd.Head, which GitHub checks. It squashes when the repository
// allows that, else makes a merge commit, else rebases. A repository with a merge queue decides itself and takes the
// request only; the result is core.MergeQueued then.
//
// A pull request that is merged already is core.MergeDone without a method. When gh fails, the pull request is looked at
// once more, as it may have been merged nevertheless.
func (f *Forge) MergePullRequest(ctx context.Context, cmd core.MergePullRequest) (core.MergeFinished, error) {
	_, number, err := parsePullRequest(cmd.URL)
	if err != nil {
		return core.MergeFinished{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, mergeTimeout)
	defer cancel()

	state, err := f.PullRequestState(ctx, cmd.Repo, cmd.URL)

	switch {
	case err != nil:
		return core.MergeFinished{}, err
	case state == core.PullRequestMerged:
		return core.MergeFinished{State: core.MergeDone}, nil
	case state != core.PullRequestOpen:
		return core.MergeFinished{}, ErrNotMergeable
	}

	method, err := f.mergeMethod(ctx, cmd.Repo)
	if err != nil {
		return core.MergeFinished{}, err
	}

	_, mergeErr := f.gh.Run(ctx, "pr", "merge", number, "--repo", cmd.Repo, "--"+method, "--match-head-commit", cmd.Head)

	state, err = f.PullRequestState(ctx, cmd.Repo, cmd.URL)

	switch {
	case err == nil && state == core.PullRequestMerged:
		return core.MergeFinished{State: core.MergeDone, Method: method}, nil
	case mergeErr != nil:
		return core.MergeFinished{}, fmt.Errorf("failed to merge the pull request: %w", mergeErr)
	default:
		return core.MergeFinished{State: core.MergeQueued, Method: method}, nil
	}
}

// mergeMethod returns the best way to merge that repo allows, named like the flag of gh pr merge.
func (f *Forge) mergeMethod(ctx context.Context, repo string) (string, error) {
	out, err := f.gh.Run(ctx, "repo", "view", repo, "--json", "squashMergeAllowed,mergeCommitAllowed,rebaseMergeAllowed")
	if err != nil {
		return "", fmt.Errorf("failed to read the repository's merge methods: %w", err)
	}

	var allowed struct {
		Squash bool `json:"squashMergeAllowed"`
		Merge  bool `json:"mergeCommitAllowed"`
		Rebase bool `json:"rebaseMergeAllowed"`
	}

	if err := json.Unmarshal(out, &allowed); err != nil {
		return "", fmt.Errorf("%w: %w", ErrBadResponse, err)
	}

	switch {
	case allowed.Squash:
		return "squash", nil
	case allowed.Merge:
		return "merge", nil
	case allowed.Rebase:
		return "rebase", nil
	default:
		return "", ErrNoMethod
	}
}

// DeleteBranch deletes the branch of a merged pull request on GitHub, never a local one. A branch that is gone already,
// such as in a repository that deletes merged branches itself, is fine.
//
// It returns an error wrapping ErrNotMerged, ErrFork, ErrBranchMoved or ErrBranchInUse when the branch must stay.
func (f *Forge) DeleteBranch(ctx context.Context, cmd core.DeleteBranch) error {
	_, number, err := parsePullRequest(cmd.URL)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, branchTimeout)
	defer cancel()

	out, err := f.gh.Run(ctx, "pr", "view", number, "--repo", cmd.Repo, "--json", "state,headRefName,headRefOid,isCrossRepository")
	if err != nil {
		return readError(err)
	}

	var pr struct {
		State  string `json:"state"`
		Branch string `json:"headRefName"`
		Head   string `json:"headRefOid"`
		Fork   bool   `json:"isCrossRepository"`
	}

	switch err := json.Unmarshal(out, &pr); {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrBadResponse, err)
	case pr.Branch == "" || pr.Head == "":
		return fmt.Errorf("%w: no branch", ErrBadResponse)
	case pr.State != "MERGED":
		return ErrNotMerged
	case pr.Fork:
		return fmt.Errorf("%w: %s", ErrFork, pr.Branch)
	}

	path := branchPath(pr.Branch)

	head, err := f.gh.Run(ctx, "api", "repos/"+cmd.Repo+"/git/ref/"+path, "--jq", ".object.sha")

	switch {
	case isGone(err):
		return nil
	case err != nil:
		return fmt.Errorf("failed to read branch %s: %w", pr.Branch, err)
	case strings.TrimSpace(string(head)) != pr.Head:
		return fmt.Errorf("%w: %s", ErrBranchMoved, pr.Branch)
	}

	if err := f.checkUnused(ctx, cmd.Repo, pr.Branch); err != nil {
		return err
	}

	if _, err := f.gh.Run(ctx, "api", "--method", "DELETE", "repos/"+cmd.Repo+"/git/refs/"+path); err != nil && !isGone(err) {
		return fmt.Errorf("failed to delete branch %s: %w", pr.Branch, err)
	}

	return nil
}

// checkUnused returns an error wrapping ErrBranchInUse when open pull requests of repo have branch as their base or head.
func (f *Forge) checkUnused(ctx context.Context, repo, branch string) error {
	const head = "--head"

	var refs []string

	for _, end := range []string{"--base", head} {
		out, err := f.gh.Run(ctx, "pr", "list", "--repo", repo, "--state", "open", end, branch, "--json", "number,isCrossRepository")
		if err != nil {
			return fmt.Errorf("failed to read the pull requests that use branch %s: %w", branch, err)
		}

		var prs []struct {
			Number int  `json:"number"`
			Fork   bool `json:"isCrossRepository"`
		}

		if err := json.Unmarshal(out, &prs); err != nil {
			return fmt.Errorf("%w: %w", ErrBadResponse, err)
		}

		for _, pr := range prs {
			// The head of one from a fork is another branch of the same name.
			if end != head || !pr.Fork {
				refs = append(refs, "#"+strconv.Itoa(pr.Number))
			}
		}
	}

	if len(refs) == 0 {
		return nil
	}

	return fmt.Errorf("%w %s: %s", ErrBranchInUse, branch, strings.Join(refs, ", "))
}

// branchPath returns branch as a reference in the path of a URL.
func branchPath(branch string) string {
	parts := strings.Split(branch, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}

	return "heads/" + strings.Join(parts, "/")
}

// isGone reports whether err is GitHub saying that there is no such reference.
func isGone(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "HTTP 404") || strings.Contains(err.Error(), "Reference does not exist"))
}
