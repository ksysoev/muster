package cmd

import (
	"bytes"
	"strings"
	"testing"
	"time"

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

	return reportedAt(t, name, time.Now())
}

// reportedAt is reported for a reporter whose clock shows now.
func reportedAt(t *testing.T, name string, now time.Time) (string, core.State) {
	t.Helper()

	events, err := store.Load("../core/testdata/replay/" + name + ".jsonl")
	require.NoError(t, err)

	var (
		out bytes.Buffer
		s   core.State
	)

	r := &reporter{w: &out, hints: claude.Hints{}, now: func() time.Time { return now }}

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
	assert.Equal(t, "triage: accepted #3 · to review #2", triageLine(&s, time.Time{}))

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
	assert.Equal(t, "triage: accepted #12 · closed as duplicates #34 · to review #35, #36, #37, #38, #39, #40, #41",
		triageLine(&s, time.Time{}))

	r := finalReport{s: &s}
	assert.Contains(t, r.triaged(), "#34 duplicate of #12, closed")
	assert.Contains(t, r.triaged(), "#40 needs review: #9 is closed. Does it really cover this issue?")
}

// The user is told once what a duplicate adds to an original that is being worked on.
func TestReporter_TriageDuplicatesInProgress(t *testing.T) {
	out, s := reported(t, "triage-duplicate-in-progress")
	assert.Contains(t, out, "#34 triage: not closed as a duplicate of #12, which is already being worked on\n")
	assert.Equal(t, 1, strings.Count(out, "#12 is already being worked on. Does that cover this, which is to be checked and "+
		"not a requirement: It also fails on Linux."), out)
	assert.Equal(t, 1, strings.Count(out, "#13 is already being worked on in https://github.com/o/r/pull/50. Does that cover this, "+
		"which is to be checked and not a requirement: It also fails on Windows."), out)
	assert.Equal(t, "triage: closed as duplicates #36, #37 · to review #34, #35", triageLine(&s, time.Time{}))
}

// The user is told once that the original of a duplicate is not in the milestone of the run.
func TestReporter_TriageDuplicatesOutside(t *testing.T) {
	out, s := reported(t, "triage-duplicate-outside")
	assert.Contains(t, out, "\n#34 duplicate of #12, closed\n")
	assert.Contains(t, out, "#35 triage: not closed as a duplicate of #20, which is not in the milestone of the run\n")
	assert.Equal(t, 1, strings.Count(out, "Is this a duplicate of #20, which is not in the milestone of this run but in \"v2\"? "+
		"Triage would close this one: Same crash."), out)
	assert.Equal(t, 1, strings.Count(out, "Is this a duplicate of #21, which is not in the milestone of this run and has none? "+
		"Triage would close this one: Same typo."), out)
	assert.Equal(t, "triage: closed as duplicates #34 · to review #35, #36", triageLine(&s, time.Time{}))
}

// The user is told once whose issue waits, and why triage would accept it.
func TestReporter_TriageOutsiders(t *testing.T) {
	out, s := reported(t, "triage-outsiders")
	assert.Contains(t, out, "#1 triage: needs review\n")
	assert.Equal(t, 1, strings.Count(out, "Its author, ann, is not part of the project, so a person has to decide. "+
		"Triage would accept it: A real bug."), out)
	assert.Equal(t, "triage: accepted #3, #4, #6 · closed as duplicates #7 · to review #1, #2, #5", triageLine(&s, time.Time{}))
}

func TestReporter_TriageLeftAlone(t *testing.T) {
	var out bytes.Buffer

	r := &reporter{w: &out}
	r.triage(&core.Event{Type: core.EventVerdictApplied, Payload: []byte(`{"issue":4,"outcome":"left_alone"}`)}, &core.State{})
	assert.Equal(t, "#4 triage: left alone, it was closed, was reopened, was assigned to someone else, got a pull request, "+
		"left the scope of the run or lost the label needs-triage meanwhile\n", out.String())

	out.Reset()
	r.triage(&core.Event{Type: core.EventVerdictApplied, Payload: []byte(`[]`)}, &core.State{})
	assert.Empty(t, out.String())
}

