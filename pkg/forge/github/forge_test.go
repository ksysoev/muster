package github

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestForge_PullRequestState(t *testing.T) {
	const pr = "https://github.com/o/r.x/pull/40"

	broken := errors.New("gh broke")
	limited := &core.RateLimitError{Err: broken}

	answer := func(state, repo string) string {
		return `{"state":"` + state + `","url":"https://github.com/` + repo + `/pull/40"}`
	}

	tests := []struct {
		ghErr   error
		wantErr error
		name    string
		url     string
		out     string
		want    core.PullRequestState
	}{
		{name: "open", url: pr, out: answer("OPEN", "o/r.x"), want: core.PullRequestOpen},
		{name: "closed", url: pr, out: answer("CLOSED", "o/r.x"), want: core.PullRequestClosed},
		{name: "merged", url: pr, out: answer("MERGED", "o/r.x"), want: core.PullRequestMerged},
		{name: "a page of the pull request", url: pr + "/files", out: answer("OPEN", "o/r.x"), want: core.PullRequestOpen},
		{name: "with a full stop", url: pr + ".", out: answer("OPEN", "o/r.x"), want: core.PullRequestOpen},
		{
			name: "in another case", url: "https://github.com/O/R.x/pull/40", out: answer("OPEN", "o/r.x"), want: core.PullRequestOpen,
		},
		{
			name: "repository renamed", url: "https://github.com/o/new/pull/40", out: answer("OPEN", "o/new"),
			want: core.PullRequestOpen,
		},
		{
			name: "another repository", url: "https://github.com/other/r/pull/40", out: answer("OPEN", "o/r.x"),
			wantErr: ErrOtherRepository,
		},
		{name: "unknown state", url: pr, out: answer("ODD", "o/r.x"), wantErr: ErrUnexpectedState},
		{name: "not JSON", url: pr, out: "", wantErr: ErrBadResponse},
		{name: "not read", url: pr, ghErr: broken, wantErr: broken},
		{name: "rate limited", url: pr, ghErr: limited, wantErr: limited},
		{
			name: "not found", url: pr, wantErr: core.ErrNoPullRequest,
			ghErr: errors.New("GraphQL: Could not resolve to a PullRequest with the number of 40. (repository.pullRequest)"),
		},
		{name: "an issue", url: "https://github.com/o/r/issues/40", wantErr: ErrNotPullRequest},
		{name: "no number", url: "https://github.com/o/r/pull/", wantErr: ErrNotPullRequest},
		{name: "another host", url: "https://example.com/o/r/pull/40", wantErr: ErrNotPullRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := NewMockRunner(t)
			if !errors.Is(tt.wantErr, ErrNotPullRequest) {
				gh.EXPECT().Run(mock.Anything, []string{"pr", "view", "40", "--repo", "o/r.x", "--json", "state,url"}).
					Return([]byte(tt.out), tt.ghErr).Once()
			}

			got, err := New(gh).PullRequestState(t.Context(), "o/r.x", tt.url)

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, errors.Is(err, core.ErrNoPullRequest), errors.Is(tt.wantErr, core.ErrNoPullRequest))
			assert.Equal(t, tt.want, got)
		})
	}
}
