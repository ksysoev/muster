package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/store"
)

// fixtureStates replays the event log of core's replay fixture called name and calls visit with the state after each read
// of the backlog. It returns the state at the end.
func fixtureStates(t *testing.T, name string, visit func(s *core.State)) core.State {
	t.Helper()

	events, err := store.Load("../core/testdata/replay/" + name + ".jsonl")
	require.NoError(t, err)

	var s core.State

	for i := range events {
		s, _, err = core.Reduce(s, events[i])
		require.NoError(t, err)

		if events[i].Type == core.EventBacklogObserved {
			visit(&s)
		}
	}

	return s
}

// The run says once what a follow-up waits for, however often it reads the backlog, and a resumed run, which is another
// process, says it again.
func TestReporter_HeldFollowUp(t *testing.T) {
	var out bytes.Buffer

	r := &reporter{w: &out, hints: claude.Hints{}}

	fixtureStates(t, "follow-up-gave-up", func(s *core.State) { r.batch(s) })
	assert.Equal(t, 1, strings.Count(out.String(), "#3 waits for #1, its source\n"), out.String())

	resumed := &reporter{w: &out, hints: claude.Hints{}}

	fixtureStates(t, "follow-up-gave-up", func(s *core.State) { resumed.batch(s) })
	assert.Equal(t, 2, strings.Count(out.String(), "#3 waits for #1, its source\n"))
}

// A follow-up that waits for its source is not counted as ready.
func TestQueueLine_Held(t *testing.T) {
	var lines []string

	fixtureStates(t, "follow-up-no-merge", func(s *core.State) { lines = append(lines, queueLine(s)) })

	assert.Equal(t, []string{
		"queue: 2 ready · 0 blocked · 0 waiting for merge · 0 needs triage · 0 needs review · 0 added this run",
		"queue: 0 ready · 0 blocked · 1 held (#3 ← #1) · 1 waiting for merge (#1) · 0 needs triage · 0 needs review · 0 added this run",
		"queue: 0 ready · 0 blocked · 1 held (#3 ← #1) · 1 waiting for merge (#1) · 0 needs triage · 0 needs review · 0 added this run",
		"queue: 1 ready · 0 blocked · 0 waiting for merge · 0 needs triage · 0 needs review · 0 added this run",
	}, lines)
}

// The final report of a run that was interrupted says what a follow-up waits for.
func TestFinalReport_HeldFollowUp(t *testing.T) {
	var out bytes.Buffer

	fixtureStates(t, "follow-up-no-merge", func(s *core.State) {
		if len(core.HeldFollowUps(s)) > 0 {
			out.Reset()
			(&finalReport{s: s, hints: claude.Hints{}, jobNotes: claudeNotes("/c")}).print(&out)
		}
	})

	assert.Contains(t, out.String(), "| #3 | Issue 3 | waits for #1, its source | - | - |\n")
	assert.Contains(t, out.String(), "Still waiting:\n  #1 https://github.com/o/r/pull/41 waits for you to merge or close it\n"+
		"  #3 waits for #1, its source\n")
	assert.NotContains(t, out.String(), "not started")
}

// A pull request that the user merged after muster gave up on it counts as merged, and its worktree is still named, as
// muster does not remove it.
func TestFinalReport_GaveUpThenMerged(t *testing.T) {
	var out bytes.Buffer

	s := fixtureStates(t, "follow-up-gave-up", func(*core.State) {})
	(&finalReport{s: &s, hints: claude.Hints{}, jobNotes: claudeNotes("/c")}).print(&out)

	assert.Contains(t, out.String(), "Merged:\n  #1 https://github.com/o/r/pull/41\n")
	assert.NotContains(t, out.String(), "Given up on:")
	assert.Contains(t, out.String(), "  #1 .claude/worktrees/issue-1: muster gave up on its pull request before it was merged, ")
}
