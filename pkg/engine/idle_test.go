package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// watched is a world with a fake clock: each read of the backlog takes 5 minutes, and nothing else takes any time.
type watched struct {
	*world
	now    time.Time
	labels map[int]string
	// then is what happens right before a read of the backlog, by its number from 1.
	then map[int]func()
}

// newWatched returns a watched world with these open issues, whose workers report no pull request.
func newWatched(issues ...int) *watched {
	w := &watched{world: newWorld(nil), now: startTime, labels: make(map[int]string), then: make(map[int]func())}
	w.blockers = make(map[int][]int)

	for _, issue := range issues {
		w.opens(issue)
	}

	return w
}

// opens opens issue, whose worker will report no pull request.
func (w *watched) opens(issue int, blockers ...int) {
	w.blockers[issue] = blockers
	w.outcome[issue] = core.ResultStopped
}

func (w *watched) Now() time.Time { return w.now }

func (w *watched) ReadBacklog(ctx context.Context, repo, milestone string, number int) (core.BacklogRead, error) {
	w.now = w.now.Add(5 * time.Minute)

	if then := w.then[w.reads+1]; then != nil {
		then()
	}

	read, err := w.world.ReadBacklog(ctx, repo, milestone, number)

	for i := range read.Tasks {
		if label := w.labels[read.Tasks[i].Number]; label != "" {
			read.Tasks[i].Labels = []string{label}
		}
	}

	return read, err
}

// watch runs a new engine that waits for new work for idle minutes.
func (w *watched) watch(ctx context.Context, s core.Store, idle int) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cfg := testConfig()
	cfg.IdleExit = idle

	engine := w.config(s)
	engine.Tracker, engine.Clock = w, w

	return New(engine).Run(ctx, cfg)
}

// story returns what the log in s tells about changes of the backlog, the wait for new work, starts and ends, each with
// the minutes since startTime.
func story(t *testing.T, s core.Store) []string {
	t.Helper()

	events, err := s.ReadFrom(t.Context(), 0)
	require.NoError(t, err)

	out := make([]string, 0, len(events))

	for _, e := range events {
		var p struct {
			Until  time.Time `json:"until"`
			Kind   string    `json:"kind"`
			Status string    `json:"status"`
			Worker string    `json:"worker"`
			Reason string    `json:"reason"`
			Issue  int       `json:"issue"`
		}

		require.NoError(t, json.Unmarshal(e.Payload, &p))

		text := ""

		switch e.Type {
		case core.EventIssueChanged:
			text = fmt.Sprintf("%s #%d %s%s", p.Kind, p.Issue, p.Status, p.Worker)
		case core.EventIdleStarted:
			text = fmt.Sprintf("idle until %.0f", p.Until.Sub(startTime).Minutes())
		case core.EventIdleExpired:
			text = "expired"
		case core.EventWorkerStarted:
			text = fmt.Sprintf("started #%d", p.Issue)
		case core.EventWorkerFinished:
			text = fmt.Sprintf("finished #%d", p.Issue)
		case core.EventRunFinished:
			text = p.Reason
		default:
			continue
		}

		out = append(out, fmt.Sprintf("%.0f: %s", e.Time.Sub(startTime).Minutes(), text))
	}

	return out
}

func TestEngine_Run_BacklogChanges(t *testing.T) {
	tests := []struct {
		then func(w *watched)
		name string
		want []string
	}{
		{name: "nothing", then: func(*watched) {}},
		{
			name: "new issues", then: func(w *watched) { w.opens(3); w.opens(4, 3); w.opens(5); w.labels[5] = "needs-triage" },
			want: []string{"10: new #3 ready", "10: new #4 blocked", "10: new #5 needs-triage"},
		},
		{
			name: "label removed and blocker added", then: func(w *watched) { w.labels[2] = ""; w.opens(6, 2) },
			want: []string{"10: changed #2 ready", "10: new #6 blocked"},
		},
		{name: "gone", then: func(w *watched) { delete(w.blockers, 2) }, want: []string{"10: gone #2 "}},
		{
			name: "gone while its worker runs", then: func(w *watched) { delete(w.blockers, 1) },
			want: []string{"10: gone #1 id-1"},
		},
		{name: "started by the run", then: func(w *watched) { w.labels[1] = "needs-review" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			w := newWatched(1, 2)
			w.labels[2] = "needs-review"
			w.works[1] = 1000000 // Its worker is active all the time and takes the only slot.
			w.then[2] = func() { tt.then(w) }
			w.then[5] = cancel

			s := store.NewMemory(w)
			require.NoError(t, w.watch(ctx, s, 0))

			got := story(t, s)
			require.Equal(t, "5: started #1", got[0])
			assert.Equal(t, append([]string{}, tt.want...), got[1:len(got)-1], "each change is told once")
		})
	}
}

