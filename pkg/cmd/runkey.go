package cmd

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// runKey identifies a run. store.RunDir turns it into the directory of the run's event log, so every command that
// opens a run must get its key from resolveRunKey: the same repository and milestone then give the same directory,
// however the user names them.
type runKey struct {
	// Repo is "owner/repo".
	Repo string
	// Milestone is the milestone's title, never its number, or empty for no milestone filter.
	Milestone string
}

// milestoneTitler finds the title of a milestone.
type milestoneTitler interface {
	// MilestoneTitle returns the title of milestone in repo ("owner/repo"), where milestone is an exact title or else
	// a number. It returns an error when repo has no such milestone.
	MilestoneTitle(ctx context.Context, repo, milestone string) (string, error)
}

// resolveRunKey returns the key of the run of the repository named by args (see resolveRepo) limited to milestone, a
// title or number, or empty for no milestone filter.
//
// titler is asked only when milestone is a number. Any other text can only be a title, so it is used as it is, and
// whether the milestone exists is left to the read of the backlog. When the lookup of a number fails, the key returned
// with the error has the milestone as given, which is the right key if the number is in fact the milestone's title.
func resolveRunKey(ctx context.Context, titler milestoneTitler, args []string, milestone string) (runKey, error) {
	repo, err := resolveRepo(ctx, args)
	if err != nil {
		return runKey{}, err
	}

	milestone = strings.TrimSpace(milestone)

	if _, err := strconv.Atoi(milestone); err == nil {
		title, err := titler.MilestoneTitle(ctx, repo, milestone)
		if err != nil {
			return runKey{Repo: repo, Milestone: milestone}, fmt.Errorf("failed to find the milestone: %w", err)
		}

		milestone = title
	}

	return runKey{Repo: repo, Milestone: milestone}, nil
}
