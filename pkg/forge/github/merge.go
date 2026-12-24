package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// Errors wrapped by the errors MergePullRequest and DeleteBranch return.
var (
	// ErrNotMergeable means a pull request was closed, so that it cannot be merged.
	ErrNotMergeable = errors.New("the pull request is closed")
	// ErrNoMethod means the repository settings and the base branch rules allow no way to merge that muster knows.
	ErrNoMethod = errors.New("no merge method is allowed by the repository settings and the base branch rules")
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
// and the rules of the base branch allow that, else makes a merge commit, else rebases. When GitHub refuses a method
// and the pull request is still open, the next allowed one is tried at once, at the same commit. A repository with a merge
// queue decides itself and takes the request only; the result is core.MergeQueued then.
//
// A pull request that is found merged after the request is core.MergeDone with the method, also when gh failed, as it
// may have been merged nevertheless. One that is merged already is core.MergeDone without a method. In every case the
// head is the one GitHub tells for the merged pull request, empty when it cannot be read, and never cmd.Head: neither
// answer of gh proves that this request merged it, as someone else may have, at another commit. When every method
// failed, the error lists each with its reason.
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
		return core.MergeFinished{State: core.MergeDone, Head: f.mergedHead(ctx, cmd.Repo, number)}, nil
	case state != core.PullRequestOpen:
		return core.MergeFinished{}, ErrNotMergeable
	}

	methods, unread, err := f.mergeMethods(ctx, cmd.Repo, number)
	if err != nil {
		return core.MergeFinished{}, err
	}

	var refused refusals

	for _, method := range methods {
		_, mergeErr := f.gh.Run(ctx, "pr", "merge", number, "--repo", cmd.Repo, "--"+method, "--match-head-commit", cmd.Head)

		state, err = f.PullRequestState(ctx, cmd.Repo, cmd.URL)

		switch {
		case err == nil && state == core.PullRequestMerged:
			return core.MergeFinished{State: core.MergeDone, Method: method, Head: f.mergedHead(ctx, cmd.Repo, number)}, nil
		case mergeErr == nil:
			return core.MergeFinished{State: core.MergeQueued, Method: method}, nil
		}

		refused = append(refused, fmt.Errorf("%s: %w", method, mergeErr))

		// Only a pull request that is open for sure can be tried with the next method. GitHub does not tell a refused
		// method from other failures in a way that is stable, so any failure moves on.
		if err != nil || state != core.PullRequestOpen {
			break
		}
	}

	if unread != nil {
		return core.MergeFinished{}, fmt.Errorf("failed to merge the pull request (%w; %w)", refused, unread)
	}

	return core.MergeFinished{}, fmt.Errorf("failed to merge the pull request: %w", refused)
}

// mergedHead returns the head commit of a merged pull request as GitHub tells it, or "" when it cannot be read: the
// merge is a fact without it, so the failure is not an error.
func (f *Forge) mergedHead(ctx context.Context, repo, number string) string {
	head, err := f.readHead(ctx, repo, number)
	if err != nil {
		return ""
	}

	return head
}

// refusals holds the errors of the methods that were tried, in order. It reads as one line.
type refusals []error

// Error lists each method with its error.
func (r refusals) Error() string {
	parts := make([]string, len(r))
	for i, err := range r {
		parts[i] = err.Error()
	}

	return strings.Join(parts, "; ")
}

// Unwrap returns the errors of all methods.
func (r refusals) Unwrap() []error { return r }