// An issue that could not be started is set aside: the user was told why.
func TestEngine_Run_BacklogChangesSetAside(t *testing.T) {
	w := newWatched(1, 2)
	w.works[2] = 4
	w.then[3] = func() { w.labels[1] = "needs-review" }
	w.then[4] = func() { delete(w.blockers, 1) }

	s := store.NewMemory(w)
	engine := w.config(s)
	engine.Tracker, engine.Clock, engine.Runtime = w, w, worktreeLeft{world: w.world, issue: 1}

	require.NoError(t, New(engine).Run(t.Context(), testConfig()))
	assert.Equal(t, []string{"5: started #2", "25: finished #2", "30: done"}, story(t, s))
}

// worktreeLeft is a world in which issue has a worktree from an earlier run.
type worktreeLeft struct {
	*world
	issue int
}

//nolint:gocritic // hugeParam: the signature is core.Runtime's
func (w worktreeLeft) StartWorker(ctx context.Context, cmd core.StartWorker) (core.WorkerRef, error) {
	if cmd.Issue == w.issue {
		return core.WorkerRef{}, core.NewWorktreeExistsError("/w")
	}

	return w.world.StartWorker(ctx, cmd)
}

func TestEngine_Run_IdleExit(t *testing.T) {
	tests := []struct {
		setup func(w *watched)
		name  string
		want  []string
		idle  int
	}{
		{name: "off", idle: 0, want: []string{"5: done"}},
		{name: "nothing comes up", idle: 12, want: []string{"5: idle until 17", "20: expired", "25: done"}},
		{
			name: "shorter than the time between two reads", idle: 3,
			want: []string{"5: idle until 8", "10: expired", "15: done"},
		},
		{
			name: "new work starts the wait anew", idle: 12,
			setup: func(w *watched) { w.then[2] = func() { w.opens(1); w.works[1] = 1 } },
			want: []string{
				"5: idle until 17", "10: new #1 ready", "10: started #1", "15: finished #1", "20: idle until 32",
				"35: expired", "40: done",
			},
		},
		{
			name: "new issues that wait for the user do not", idle: 12,
			setup: func(w *watched) {
				w.then[2] = func() { w.opens(1); w.labels[1] = "needs-triage" }
				w.then[3] = func() { w.opens(2); w.labels[2] = "needs-review" }
			},
			want: []string{
				"5: idle until 17", "10: new #1 needs-triage", "15: new #2 needs-review", "20: expired", "25: nothing ready",
			},
		},
		{
			name: "an issue the user lets go starts", idle: 12,
			setup: func(w *watched) {
				w.opens(1)
				w.labels[1] = "needs-review"
				w.then[3] = func() { delete(w.labels, 1) }
			},
			want: []string{
				"5: idle until 17", "15: changed #1 ready", "15: started #1", "25: finished #1", "30: idle until 42",
				"45: expired", "50: done",
			},
		},
		{
			name: "work in the last read", idle: 12,
			setup: func(w *watched) { w.then[5] = func() { w.opens(1); w.works[1] = 1 } },
			want: []string{
				"5: idle until 17", "20: expired", "25: new #1 ready", "25: started #1", "30: finished #1",
				"35: idle until 47", "50: expired", "55: done",
			},
		},
		{
			name: "GitHub is away", idle: 100,
			setup: func(w *watched) {
				w.onBacklog = func(read int) error {
					if read > 1 && read < 19 {
						return errors.New("no network")
					}

					return nil
				}
				w.then[19] = func() { w.opens(1); w.labels[1] = "needs-triage" }
			},
			want: []string{"5: idle until 105", "95: new #1 needs-triage", "105: expired", "110: nothing ready"},
		},
		{
			name: "GitHub comes back after the time ran out", idle: 100,
			setup: func(w *watched) {
				w.onBacklog = func(read int) error {
					if read > 1 && read < 25 {
						return errors.New("no network")
					}

					return nil
				}
			},
			want: []string{"5: idle until 105", "105: expired", "125: done"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWatched()
			if tt.setup != nil {
				tt.setup(w)
			}

			s := store.NewMemory(w)

			require.NoError(t, w.watch(t.Context(), s, tt.idle))
			assert.Equal(t, tt.want, story(t, s))
		})
	}
}