// The user is told once until when the run waits, or that the issues are left to them, in the local time zone.
func TestReporter_TriageLimit(t *testing.T) {
	const waiting = "waiting until 15:45:00"

	now := time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC)

	out, s := reportedAt(t, "triage-limit-wait", now)
	assert.Contains(t, out, "triage of #1, #2 stopped at a usage limit (session limit), "+waiting+" to try again\n")
	assert.Equal(t, 1, strings.Count(out, "waiting until"), out)
	assert.Contains(t, out, "triaging #1, #2, #3\n")
	assert.NotContains(t, out, "no usable verdict")
	assert.Empty(t, triageLine(&s, now), "the wait is over")

	out, _ = reportedAt(t, "triage-limit-wait", now.In(time.FixedZone("x", 9*3600)))
	assert.Contains(t, out, "waiting until Fri 18 Dec 00:45 to try again\n", "another day")

	out, s = reportedAt(t, "triage-limit-left", now)
	assert.Contains(t, out, "triage of #1 stopped at a usage limit (weekly limit, resets Mon 21 Dec 00:00), left to you\n")
	assert.NotContains(t, out, "waiting until")
	assert.Equal(t, "triage: no sessions until Mon 21 Dec 00:00, stopped at a usage limit (weekly limit)", triageLine(&s, now))

	s.Run.Finished = true
	assert.Empty(t, triageLine(&s, now), "it says nothing about the next run")

	out, s = reportedAt(t, "triage-limit-again", now)
	assert.Contains(t, out, "stopped at a usage limit (session limit), waiting until 11:00:00 to try again\n")
	assert.Contains(t, out, "stopped at a usage limit (session limit), waiting until 11:06:00 to try again\n")
	assert.Contains(t, out, "triage of #1 stopped at a usage limit (monthly spend limit), left to you\n")
	assert.Equal(t, "triage: no sessions in this run, stopped at a usage limit (monthly spend limit)", triageLine(&s, now))
	assert.Equal(t, "a usage limit", limitText(&core.TriageLimit{UsageLimit: core.UsageLimit{Name: "usage limit"}}, now))

	out, _ = reportedAt(t, "triage-limit-resumed", now)
	assert.Contains(t, out, "\nTriage: "+waiting+" for a usage limit (session limit) to reset\n")

	out, _ = reportedAt(t, "triage-limit-resumed-over", now)
	assert.NotContains(t, out, "Triage: ")
}

// While the run waits, the status table and the report of an interrupted run show it.
func TestTriageLimit_Shown(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC)

	events, err := store.Load("../core/testdata/replay/triage-limit-wait.jsonl")
	require.NoError(t, err)

	s, err := replay(events[:14]) // up to the read during the wait
	require.NoError(t, err)

	var out bytes.Buffer

	table := buildStatusTable(&s, now, claude.Hints{})
	table.render(&out, now)
	assert.Contains(t, out.String(), "\ntriage: waiting until 15:45:00 for a usage limit (session limit) to reset\n")

	r := finalReport{s: &s, now: now}
	assert.Contains(t, r.waiting(), "#1, #2, #3: triage waits for a usage limit (session limit, resets Thu 17 Dec 15:45)")

	s.Run.Config.Triage = false
	assert.Empty(t, triageLine(&s, now))
	assert.Empty(t, r.waiting())
}

func TestTriageLine(t *testing.T) {
	s := core.State{Triage: core.Triage{Judging: []int{4, 5}}}
	assert.Equal(t, "triage: judging #4, #5", triageLine(&s, time.Time{}))

	s.Run.Finished = true
	assert.Empty(t, triageLine(&s, time.Time{}))
	assert.Empty(t, triageLine(&core.State{}, time.Time{}))
}

func TestShorten(t *testing.T) {
	assert.Equal(t, "äöü", shorten("äöü", 3))
	assert.Equal(t, "äö…", shorten("äöüß", 3))
}
