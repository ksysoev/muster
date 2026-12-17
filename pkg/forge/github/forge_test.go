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

	tests := []struct {
		ghErr   error
		wantErr error
		name    string
		url     string
		out     string
		want    core.PullRequestState
	}{
		{name: "open", url: pr, out: "OPEN\n", want: core.PullRequestOpen},
		{name: "closed", url: pr, out: "CLOSED\n", want: core.PullRequestClosed},
		{name: "merged", url: pr, out: "MERGED\n", want: core.PullRequestMerged},
		{name: "a page of the pull request", url: pr + "/files", out: "OPEN", want: core.PullRequestOpen},
		{name: "with a full stop", url: pr + ".", out: "OPEN", want: core.PullRequestOpen},
		{name: "unknown state", url: pr, out: "", wantErr: ErrUnexpectedState},
		{name: "not found", url: pr, ghErr: broken, wantErr: broken},
		{name: "an issue", url: "https://github.com/o/r/issues/40", wantErr: ErrNotPullRequest},
		{name: "no number", url: "https://github.com/o/r/pull/", wantErr: ErrNotPullRequest},
		{name: "another host", url: "https://example.com/o/r/pull/40", wantErr: ErrNotPullRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := NewMockRunner(t)
			if !errors.Is(tt.wantErr, ErrNotPullRequest) {
				gh.EXPECT().Run(mock.Anything, []string{"pr", "view", pr, "--json", "state", "--jq", ".state"}).
					Return([]byte(tt.out), tt.ghErr).Once()
			}

			got, err := New(gh).PullRequestState(t.Context(), tt.url)

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.want, got)
		})
	}
}
