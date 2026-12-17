package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// fixer is a merger whose workers can be sent their pull requests back. A worker that is sent one works on, also when
// sending failed, as if the user pasted the message, and reports its pull request again.
type fixer struct {
	*merger
	prepareErr error
	sendErr    error
	prepared   []core.PrepareFix
	sent       []core.DeliverFix
}

func (f *fixer) PrepareFix(_ context.Context, cmd core.PrepareFix) (string, error) {
	f.prepared = append(f.prepared, cmd)

	if f.prepareErr != nil {
		return "", f.prepareErr
	}

	return "/notes/" + cmd.File, nil
}

func (f *fixer) SendFix(_ context.Context, cmd core.DeliverFix) error {
	f.sent = append(f.sent, cmd)
	f.world.looks[cmd.Issue] = 0

	return f.sendErr
}

// work runs a new engine that merges and sends pull requests back.
func (f *fixer) work(ctx context.Context, s core.Store) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cfg := testConfig()
	cfg.NoMerge, cfg.Parallel = false, 2

	engine := f.config(s)
	engine.Tracker, engine.Forge, engine.Clock, engine.Runtime = f, f, f, f

	return New(engine).Run(ctx, cfg)
}

// redUntil makes the checks of the pull request of issue 1 fail at the looks before last.
func redUntil(last int) func(look int, o *core.GateObserved) error {
	return func(look int, o *core.GateObserved) error {
		if look < last {
			o.Checks = []core.Check{{Name: "a", State: core.CheckFailed}}
		}

		return nil
	}
}

func TestEngine_Run_Fixes(t *testing.T) {
	merged := []string{"#1 merging", "#1 merge merged", "#1 branch_deleted", "#1 worker_removed"}

	tests := []struct {
		prepareErr error
		sendErr    error
		gate       func(look int, o *core.GateObserved) error
		name       string
		want       []string
		files      []string
		sent       int
	}{
		{
			name: "fixed at the first attempt", gate: redUntil(2), sent: 1, files: []string{"merge-fix-1.md result.1.md"},
			want: append([]string{"#1 started", "#1 red a", "#1 fix red 1/2", "#1 fix_delivered", "#1 pass head-1"}, merged...),
		},
		{
			name: "given up after two fixes", gate: redUntil(10), sent: 2,
			files: []string{"merge-fix-1.md result.1.md", "merge-fix-2.md result.2.md"},
			want: []string{
				"#1 started", "#1 red a", "#1 fix red 1/2", "#1 fix_delivered", "#1 red a", "#1 fix red 2/2", "#1 fix_delivered",
				"#1 red a", "#1 gave up red", "#1 gave_up",
			},
		},
		{
			name: "behind, then fixed", sent: 1, files: []string{"merge-fix-behind-1.md result.behind-1.md"},
			gate: func(look int, o *core.GateObserved) error {
				if look == 1 {
					o.MergeStatus, o.Base = core.MergeStatusBehind, "main"
				}

				return nil
			},
			want: append([]string{"#1 started", "#1 behind main", "#1 fix behind 0/2", "#1 fix_delivered", "#1 pass head-1"}, merged...),
		},
		{
			name: "not delivered: pasted by the user", gate: redUntil(2), sent: 1, sendErr: errors.New("not woken"),
			files: []string{"merge-fix-1.md result.1.md"},
			want: append([]string{
				"#1 started", "#1 red a", "#1 fix red 1/2", "#1 fix failed: not woken", "#1 fix_undelivered", "#1 pass head-1",
			}, merged...),
		},
		{
			name: "not prepared", gate: redUntil(2), prepareErr: fmt.Errorf("%w: no job directory", core.ErrNotSent),
			files: []string{"merge-fix-1.md result.1.md"},
			want: append([]string{
				"#1 started", "#1 red a", "#1 fix failed: nothing was sent to the worker: no job directory", "#1 fix_undelivered",
				"#1 pass head-1",
			}, merged...),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fixer{merger: newMerger(map[int][]int{1: nil}), prepareErr: tt.prepareErr, sendErr: tt.sendErr}
			f.gate[1] = tt.gate

			s := store.NewMemory(f)

			require.NoError(t, f.work(t.Context(), s))
			assert.Equal(t, append(tt.want, "done"), withoutTimes(mergeStory(t, s)))
			require.Len(t, f.sent, tt.sent)

			_, _, state := replayStarts(t, s)
			w := state.Workers[1]

			for i, sent := range f.sent {
				assert.Equal(t, core.DeliverFix{Issue: 1, ID: "id-1", Worktree: "issue-1", Text: sent.Text}, sent)
				assert.Contains(t, sent.Text, "Details: /notes/merge-fix-")

				if i == len(f.sent)-1 {
					assert.Equal(t, w.Fix.Text, sent.Text)
				}
			}

			var files []string

			for _, p := range f.prepared {
				files = append(files, p.File+" "+p.Aside)
				assert.Contains(t, p.Details, "# Merge gate failed for PR https://x/1: ")
			}

			assert.Equal(t, tt.files, files)
		})
	}
}

// withoutTimes returns the lines of a story without their minutes.
func withoutTimes(story []string) []string {
	out := make([]string, 0, len(story))

	for _, line := range story {
		_, text, _ := strings.Cut(line, ": ")
		out = append(out, text)
	}

	return out
}
