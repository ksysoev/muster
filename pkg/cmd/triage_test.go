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

// reported replays the event log of core's replay fixture called name through a reporter, and returns what it printed
// and the state at the end.
func reported(t *testing.T, name string) (string, core.State) {
	t.Helper()

	events, err := store.Load("../core/testdata/replay/" + name + ".jsonl")
	require.NoError(t, err)

	var (
		out bytes.Buffer
		s   core.State
	)

	r := &reporter{w: &out, hints: claude.Hints{}}

	for i := range events {
		s, _, err = core.Reduce(s, events[i])
		require.NoError(t, err)
		r.event(events[i], &s)
	}

	return out.String(), s
}

func TestReporter_Triage(t *testing.T) {
	out, s := reported(t, "triage")
	assert.Contains(t, out, "triaging #2, #3\n")
	assert.Contains(t, out, "#3 triage: accepted: A real bug.\n#2 triage: needs review\n")
	assert.Equal(t, 1, strings.Count(out, "Do we want it?"), out)
	assert.Equal(t, "triage: accepted #3 · to review #2", triageLine(&s))

	r := finalReport{s: &s}
	assert.Equal(t, []string{"#3 accepted, not started: A real bug.", "#2 needs review: Do we want it?"}, r.triaged())

	out, _ = reported(t, "triage-unusable")
	assert.Contains(t, out, "triage gave no usable verdict for #1: no verdict, trying once more\n"+
		"triage gave no usable verdict for #2: unknown verdict \"close\", trying once more\n")
	assert.Contains(t, out, "triage gave no usable verdict for #1, #2: context deadline exceeded, left to you\n")

	out, _ = reported(t, "triage-resumed")
	assert.Contains(t, out, "#1 triage: the verdict review could not be applied (HTTP 502), trying again\n")
}

func TestReporter_TriageDuplicates(t *testing.T) {
	out, s := reported(t, "triage-duplicates")
	assert.Contains(t, out, "\n#34 duplicate of #12, closed\n")
	assert.Contains(t, out, "#40 triage: not closed as a duplicate of #9, which is not open\n")
	assert.Contains(t, out, "#41 triage: not closed as a duplicate of #99, which is no issue of this repository\n")
	assert.Equal(t, "triage: accepted #12 · closed as duplicates #34 · to review #35, #36, #37, #38, #39, #40, #41", triageLine(&s))

	r := finalReport{s: &s}
	assert.Contains(t, r.triaged(), "#34 duplicate of #12, closed")
	assert.Contains(t, r.triaged(), "#40 needs review: #9 is closed. Does it really cover this issue?")
}

// The user is told once whose issue waits, and why triage would accept it.
func TestReporter_TriageOutsiders(t *testing.T) {
	out, s := reported(t, "triage-outsiders")
	assert.Contains(t, out, "#1 triage: needs review\n")
	assert.Equal(t, 1, strings.Count(out, "Its author, ann, is not part of the project, so a person has to decide. "+
		"Triage would accept it: A real bug."), out)
	assert.Equal(t, "triage: accepted #3, #4, #6 · closed as duplicates #7 · to review #1, #2, #5", triageLine(&s))
}

func TestReporter_TriageLeftAlone(t *testing.T) {
	var out bytes.Buffer

	r := &reporter{w: &out}
	r.triage(&core.Event{Type: core.EventVerdictApplied, Payload: []byte(`{"issue":4,"outcome":"left_alone"}`)}, &core.State{})
	assert.Equal(t, "#4 triage: left alone, it was closed, was reopened, got a pull request or lost the label needs-triage meanwhile\n",
		out.String())

	out.Reset()
	r.triage(&core.Event{Type: core.EventVerdictApplied, Payload: []byte(`[]`)}, &core.State{})
	assert.Empty(t, out.String())
}

func TestTriageLine(t *testing.T) {
	s := core.State{Triage: core.Triage{Judging: []int{4, 5}}}
	assert.Equal(t, "triage: judging #4, #5", triageLine(&s))

	s.Run.Finished = true
	assert.Empty(t, triageLine(&s))
	assert.Empty(t, triageLine(&core.State{}))
}

func TestShorten(t *testing.T) {
	assert.Equal(t, "äöü", shorten("äöü", 3))
	assert.Equal(t, "äö…", shorten("äöüß", 3))
}