// A run that is interrupted while it waits goes on with the same wait, and reports what changed meanwhile.
func TestEngine_Run_IdleExitResumed(t *testing.T) {
	tests := []struct {
		name  string
		want  []string
		pause time.Duration
		idle  int // of the second run
	}{
		{
			name: "before the deadline", idle: 30, pause: 5 * time.Minute,
			want: []string{"25: new #7 needs-triage", "35: expired", "40: nothing ready"},
		},
		{
			name: "after the deadline", idle: 30, pause: time.Hour,
			want: []string{"75: expired", "80: new #7 needs-triage", "80: nothing ready"},
		},
		{
			name: "with another time", idle: 10, pause: time.Hour,
			want: []string{"80: new #7 needs-triage", "80: idle until 90", "90: expired", "95: nothing ready"},
		},
		{
			name: "with no time", idle: 0, pause: 5 * time.Minute,
			want: []string{"25: new #7 needs-triage", "25: nothing ready"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			w := newWatched()
			w.then[3] = cancel
			s := store.NewMemory(w)

			require.NoError(t, w.watch(ctx, s, 30))

			before := []string{"5: idle until 35", "15: interrupted"}
			require.Equal(t, before, story(t, s))

			w.now = w.now.Add(tt.pause)
			w.opens(7)
			w.labels[7] = "needs-triage"

			require.NoError(t, w.watch(t.Context(), s, tt.idle))
			assert.Equal(t, slices.Concat(before, tt.want), story(t, s))
		})
	}
}

// An outage in a resumed run that waits is put up with like in one that was not interrupted.
func TestEngine_Run_IdleExitResumedOffline(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	w := newWatched()
	w.then[3] = cancel
	s := store.NewMemory(w)

	require.NoError(t, w.watch(ctx, s, 30))

	w.onBacklog = func(read int) error {
		if read < 12 {
			return errors.New("no network")
		}

		return nil
	}

	require.NoError(t, w.watch(t.Context(), s, 30))
	assert.Equal(t, []string{"5: idle until 35", "15: interrupted", "35: expired", "60: done"}, story(t, s))
}

// The time does not run out while it is not known whether a worker was started.
func TestEngine_Run_IdleExitWhileStarting(t *testing.T) {
	w := newWatched()
	w.then[2] = func() { w.opens(1); w.unknown = 1 }

	tries := 0
	w.find = func(int) (bool, error) {
		tries++
		if tries < 4 {
			return false, errors.New("no list")
		}

		return true, nil
	}

	s := store.NewMemory(w)

	require.NoError(t, w.watch(t.Context(), s, 10))
	assert.Equal(t, []string{
		"5: idle until 15", "10: new #1 ready", "25: started #1", "35: finished #1", "40: idle until 50", "50: expired", "55: done",
	}, story(t, s))
}

// A worker that the last look did not find is not said to keep running.
func TestEngine_Run_GoneWithItsSession(t *testing.T) {
	w := newWatched(1)
	w.then[2] = func() { delete(w.blockers, 1) }

	s := store.NewMemory(w)
	engine := w.config(s)
	engine.Tracker, engine.Clock, engine.Runtime = w, w, lost{w.world}

	require.NoError(t, New(engine).Run(t.Context(), testConfig()))
	assert.Equal(t, []string{"5: started #1", "15: done"}, story(t, s))
}

// lost is a world in which every session is gone at the first look.
type lost struct{ *world }

func (w lost) ObserveWorkers(ctx context.Context, workers []core.Worker) ([]core.Observation, error) {
	clear(w.looks)

	return w.world.ObserveWorkers(ctx, workers)
}
