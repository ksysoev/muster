package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// merger is a world whose pull requests are merged by muster, with a fake clock: each read of the backlog takes a
// minute, and nothing else takes any time.
type merger struct {
	*world
	now time.Time
	// gate changes what is seen of a pull request that passes, by issue, with the number of the look from 1.
	gate map[int]func(look int, o *core.GateObserved) error
	// merge, when set, answers a request to merge, with its number from 1.
	merge func(request int) (core.MergeState, error)
	looks map[int]int
	// merged are the pull requests that GitHub merged.
	merged   map[int]bool
	requests int
	running  bool
}

// newMerger returns a merger with these open issues and their blockers.
func newMerger(blockers map[int][]int) *merger {
	return &merger{
		world: newWorld(blockers), now: startTime, gate: make(map[int]func(int, *core.GateObserved) error),
		looks: make(map[int]int), merged: make(map[int]bool),
	}
}

func (m *merger) Now() time.Time { return m.now }

func (m *merger) ReadBacklog(ctx context.Context, repo, milestone string, number int) (core.BacklogRead, error) {
	m.now = m.now.Add(time.Minute)

	return m.world.ReadBacklog(ctx, repo, milestone, number)
}

func (*merger) issue(url string) int {
	issue, _ := strconv.Atoi(url[strings.LastIndex(url, "/")+1:])

	return issue
}

// done merges the pull request of issue.
func (m *merger) done(issue int) {
	m.merged[issue] = true
	m.closing[issue] = m.closeLate
	delete(m.prs, issue)
}

func (m *merger) ReadFixContext(context.Context, string, string, core.VerdictKind) core.FixContext {
	return core.FixContext{}
}

func (m *merger) ReadGate(_ context.Context, _, url string) (core.GateObserved, error) {
	issue := m.issue(url)
	m.looks[issue]++

	o := core.GateObserved{State: core.PullRequestOpen, Mergeable: core.MergeableYes, Head: "head-" + strconv.Itoa(issue)}

	if change := m.gate[issue]; change != nil {
		if err := change(m.looks[issue], &o); err != nil {
			return core.GateObserved{}, err
		}
	}

	if m.merged[issue] {
		o.State = core.PullRequestMerged
	}

	return o, nil
}

func (m *merger) MergePullRequest(_ context.Context, cmd core.MergePullRequest) (core.MergeFinished, error) {
	if m.running || cmd.Head != "head-"+strconv.Itoa(cmd.Issue) {
		return core.MergeFinished{}, errors.New("unexpected merge")
	}

	m.running = true
	defer func() { m.running = false }()

	m.requests++

	if m.merge != nil {
		if state, err := m.merge(m.requests); state != core.MergeDone {
			return core.MergeFinished{State: state}, err
		}
	}

	m.done(cmd.Issue)

	// GitHub tells the head it merged, so that the worker is removed without reading it again.
	return core.MergeFinished{State: core.MergeDone, Method: "squash", Head: cmd.Head}, nil
}

func (m *merger) DeleteBranch(_ context.Context, cmd core.DeleteBranch) error {
	if !m.merged[cmd.Issue] {
		return errors.New("not merged")
	}

	return nil
}

// work runs a new engine that merges, with two workers at once.
func (m *merger) work(ctx context.Context, s core.Store) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cfg := testConfig()
	cfg.NoMerge, cfg.Parallel = false, 2

	engine := m.config(s)
	engine.Tracker, engine.Forge, engine.Clock = m, m, m

	return New(engine).Run(ctx, cfg)
}

