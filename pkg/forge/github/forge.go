// Package github implements core.Forge on top of the GitHub CLI, gh. It reports facts only: what they mean for a run
// is decided in core.
package github

import (
	"context"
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
	ErrNotPullRequest = errors.New("not the URL of a GitHub pull request")
	// ErrUnexpectedState means gh reported a state muster does not know.
	ErrUnexpectedState = errors.New("unexpected pull request state")
)

// viewTimeout limits a read of one pull request.
const viewTimeout = 30 * time.Second

// pullRequestPattern matches the URL of a pull request and captures the part that names it. What follows the number,
// such as "/files" or a full stop, is ignored, because a model wrote the URL.
var pullRequestPattern = regexp.MustCompile(`^(https?://github\.com/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+/pull/[0-9]+)(?:[^0-9A-Za-z].*)?$`)

var _ core.Forge = (*Forge)(nil)

// Runner runs gh.
type Runner interface {
	// Run runs gh with args and returns what it wrote to standard output. The error says what gh wrote to standard
	// error.
	Run(ctx context.Context, args ...string) ([]byte, error)
}

// Forge reads pull requests on GitHub through gh. It implements core.Forge.
type Forge struct {
	gh Runner
}

// New returns a Forge that runs gh through gh.
func New(gh Runner) *Forge {
	return &Forge{gh: gh}
}

// PullRequestState returns whether the pull request at url is open, closed or merged. It returns an error wrapping
// ErrNotPullRequest when url names none, ErrUnexpectedState when gh answers with something else, and gh's error when
// the pull request does not exist or cannot be read.
func (f *Forge) PullRequestState(ctx context.Context, url string) (core.PullRequestState, error) {
	m := pullRequestPattern.FindStringSubmatch(url)
	if m == nil {
		return "", fmt.Errorf("%w: %q", ErrNotPullRequest, url)
	}

	ctx, cancel := context.WithTimeout(ctx, viewTimeout)
	defer cancel()

	out, err := f.gh.Run(ctx, "pr", "view", m[1], "--json", "state", "--jq", ".state")
	if err != nil {
		return "", fmt.Errorf("failed to read the pull request: %w", err)
	}

	switch state := strings.TrimSpace(string(out)); state {
	case "OPEN":
		return core.PullRequestOpen, nil
	case "CLOSED":
		return core.PullRequestClosed, nil
	case "MERGED":
		return core.PullRequestMerged, nil
	default:
		return "", fmt.Errorf("%w %q", ErrUnexpectedState, state)
	}
}
