package kiro

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// noRuns is a Runner that fails the test when a program is run.
type noRuns struct {
	t *testing.T
}

func (n noRuns) Run(_ context.Context, _, name string, args []string) (Output, error) {
	n.t.Errorf("%s %v is run", name, args)

	return Output{}, nil
}

func (n noRuns) Start(_ string, args, _ []string, _, _ *os.File) (int, error) {
	n.t.Errorf("kiro-cli %v is started", args)

	return 0, nil
}

// files returns every path below dir with its mode, size and time, so that two calls tell whether something changed.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()

	got := make(map[string]string)

	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		got[path] = info.Mode().String() + " " + strconv.FormatInt(info.Size(), 10) + " " + info.ModTime().Format(time.RFC3339Nano)

		return nil
	}))

	return got
}

// A worktree name that is not one element of a path is refused before anything is run, made, copied or removed, also
// when a worker of that session is there.
func TestRuntime_InvalidName(t *testing.T) {
	calls := []struct {
		call func(ctx context.Context, r *Runtime, id, worktree string) error
		name string
	}{
		{name: "StartWorker", call: func(ctx context.Context, r *Runtime, _, worktree string) error {
			cmd := startCmd()
			cmd.Worktree = worktree

			_, err := r.StartWorker(ctx, cmd)

			return err
		}},
		{name: "KeepNotes", call: func(ctx context.Context, r *Runtime, id, worktree string) error {
			_, err := r.KeepNotes(ctx, core.KeepNotes{Issue: 7, ID: id, Worktree: worktree, RequestedAt: time.Now().Add(-time.Minute)})

			return err
		}},
		{name: "RemoveWorker", call: func(ctx context.Context, r *Runtime, id, worktree string) error {
			return r.RemoveWorker(ctx, core.RemoveWorker{Issue: 7, ID: id, Worktree: worktree})
		}},
	}

	names := []struct {
		name     string
		worktree string
	}{
		{name: "empty", worktree: ""},
		{name: "two elements", worktree: "a/b"},
		{name: "outside", worktree: "../x"},
		{name: "absolute", worktree: "/abs"},
		{name: "the directory itself", worktree: "."},
		{name: "the parent directory", worktree: ".."},
	}

	tr := newTestRepo(t)
	ref := tr.start(t, "done", "0")
	tr.awaitExit(t)
	writeFile(t, "x", tr.r.JobNotes("issue-7", 7), "log.md")

	runner := tr.r.runner
	base := filepath.Dir(tr.dir)

	for _, c := range calls {
		for _, tt := range names {
			t.Run(c.name+"/"+tt.name, func(t *testing.T) {
				tr.r.runner = noRuns{t: t}

				defer func() { tr.r.runner = runner }()

				before := files(t, base)

				err := c.call(t.Context(), tr.r, ref.ID, tt.worktree)

				require.ErrorIs(t, err, ErrInvalidName)
				require.ErrorContains(t, err, strconv.Quote(tt.worktree))
				assert.Equal(t, before, files(t, base), "nothing is touched")
			})
		}
	}
}