// mergeStory returns what the log in s tells about merges, starts and ends, each with the minutes since startTime.
func mergeStory(t *testing.T, s core.Store) []string {
	t.Helper()

	events, err := s.ReadFrom(t.Context(), 0)
	require.NoError(t, err)

	var (
		out   []string
		state core.State
	)

	for _, e := range events {
		var p struct {
			State  string `json:"state"`
			Reason string `json:"reason"`
			Kind   string `json:"kind"`
			Issue  int    `json:"issue"`
		}

		require.NoError(t, json.Unmarshal(e.Payload, &p))

		state, _, err = core.Reduce(state, e)
		require.NoError(t, err)

		text := ""

		switch w := state.Workers[p.Issue]; e.Type {
		case core.EventWorkerStarted:
			text = "started"
		case core.EventGateObserved:
			text = w.Gate.String()
		case core.EventMergeStarted:
			text = "merging"
		case core.EventMergeFinished:
			text = "merge " + p.State
		case core.EventBranchDeleted, core.EventWorkerRemoved, core.EventFixDelivered:
			text = string(e.Type)
		case core.EventGaveUp:
			text = "gave up " + p.Kind
		case core.EventFixStarted:
			text = fmt.Sprintf("fix %s %d/%d", p.Kind, w.Fix.Attempt, core.MaxFixes)
		case core.EventFixFailed:
			text = "fix failed: " + p.Reason
		case core.EventAttentionOpened:
			text = p.Kind
		case core.EventPullRequestObserved:
			text = "pull request " + p.State
		case core.EventRunFinished:
			out = append(out, fmt.Sprintf("%.0f: %s", e.Time.Sub(startTime).Minutes(), p.Reason))

			continue
		default:
			continue
		}

		out = append(out, fmt.Sprintf("%.0f: #%d %s", e.Time.Sub(startTime).Minutes(), p.Issue, text))
	}

	return out
}

