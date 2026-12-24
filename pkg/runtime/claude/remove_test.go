package claude

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestRuntime_RemoveWorker(t *testing.T) {
	const (
		here = `[{"id":"aaaa0001","kind":"background","state":"done"},{"id":"bbbb0001","state":"working"}]`
		gone = `[{"id":"bbbb0001","state":"working"}]`
	)

	removed := &Output{Stdout: []byte("removed aaaa0001\n")}

	unknown := newCommandError([]string{"rm", "aaaa0001"}, 1, &Output{Stderr: []byte("No session matching 'aaaa0001'")})

	tests := []struct {
		rm       *Output // what claude rm writes, nil when it must not be called
		rmErr    error
		wantErr  error
		name     string
		wantText string
		lists    []string // the session lists, in order
		worktree bool     // left behind
		job      bool     // the job directory is there
	}{
		{name: "removed", lists: []string{here, gone}, rm: removed},
		{name: "listed a little longer", lists: []string{here, here, gone}, rm: removed},
		{name: "gone before", lists: []string{gone}},
		{name: "missing for a moment", lists: []string{gone, gone}, rm: removed, job: true},
		{
			name: "refused", lists: []string{here}, rm: &Output{}, worktree: true,
			rmErr:    newCommandError([]string{"rm", "aaaa0001"}, 1, &Output{Stderr: []byte("unpushed commits")}),
			wantText: "failed to remove session aaaa0001: claude rm aaaa0001 failed (exit 1): unpushed commits",
		},
		{
			name: "still listed", lists: []string{here, here, here}, rm: removed, worktree: true, wantErr: ErrStillListed,
			wantText: "(removed aaaa0001)",
		},
		{
			name: "worktree kept", lists: []string{here, gone}, rm: &Output{Stdout: []byte("worktree kept")}, worktree: true,
			wantErr: ErrWorktreeLeft, wantText: "issue-7 (worktree kept)",
		},
		{name: "worktree left from before", lists: []string{gone}, worktree: true, wantErr: ErrWorktreeLeft},
		{name: "no list", lists: []string{"oops"}, worktree: true, wantErr: ErrAgentList},
		{name: "no list to check with", lists: []string{here, "oops", "oops"}, rm: removed, wantErr: ErrAgentList},
		{name: "no list for a moment", lists: []string{here, "oops", gone}, rm: removed},
		{name: "job directory left behind", lists: []string{gone}, rm: &Output{}, rmErr: unknown, job: true},
		{
			name: "job directory and worktree left behind", lists: []string{gone}, rm: &Output{}, rmErr: unknown, job: true,
			worktree: true, wantErr: ErrWorktreeLeft,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)

			for _, list := range tt.lists {
				runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(list)}, nil).Once()
			}

			if tt.rm != nil {
				runner.EXPECT().Run(mock.Anything, r.dir, []string{"rm", "aaaa0001"}).Return(*tt.rm, tt.rmErr).Once()
			}

			if tt.job {
				require.NoError(t, os.MkdirAll(r.jobDir("aaaa0001"), 0o750))
			}

			if tt.worktree {
				require.NoError(t, os.MkdirAll(filepath.Join(r.dir, ".claude", "worktrees", "issue-7"), 0o750))
			}

			err := r.RemoveWorker(t.Context(), core.RemoveWorker{Issue: 7, ID: "aaaa0001", Worktree: "issue-7"})

			if tt.wantErr == nil && (tt.rmErr == nil || errors.Is(tt.rmErr, unknown)) {
				require.NoError(t, err)

				return
			}

			require.Error(t, err)
			require.ErrorContains(t, err, tt.wantText)
			require.ErrorIs(t, err, cmp.Or(tt.wantErr, tt.rmErr))
		})
	}
}
