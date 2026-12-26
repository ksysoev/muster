package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// A follow-up waits until the user has merged the pull request of its source, takes no slot meanwhile and starts in the
// same run.
func TestEngine_Run_FollowUpWaitsForTheUser(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	w := newWorld(map[int][]int{1: nil, 2: nil, 3: nil})
	w.followUps = map[int]int{2: 1}
	w.mergeAfter = 20

	s := store.NewMemory(fixedClock{})

	require.NoError(t, w.run(ctx, s, 1))

	asked, recorded, state := replayStarts(t, s)

	assert.Equal(t, []int{1, 3, 2}, w.started)
	assert.Equal(t, recorded, asked, "a replay chooses the same issues in the same order")
	assert.Equal(t, core.ReasonDone, state.Run.FinishReason)

	assert.Equal(t, core.PullRequestMerged, state.Workers[1].PullRequest)
	assert.False(t, state.Workers[2].RequestedAt.IsZero())
}

// A run that merges starts a follow-up only after the merge of its source, although a slot is free.
func TestEngine_Run_FollowUpAfterTheMerge(t *testing.T) {
	m := newMerger(map[int][]int{1: nil, 2: nil})
	m.followUps = map[int]int{2: 1}

	s := store.NewMemory(m)

	require.NoError(t, m.work(t.Context(), s))
	assert.Equal(t, []string{
		"1: #1 started",
		"3: #1 pass head-1", "3: #1 merging", "3: #1 merge merged", "3: #1 branch_deleted", "3: #1 worker_removed",
		"4: #2 started",
		"6: #2 pass head-2", "6: #2 merging", "6: #2 merge merged", "6: #2 branch_deleted", "6: #2 worker_removed",
		"7: done",
	}, mergeStory(t, s))
}

// userMerges is a fixer in which the user merges the pull request of issue 1 at the third look at its state.
type userMerges struct {
	*fixer
	states int
}

func (u *userMerges) PullRequestState(context.Context, string, string) (core.PullRequestState, error) {
	u.states++

	if u.states < 3 {
		return core.PullRequestOpen, nil
	}

	u.done(1)

	return core.PullRequestMerged, nil
}

// A pull request that muster gave up on is still looked at while a follow-up waits for it, but no more than that: it does
// not go through the merge gate.
func TestEngine_Run_FollowUpOfAGivenUpPullRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	u := &userMerges{fixer: &fixer{merger: newMerger(map[int][]int{1: nil, 2: nil})}}
	u.followUps = map[int]int{2: 1}
	u.gate[1] = redUntil(1000)

	s := store.NewMemory(u)

	cfg := testConfig()
	cfg.NoMerge, cfg.Parallel = false, 2

	engine := u.config(s)
	engine.Tracker, engine.Forge, engine.Clock, engine.Runtime = u, u, u, u

	require.NoError(t, New(engine).Run(ctx, cfg))

	story := strings.Join(withoutTimes(mergeStory(t, s)), "\n")
	assert.Contains(t, story, "#1 gave up red\n#1 gave_up\n#1 pull request merged\n#2 started\n")
	assert.True(t, strings.HasSuffix(story, "\ndone"), story)
	assert.Equal(t, 3, u.states, "not looked at any more once the follow-up started")
	assert.Equal(t, 3, u.looks[1], "the gate is not asked after the give-up")
}