// mergeMethods returns the ways to merge that repo allows for the pull request, best first (squash, merge, rebase),
// named like the flags of gh pr merge. The rules that are active on the base branch of the pull request narrow what
// the repository allows: a pull request rule can list the methods it allows, and a rule for a linear history excludes
// merge commits. Classic branch protection is not read, as that takes admin rights, so GitHub may refuse the first
// method; the caller then tries the next one. When the rules cannot be read, the settings of the repository decide
// alone, and the second result tells why the rules are unreadable; it is nil otherwise.
func (f *Forge) mergeMethods(ctx context.Context, repo, number string) (methods []string, unread, err error) {
	out, err := f.gh.Run(ctx, "repo", "view", repo, "--json", "squashMergeAllowed,mergeCommitAllowed,rebaseMergeAllowed")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read the repository's merge methods: %w", err)
	}

	var allowed struct {
		Squash bool `json:"squashMergeAllowed"`
		Merge  bool `json:"mergeCommitAllowed"`
		Rebase bool `json:"rebaseMergeAllowed"`
	}

	if err := json.Unmarshal(out, &allowed); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrBadResponse, err)
	}

	byRules, unread := f.ruledMethods(ctx, repo, number)
	permitted := func(method string) bool { return byRules == nil || byRules[method] }

	if allowed.Squash && permitted("squash") {
		methods = append(methods, "squash")
	}

	if allowed.Merge && permitted("merge") {
		methods = append(methods, "merge")
	}

	if allowed.Rebase && permitted("rebase") {
		methods = append(methods, "rebase")
	}

	if len(methods) == 0 {
		return nil, nil, ErrNoMethod
	}

	return methods, unread, nil
}

// ruledMethods returns the methods that the rules on the base branch of a pull request allow, or nil when they do not
// restrict them or cannot be read. In the second case the error names the cause.
func (f *Forge) ruledMethods(ctx context.Context, repo, number string) (map[string]bool, error) {
	base, err := f.baseBranch(ctx, repo, number)
	if err != nil {
		return nil, fmt.Errorf("the rules of the base branch could not be read: %w", err)
	}

	rules, err := f.branchRules(ctx, repo, base)
	if err != nil {
		return nil, fmt.Errorf("the rules of base branch %s could not be read: %w", base, err)
	}

	return methodsAllowedBy(rules), nil
}

// baseBranch returns the name of the branch that a pull request is to be merged into.
func (f *Forge) baseBranch(ctx context.Context, repo, number string) (string, error) {
	out, err := f.gh.Run(ctx, "pr", "view", number, "--repo", repo, "--json", "baseRefName")
	if err != nil {
		return "", err
	}

	var pr struct {
		Base string `json:"baseRefName"`
	}

	if err := json.Unmarshal(out, &pr); err != nil {
		return "", fmt.Errorf("%w: %w", ErrBadResponse, err)
	}

	if pr.Base == "" {
		return "", fmt.Errorf("%w: no base branch", ErrBadResponse)
	}

	return pr.Base, nil
}

// branchRule is a rule on a branch as GitHub returns it.
type branchRule struct {
	Type       string `json:"type"`
	Parameters struct {
		Methods []string `json:"allowed_merge_methods"`
	} `json:"parameters"`
}

// branchRules returns the rules on the branch base. Every page of them is read.
func (f *Forge) branchRules(ctx context.Context, repo, base string) ([]branchRule, error) {
	out, err := f.gh.Run(ctx, "api", "--paginate", "--slurp", "repos/"+repo+"/rules/branches/"+url.PathEscape(base))
	if err != nil {
		return nil, err
	}

	var pages [][]branchRule

	if err := json.Unmarshal(out, &pages); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadResponse, err)
	}

	return slices.Concat(pages...), nil
}

// methodsAllowedBy returns the merge methods that every one of rules allows, or nil when none restricts them.
func methodsAllowedBy(rules []branchRule) map[string]bool {
	var methods map[string]bool

	restrict := func(allowed map[string]bool) {
		if methods == nil {
			methods = allowed

			return
		}

		for m := range methods {
			if !allowed[m] {
				delete(methods, m)
			}
		}
	}

	for _, rule := range rules {
		switch {
		case rule.Type == "required_linear_history":
			restrict(map[string]bool{"squash": true, "rebase": true})
		case rule.Type == "pull_request" && len(rule.Parameters.Methods) > 0:
			allowed := map[string]bool{}
			for _, m := range rule.Parameters.Methods {
				allowed[m] = true
			}

			restrict(allowed)
		}
	}

	return methods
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
