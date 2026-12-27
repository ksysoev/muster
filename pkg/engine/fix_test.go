package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/store"
)

// fixer is a merger whose workers can be sent their pull requests back. A worker that is sent one works on, also when
// sending failed, as if the user pasted the message, and reports its pull request again.
type fixer struct {
	*merger
	sendErr     error
	onPrepare   func()  // called by PrepareFix, if set
	prepareErrs []error // what the calls of PrepareFix return, one each; nil past the end
	prepared    []core.PrepareFix
	sent        []core.DeliverFix
	// context is what ReadFixContext returns, and read the kinds it was asked for.
	context core.FixContext
	read    []core.VerdictKind
}

func (f *fixer) ReadFixContext(_ context.Context, _, _ string, kind core.VerdictKind) core.FixContext {
	f.read = append(f.read, kind)

	return f.context
}

//nolint:gocritic // hugeParam: the signature is core.Runtime's
func (f *fixer) PrepareFix(_ context.Context, cmd core.PrepareFix) (string, error) {
	f.prepared = append(f.prepared, cmd)

	if f.onPrepare != nil {
		f.onPrepare()
	}

	if n := len(f.prepared); n <= len(f.prepareErrs) && f.prepareErrs[n-1] != nil {
		return "", f.prepareErrs[n-1]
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

	busy := fmt.Errorf("%w: the worker is busy", core.ErrNotSent)

	tests := []struct {
		sendErr     error
		gate        func(look int, o *core.GateObserved) error
		name        string
		want        []string
		files       []string
		prepareErrs []error
		sent        int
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
			name: "not prepared", gate: redUntil(2), prepareErrs: []error{fmt.Errorf("%w: no job directory", core.ErrNotSent)},
			files: []string{"merge-fix-1.md result.1.md"},
			want: append([]string{
				"#1 started", "#1 red a", "#1 fix failed: nothing was sent to the worker: no job directory", "#1 fix_undelivered",
				"#1 pass head-1",
			}, merged...),
		},
		{
			name: "gone: given up", gate: redUntil(1000), files: []string{"merge-fix-1.md result.1.md"},
			prepareErrs: []error{fmt.Errorf("%w: %w: not listed", core.ErrNotSent, core.ErrWorkerGone)},
			want: []string{
				"#1 started", "#1 red a", "#1 fix failed: nothing was sent to the worker: the worker's session is gone: not listed",
				"#1 gave up ended", "#1 gave_up",
			},
		},
		{
			name: "busy: prepared again after a while", gate: redUntil(1000), prepareErrs: []error{busy}, sent: 2,
			files: []string{"merge-fix-1.md result.1.md", "merge-fix-1.md result.1.md", "merge-fix-2.md result.2.md"},
			want: []string{
				"#1 started", "#1 red a", "#1 fix failed: nothing was sent to the worker: the worker is busy", "#1 fix_undelivered",
				"#1 red a", "#1 fix red 1/2", "#1 fix_delivered", "#1 red a", "#1 fix red 2/2", "#1 fix_delivered", "#1 red a",
				"#1 gave up red", "#1 gave_up",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fixer{merger: newMerger(map[int][]int{1: nil}), prepareErrs: tt.prepareErrs, sendErr: tt.sendErr}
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
				assert.Equal(t, "id-1", p.ID)
				assert.Equal(t, "issue-1", p.Worktree)
				assert.Contains(t, p.Details, "# ")
				assert.Contains(t, p.Details, "PR https://x/1")
			}

			assert.Equal(t, tt.files, files)
		})
	}
}

// The logs that are read go into the details file only, and a read that failed does not keep the fix from being sent.
func TestEngine_Run_FixDetailsRead(t *testing.T) {
	tests := []struct {
		name    string
		want    string
		context core.FixContext
	}{
		{
			name:    "logs",
			context: core.FixContext{Jobs: []core.FailedJob{{Name: "lint", Log: "boom"}}},
			want:    "## Failed job: lint\n\nLast lines of the failed log:\n\n```\nboom\n```\n",
		},
		{name: "read failed", context: core.FixContext{JobsErr: "rate limit"}, want: "could not be read: rate limit"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fixer{merger: newMerger(map[int][]int{1: nil}), context: tt.context}
			f.gate[1] = redUntil(2)

			s := store.NewMemory(f)

			require.NoError(t, f.work(t.Context(), s))
			require.Len(t, f.sent, 1)
			require.Len(t, f.prepared, 1)
			assert.Equal(t, []core.VerdictKind{core.VerdictRed}, f.read)
			assert.Contains(t, f.prepared[0].Details, "Failed checks: a")
			assert.Contains(t, f.prepared[0].Details, tt.want)

			// Nothing of it is in the event log.
			events, err := s.ReadFrom(t.Context(), 0)
			require.NoError(t, err)

			for i := range events {
				assert.NotContains(t, string(events[i].Payload), "boom")
				assert.NotContains(t, string(events[i].Payload), "rate limit")
			}
		})
	}
}

// A run that ends while it waits for the worker's turn to end records nothing about the fix: the next run asks again.
func TestEngine_Run_FixCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	f := &fixer{merger: newMerger(map[int][]int{1: nil}), prepareErrs: []error{context.Canceled}, onPrepare: cancel}
	f.gate[1] = redUntil(1000)

	s := store.NewMemory(f)

	_ = f.work(ctx, s)

	require.Len(t, f.prepared, 1)
	assert.Empty(t, f.sent)

	for _, line := range withoutTimes(mergeStory(t, s)) {
		assert.NotContains(t, line, "fix")
	}
}

// A run resumed after muster gave up on a pull request keeps the CI the gate saw and does not look at the pull
// request again: no read, merge or fix call is made for it.
func TestEngine_Run_GivenUpResumed(t *testing.T) {
	events, err := store.Load(filepath.Join("..", "core", "testdata", "replay", "fix-gave-up-resumed.jsonl"))
	require.NoError(t, err)

	s := store.NewMemory(fixedClock{})

	for _, e := range events {
		if e.Type == core.EventRunFinished {
			continue
		}

		_, err := s.Append(t.Context(), e.Type, e.Payload)
		require.NoError(t, err)
	}

	f := newFixture(t, s)
	f.backlog()

	cfg := testConfig()
	cfg.NoMerge = false

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	engine := New(Config{
		Store: f.store, Tracker: f.tracker, Forge: f.forge, Runtime: f.runtime, PollInterval: time.Millisecond,
		PullRequestInterval: time.Nanosecond, Clock: &tickingClock{}, Hints: claude.Hints{}, inline: true,
	})
	require.NoError(t, engine.Run(ctx, cfg))

	w := f.replayed(t).Workers[7]
	assert.Equal(t, core.VerdictRed, w.Fix.GaveUp)
	assert.Equal(t, core.VerdictRed, w.Gate.Kind)
	assert.Equal(t, "green", w.Result.CI)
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
