// Package github implements core.Forge on top of the GitHub CLI, gh. It reports facts only: what they mean for a run
// is decided in core.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// Errors wrapped by the errors Forge returns.
var (
	// ErrNotPullRequest means a URL does not name a pull request on GitHub.
	ErrNotPullRequest = fmt.Errorf("%w: not the URL of a GitHub pull request", core.ErrNoPullRequest)
	// ErrOtherRepository means a URL names a pull request of another repository.
	ErrOtherRepository = fmt.Errorf("%w: pull request of another repository", core.ErrNoPullRequest)
	// ErrBadResponse means gh answered with something muster cannot read.
	ErrBadResponse = errors.New("unexpected output of gh")
	// ErrUnexpectedState means gh reported a state muster does not know.
	ErrUnexpectedState = errors.New("unexpected pull request state")
)

// notFoundText is what gh says about a number that is no pull request of the repository.
const notFoundText = "Could not resolve to a PullRequest"

// viewTimeout limits a read of one pull request.
const viewTimeout = 30 * time.Second

// pullRequestPattern matches the URL of a pull request and captures its repository and number. What follows the number,
// such as "/files" or a full stop, is ignored, because a model wrote the URL.
var pullRequestPattern = regexp.MustCompile(`^https?://github\.com/([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)/pull/([0-9]+)(?:[^0-9A-Za-z].*)?$`)

var _ core.Forge = (*Forge)(nil)

// Runner runs gh.
type Runner interface {
	// Run runs gh with args and returns what it wrote to standard output. The error says what gh wrote to standard
	// error.
	Run(ctx context.Context, args ...string) ([]byte, error)
}

// Forge reads and merges pull requests on GitHub through gh. It implements core.Forge.
type Forge struct {
	gh Runner
}

// New returns a Forge that runs gh through gh.
func New(gh Runner) *Forge {
	return &Forge{gh: gh}
}

// PullRequestState returns whether the pull request at url is open, closed or merged. repo is looked up by name, so url
// may also use the name GitHub gives a repository that was renamed.
//
// It returns an error wrapping ErrNotPullRequest when url names no pull request, ErrOtherRepository when it names one
// outside repo, core.ErrNoPullRequest, like these two, when gh finds no such pull request, ErrBadResponse or ErrUnexpectedState when gh's answer makes no sense, and gh's error when the pull
// request cannot be read.
func (f *Forge) PullRequestState(ctx context.Context, repo, url string) (core.PullRequestState, error) {
	named, number, err := parsePullRequest(url)
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, viewTimeout)
	defer cancel()

	out, err := f.gh.Run(ctx, "pr", "view", number, "--repo", repo, "--json", "state,url")
	if err != nil {
		return "", readError(err)
	}

	var pr struct {
		State string `json:"state"`
		URL   string `json:"url"`
	}

	if err := json.Unmarshal(out, &pr); err != nil {
		return "", fmt.Errorf("%w: %w", ErrBadResponse, err)
	}

	if err := checkRepository(repo, named, pr.URL); err != nil {
		return "", err
	}

	return parseState(pr.State)
}

// parsePullRequest returns the repository and the number in the URL of a pull request.
func parsePullRequest(url string) (repo, number string, err error) {
	m := pullRequestPattern.FindStringSubmatch(url)
	if m == nil {
		return "", "", fmt.Errorf("%w: %q", ErrNotPullRequest, url)
	}

	return m[1], m[2], nil
}

// readError adds to err, gh's error when it read a pull request, what it means.
func readError(err error) error {
	if strings.Contains(err.Error(), notFoundText) {
		return fmt.Errorf("%w: %w", core.ErrNoPullRequest, err)
	}

	return fmt.Errorf("failed to read the pull request: %w", err)
}

// checkRepository returns an error unless named, the repository in the URL a worker reported, is repo or the one in
// found, the URL of the pull request of repo with the same number.
func checkRepository(repo, named, found string) error {
	if strings.EqualFold(named, repo) {
		return nil
	}

	if m := pullRequestPattern.FindStringSubmatch(found); len(m) == 0 || !strings.EqualFold(named, m[1]) {
		return fmt.Errorf("%w: it is in %s and not in %s", ErrOtherRepository, named, repo)
	}

	return nil
}

// parseState returns the state that GitHub calls s.
func parseState(s string) (core.PullRequestState, error) {
	switch s {
	case "OPEN":
		return core.PullRequestOpen, nil
	case "CLOSED":
		return core.PullRequestClosed, nil
	case "MERGED":
		return core.PullRequestMerged, nil
	default:
		return "", fmt.Errorf("%w %q", ErrUnexpectedState, s)
	}
}