func TestEngine_Run_Merges(t *testing.T) {
	tests := []struct {
		change func(m *merger)
		issues map[int][]int
		name   string
		want   []string
	}{
		{
			// The second pull request is looked at again after the first merge, which may have changed it.
			name: "one at a time, and what they unblock", issues: map[int][]int{1: nil, 2: nil, 3: {1}},
			change: func(m *merger) { m.works[3] = 0 },
			want: []string{
				"1: #1 started", "1: #2 started",
				"3: #1 pass head-1", "3: #1 merging", "3: #1 merge merged", "3: #1 branch_deleted", "3: #1 worker_removed",
				"4: #3 started",
				"4: #2 pass head-2", "4: #2 merging", "4: #2 merge merged", "4: #2 branch_deleted", "4: #2 worker_removed",
				"5: #3 pass head-3", "5: #3 merging", "5: #3 merge merged", "5: #3 branch_deleted", "5: #3 worker_removed",
				"6: done",
			},
		},
		{
			// The world cannot send a pull request back, so the fix for red is not prepared, and the user is told.
			name: "verdicts that change", issues: map[int][]int{1: nil},
			change: func(m *merger) {
				m.gate[1] = func(look int, o *core.GateObserved) error {
					switch look {
					case 1, 2:
						o.Checks = []core.Check{{Name: "a", State: core.CheckPending}}
					case 3, 4:
						return errors.New("no network, look " + strconv.Itoa(look))
					case 5:
						o.Checks = []core.Check{{Name: "a", State: core.CheckFailed}}
					}

					return nil
				}
			},
			want: []string{
				"1: #1 started", "3: #1 pending ci a", "5: #1 unknown no network, look 3", "7: #1 red a", "7: #1 fix failed: nothing is sent back here",
				"7: #1 fix_undelivered",
				"8: #1 pass head-1", "8: #1 merging", "8: #1 merge merged", "8: #1 branch_deleted", "8: #1 worker_removed", "9: done",
			},
		},
		{
			name: "a merge that fails", issues: map[int][]int{1: nil},
			change: func(m *merger) {
				m.merge = func(request int) (core.MergeState, error) {
					if request == 1 {
						return "", errors.New("refused")
					}

					return core.MergeDone, nil
				}
			},
			want: []string{
				"1: #1 started", "3: #1 pass head-1", "3: #1 merging", "3: #1 merge failed",
				"13: #1 pass head-1", "13: #1 merging", "13: #1 merge merged", "13: #1 branch_deleted", "13: #1 worker_removed", "14: done",
			},
		},
		{
			name: "a merge queue", issues: map[int][]int{1: nil},
			change: func(m *merger) {
				m.merge = func(int) (core.MergeState, error) { return core.MergeQueued, nil }
				m.gate[1] = func(look int, o *core.GateObserved) error {
					o.Queued = look > 1

					if look == 5 {
						m.done(1)
					}

					return nil
				}
			},
			want: []string{
				"1: #1 started", "3: #1 pass head-1", "3: #1 merging", "3: #1 merge queued",
				"7: #1 merged", "7: #1 branch_deleted", "7: #1 worker_removed", "8: done",
			},
		},
		{
			name: "dropped from the merge queue", issues: map[int][]int{1: nil},
			change: func(m *merger) {
				m.merge = func(int) (core.MergeState, error) { return core.MergeQueued, nil }
				m.gate[1] = func(look int, o *core.GateObserved) error {
					if look == 20 {
						o.State = core.PullRequestClosed

						delete(m.prs, 1)
					}

					return nil
				}
			},
			want: []string{
				"1: #1 started", "3: #1 pass head-1", "3: #1 merging", "3: #1 merge queued",
				"4: #1 pass head-1", "6: #1 pass head-1", "6: #1 merge_dropped", "22: #1 closed", "22: #1 gave up closed", "22: #1 gave_up",
				"23: done",
			},
		},
		{
			name: "an issue that the merge does not close", issues: map[int][]int{1: nil, 2: {1}},
			change: func(m *merger) { m.closeLate = 100 },
			want: []string{
				"1: #1 started", "3: #1 pass head-1", "3: #1 merging", "3: #1 merge merged", "3: #1 branch_deleted", "3: #1 worker_removed",
				"8: #1 not_closed", "8: nothing ready",
			},
		},
		{
			name: "no such pull request", issues: map[int][]int{1: nil},
			change: func(m *merger) {
				m.gate[1] = func(int, *core.GateObserved) error {
					delete(m.prs, 1)

					return core.ErrNoPullRequest
				}
			},
			want: []string{"1: #1 started", "3: #1 pull request none", "4: done"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMerger(tt.issues)
			tt.change(m)

			s := store.NewMemory(m)

			require.NoError(t, m.work(t.Context(), s))
			assert.Equal(t, tt.want, mergeStory(t, s))
		})
	}
}

// A process that died right after it asked for a merge does not know the outcome. The next one looks before it asks.
func TestEngine_Run_MergeAfterCrash(t *testing.T) {
	for _, merged := range []bool{true, false} {
		t.Run(fmt.Sprintf("merged %t", merged), func(t *testing.T) {
			m := newMerger(map[int][]int{1: nil})
			first := store.NewMemory(m)

			require.NoError(t, m.work(t.Context(), first))

			events, err := first.ReadFrom(t.Context(), 0)
			require.NoError(t, err)

			s := store.NewMemory(m)

			for _, e := range events {
				_, err := s.Append(t.Context(), e.Type, e.Payload)
				require.NoError(t, err)

				if e.Type == core.EventMergeStarted {
					break
				}
			}

			m.requests = 0

			if !merged {
				m.merged = make(map[int]bool)
				m.blockers[1], m.prs[1] = nil, 0
			}

			require.NoError(t, m.work(t.Context(), s))

			_, _, state := replayStarts(t, s)
			w := state.Workers[1]

			assert.Equal(t, core.PullRequestMerged, w.PullRequest)
			assert.True(t, w.Merge.BranchSettled)
			assert.Equal(t, core.CleanupDone, w.Cleanup)

			if merged {
				assert.Zero(t, m.requests, "it is not merged twice")
			} else {
				assert.Equal(t, 1, m.requests)
			}
		})
	}
}
