package core

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// asking is a run whose worker for issue 1 has been blocked on something since askedTime.
func asking(on BlockedOn, ask string) State {
	s := workerState(PhaseBlocked)
	w := s.Workers[1]
	w.BlockedOn, w.AskedAt, w.Since, w.Ask, w.Why = on, askedTime, askedTime.Add(time.Minute), ask, "why"
	s.Workers[1] = w

	return s
}

// changeWorker returns s with change applied to the worker of issue 1.
func changeWorker(s State, change func(w *Worker)) State { //nolint:gocritic // hugeParam: a copy is what is changed
	w := s.Workers[1]
	change(&w)
	s.Workers = map[int]Worker{1: w}

	return s
}

// withItem returns s with o as its open item 5.
func withItem(s State, o AttentionOpened) State { //nolint:gocritic // hugeParam: a copy is what is changed
	s.Attention = []Attention{{ID: 5, OpenedAt: startTime, AttentionOpened: o}}

	return s
}

func TestAttentionChanges(t *testing.T) {
	const id = "aaaa0001"

	idleSince := askedTime
	idle := changeWorker(workerState(PhaseIdle), func(w *Worker) { w.Since = idleSince })
	answered := func(delivered time.Time) State {
		return changeWorker(asking(BlockedOnQuestion, "A?"), func(w *Worker) {
			w.Answer = &Answer{AskedAt: askedTime, Ask: "A?", Text: "a", GivenAt: askedTime, DeliveredAt: delivered}
		})
	}
	withPR := idle
	withPR.Backlog.Tasks = map[int]TaskObserved{1: {Number: 1, ClosingPRs: []PullRef{{Number: 8}, {Number: 9, Open: true}}}}

	labelled := observedState()
	labelled.Backlog.Scope = []int{3, 1, 2}
	labelled.Backlog.Tasks = map[int]TaskObserved{
		1: {Number: 1, Title: "One", Labels: []string{"needs-triage"}}, 2: {Number: 2, Title: "Two"},
		3: {Number: 3, Title: "Three", Labels: []string{"Needs-Review"}},
	}

	unreadable := failing(workerState(PhaseWorking), CallAgents, askedTime)

	permission := AttentionOpened{Kind: AttentionPermission, Issue: 1, Worker: id, Since: askedTime, Text: "ls", Why: "why"}
	question := AttentionOpened{Kind: AttentionQuestion, Issue: 1, Worker: id, Since: askedTime, Text: "A?"}
	stalled := AttentionOpened{Kind: AttentionStalled, Issue: 1, Worker: id, Since: idleSince}
	noResult := AttentionOpened{Kind: AttentionNoResult, Issue: 1, Worker: id, Since: idleSince, Text: "#9"}
	still := AttentionOpened{Kind: AttentionStillBlocked, Issue: 1, Worker: id, Since: finishTime, Text: "A?"}
	triage := AttentionOpened{Kind: AttentionNeedsTriage, Issue: 1, Text: "One"}
	review := AttentionOpened{Kind: AttentionNeedsReview, Issue: 3, Text: "Three"}
	lost := AttentionOpened{Kind: AttentionUnreadable, Since: askedTime, Text: "no login"}

	otherTitle := triage
	otherTitle.Text = "Old title"

	resumed := func(s State) State {
		s.Backlog = Backlog{}

		return s
	}
	blind := func(s State) State { return failing(s, CallAgents, finishTime) }

	tests := []struct {
		now      time.Time // askedTime when zero
		name     string
		opened   []AttentionOpened
		resolved []AttentionKind
		state    State
	}{
		{name: "nothing", state: workerState(PhaseWorking)},

		{name: "permission", state: asking(BlockedOnPermission, "ls"), opened: []AttentionOpened{permission}},
		{name: "permission still open", state: withItem(asking(BlockedOnPermission, "ls"), permission)},
		{name: "permission given", state: withItem(workerState(PhaseWorking), permission), resolved: []AttentionKind{AttentionPermission}},
		{
			name: "next permission at the same time", state: withItem(asking(BlockedOnPermission, "rm x"), permission),
			resolved: []AttentionKind{AttentionPermission},
			opened:   []AttentionOpened{{Kind: AttentionPermission, Issue: 1, Worker: id, Since: askedTime, Text: "rm x", Why: "why"}},
		},

		{name: "question", state: asking(BlockedOnQuestion, "A?"), opened: []AttentionOpened{question}},
		{name: "question answered, not delivered", state: withItem(answered(time.Time{}), question)},
		{
			name: "question answered", state: withItem(answered(finishTime), question), now: finishTime.Add(AnswerWait - 1),
			resolved: []AttentionKind{AttentionQuestion},
		},
		{
			name: "question settled by the result", state: withItem(workerState(PhaseFinished), question),
			resolved: []AttentionKind{AttentionQuestion},
		},

		{
			name: "dialog", state: asking(BlockedOnDialog, "A?"),
			opened: []AttentionOpened{{Kind: AttentionDialog, Issue: 1, Worker: id, Since: askedTime, Text: "A?"}},
		},

		{name: "still blocked", state: answered(finishTime), now: finishTime.Add(AnswerWait), opened: []AttentionOpened{still}},
		{
			name: "still blocked no more", state: withItem(workerState(PhaseWorking), still), now: finishTime.Add(AnswerWait),
			resolved: []AttentionKind{AttentionStillBlocked},
		},
		{
			name: "another question after the answer", state: withItem(changeWorker(answered(finishTime), func(w *Worker) { w.Ask = "B?" }), still),
			now: finishTime.Add(AnswerWait), resolved: []AttentionKind{AttentionStillBlocked},
			opened: []AttentionOpened{{Kind: AttentionQuestion, Issue: 1, Worker: id, Since: askedTime, Text: "B?"}},
		},

		{name: "idle", state: idle, now: idleSince.Add(StallAfter - 1)},
		{name: "stalled", state: idle, now: idleSince.Add(StallAfter), opened: []AttentionOpened{stalled}},
		{name: "stalled no more", state: withItem(workerState(PhaseWorking), stalled), resolved: []AttentionKind{AttentionStalled}},

		{name: "no result", state: withPR, opened: []AttentionOpened{noResult}},
		{name: "no result is not stalled too", state: withItem(withPR, noResult), now: idleSince.Add(StallAfter)},
		{name: "result at last", state: withItem(workerState(PhaseFinished), noResult), resolved: []AttentionKind{AttentionNoResult}},
		{
			name: "pull request closed", state: withItem(idle, noResult), now: idleSince.Add(StallAfter),
			resolved: []AttentionKind{AttentionNoResult}, opened: []AttentionOpened{stalled},
		},
		{name: "no result, backlog not read yet", state: withItem(resumed(idle), noResult), now: idleSince.Add(StallAfter)},

		{name: "issues", state: labelled, opened: []AttentionOpened{triage, review}},
		{name: "issue renamed", state: withItem(labelled, otherTitle), opened: []AttentionOpened{review}},
		{name: "label gone or issue closed", state: withItem(observedState(), triage), resolved: []AttentionKind{AttentionNeedsTriage}},
		{
			name: "triaged into a review", state: withItem(labelled, AttentionOpened{Kind: AttentionNeedsTriage, Issue: 3}),
			opened: []AttentionOpened{triage, review}, resolved: []AttentionKind{AttentionNeedsTriage},
		},
		{name: "issue, backlog not read yet", state: withItem(resumed(observedState()), triage)},

		{name: "unreadable for a moment", state: unreadable, now: askedTime.Add(UnreadableAfter - 1)},
		{name: "unreadable", state: unreadable, now: askedTime.Add(UnreadableAfter), opened: []AttentionOpened{lost}},
		{
			name: "unreadable, for another reason", now: askedTime.Add(time.Hour),
			state: withItem(unreadable, AttentionOpened{Kind: AttentionUnreadable, Since: askedTime, Text: "other"}),
		},
		{name: "readable again", state: withItem(workerState(PhaseWorking), lost), resolved: []AttentionKind{AttentionUnreadable}},
		{
			name: "unreadable with no worker to watch", now: askedTime.Add(time.Hour),
			state:    withItem(changeWorker(unreadable, func(w *Worker) { w.Phase = PhaseFinished }), lost),
			resolved: []AttentionKind{AttentionUnreadable},
		},
		{name: "nothing new of a worker that cannot be read", state: blind(idle), now: finishTime},
		{
			name:  "open item of a worker that cannot be read",
			state: withItem(blind(asking(BlockedOnPermission, "ls")), permission), now: finishTime,
		},
		{
			name: "a result is read all the same", state: withItem(blind(workerState(PhaseFinished)), permission), now: finishTime,
			resolved: []AttentionKind{AttentionPermission},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.now.IsZero() {
				tt.now = askedTime
			}

			opened, resolved := AttentionChanges(&tt.state, tt.now)

			var kinds []AttentionKind

			for _, r := range resolved {
				assert.Equal(t, uint64(5), r.ID)
				assert.Equal(t, tt.state.Attention[0].Issue, r.Issue)

				kinds = append(kinds, r.Kind)
			}

			assert.Equal(t, tt.opened, opened)
			assert.Equal(t, tt.resolved, kinds)

			// Once they are recorded, nothing is left to do.
			s := tt.state
			seq := uint64(100)
			apply := func(typ EventType, payload any) {
				raw, err := json.Marshal(payload)
				require.NoError(t, err)

				seq++
				s, _, err = Reduce(s, event(seq, typ, tt.now, string(raw)))
				require.NoError(t, err)
			}

			for _, r := range resolved {
				apply(EventAttentionResolved, r)
			}

			for _, o := range opened {
				apply(EventAttentionOpened, o)
			}

			opened, resolved = AttentionChanges(&s, tt.now)
			assert.Empty(t, opened)
			assert.Empty(t, resolved)
		})
	}
}

func TestReduce_AttentionEvents(t *testing.T) {
	open := withItem(workerState(PhaseWorking), AttentionOpened{Kind: AttentionNeedsTriage, Issue: 2})
	unreadable := failing(open, CallAgents, startTime)

	tests := []struct {
		check   func(t *testing.T, s State)
		name    string
		typ     EventType
		payload string
		wantErr string
		in      State
	}{
		{
			name: "opened", in: open, typ: EventAttentionOpened, payload: `{"kind":"stalled","issue":1,"worker":"aaaa0001"}`,
			check: func(t *testing.T, s State) {
				t.Helper()
				require.Len(t, s.Attention, 2)
				assert.Equal(t, Attention{
					ID: 9, OpenedAt: finishTime, AttentionOpened: AttentionOpened{Kind: AttentionStalled, Issue: 1, Worker: "aaaa0001"},
				}, s.Attention[1])
			},
		},
		{name: "opened twice", in: open, typ: EventAttentionOpened, payload: `{"kind":"needs_triage","issue":2}`, wantErr: "already open"},
		{name: "unknown kind", typ: EventAttentionOpened, payload: `{"kind":"x"}`, wantErr: `unknown kind "x"`},
		{name: "bad item", typ: EventAttentionOpened, payload: `{"kind":1}`, wantErr: "bad payload"},
		{
			name: "resolved", in: open, typ: EventAttentionResolved, payload: `{"id":5}`,
			check: func(t *testing.T, s State) { t.Helper(); assert.Nil(t, s.Attention) },
		},
		{name: "resolved but not open", in: open, typ: EventAttentionResolved, payload: `{"id":6}`, wantErr: "item 6 is not open"},
		{name: "bad id", in: open, typ: EventAttentionResolved, payload: `{"id":"x"}`, wantErr: "bad payload"},
		{
			name: "unreadable", in: open, typ: EventWorkersUnreadable, payload: `{"reason":"why"}`,
			check: func(t *testing.T, s State) {
				t.Helper()
				assert.Equal(t, map[string]Degradation{
					CallAgents: {Since: finishTime, Provider: ProviderAgent, Call: CallAgents, Error: "why", Failures: 1},
				}, s.Degraded)
			},
		},
		{
			name: "unreadable twice", in: unreadable, typ: EventWorkersUnreadable, payload: `{"reason":"other"}`,
			check: func(t *testing.T, s State) {
				t.Helper()
				assert.Equal(t, Degradation{Since: startTime, Provider: ProviderAgent, Call: CallAgents, Error: "other", Failures: 2},
					s.Degraded[CallAgents])
			},
		},
		{name: "bad reason", in: open, typ: EventWorkersUnreadable, payload: `{"reason":1}`, wantErr: "bad payload"},
		{
			name: "readable", in: unreadable, typ: EventWorkersReadable, payload: `{}`,
			check: func(t *testing.T, s State) { t.Helper(); assert.Nil(t, s.Degraded) },
		},
		{name: "readable already", in: open, typ: EventWorkersReadable, payload: `{}`, wantErr: `"claude agents" is not failing`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, cmds, err := Reduce(tt.in, event(9, tt.typ, finishTime, tt.payload))
			if tt.wantErr != "" {
				require.ErrorIs(t, err, ErrInvalidEvent)
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Empty(t, cmds)
			tt.check(t, s)
		})
	}

	assert.Len(t, open.Attention, 1, "the input is not changed")
}

// What a prompt asks can show up after the prompt did.
func TestReduce_AttentionNamed(t *testing.T) {
	item := AttentionOpened{Kind: AttentionPermission, Issue: 1, Worker: "aaaa0001", Since: askedTime}
	open := withItem(asking(BlockedOnPermission, ""), item)
	observe := func(s State, on BlockedOn, at time.Time) State {
		raw, err := json.Marshal(WorkerObserved{Issue: 1, ID: "aaaa0001", State: WorkerBlocked, BlockedOn: on, AskedAt: at, Ask: "ls"})
		require.NoError(t, err)

		s, _, err = Reduce(s, event(9, EventWorkerObserved, finishTime, string(raw)))
		require.NoError(t, err)

		return s
	}

	s := observe(open, BlockedOnPermission, askedTime)
	assert.Equal(t, "ls", s.Attention[0].Text)
	assert.Empty(t, open.Attention[0].Text, "the input is not changed")

	opened, resolved := AttentionChanges(&s, finishTime)
	assert.Empty(t, opened)
	assert.Empty(t, resolved)

	s = observe(open, BlockedOnPermission, finishTime)
	assert.Empty(t, s.Attention[0].Text, "a later prompt")

	s = observe(open, BlockedOnDialog, askedTime)
	assert.Empty(t, s.Attention[0].Text, "a dialog")
}

func TestIdle(t *testing.T) {
	s := changeWorker(workerState(PhaseIdle), func(w *Worker) { w.Since = startTime.Add(time.Second) })
	assert.True(t, IdleUnchecked(&s))
	assert.True(t, IdleWithoutPR(&s))

	s.Backlog.ObservedAt = startTime.Add(time.Second)
	s.Backlog.Tasks = map[int]TaskObserved{1: {Number: 1, ClosingPRs: []PullRef{{Number: 9, Open: true}}}}
	assert.False(t, IdleUnchecked(&s))
	assert.False(t, IdleWithoutPR(&s))

	s = workerState(PhaseWorking)
	assert.False(t, IdleUnchecked(&s))
	assert.False(t, IdleWithoutPR(&s))
}

// A pull request whose checks wait for a person is one item, resolved once the verdict moves on, and no fix is used.
func TestAttentionChanges_CINeedsUser(t *testing.T) {
	s := merging(t)

	assert.Empty(t, s.sees(0, needsUser))
	assert.Equal(t, Verdict{Kind: VerdictPending, Wait: WaitApproval, Detail: "test"}, s.state.Workers[1].Gate)
	assert.False(t, s.state.Workers[1].Fix.Wanted)

	want := AttentionOpened{Kind: AttentionCINeedsUser, Issue: 1, Text: "https://x/1: test"}

	opened, resolved := AttentionChanges(&s.state, startTime)
	assert.Equal(t, []AttentionOpened{want}, opened)
	assert.Empty(t, resolved)

	s.do(0, EventAttentionOpened, want)

	opened, resolved = AttentionChanges(&s.state, startTime.Add(time.Hour))
	assert.Empty(t, opened, "one item for as long as the wait lasts")
	assert.Empty(t, resolved)

	t.Run("the checks pass", func(t *testing.T) {
		next := *s
		next.state = s.state

		assert.Equal(t, merge, next.sees(time.Minute, nil))

		opened, resolved := AttentionChanges(&next.state, startTime.Add(time.Minute))
		assert.Empty(t, opened)
		assert.Len(t, resolved, 1)
		assert.Equal(t, AttentionCINeedsUser, resolved[0].Kind)
	})

	t.Run("the checks fail", func(t *testing.T) {
		next := *s
		next.state = s.state

		assert.Equal(t, []string{"send_fix/1/1"}, next.sees(time.Minute, red), "the first attempt, none was used")

		_, resolved := AttentionChanges(&next.state, startTime.Add(time.Minute))
		assert.Len(t, resolved, 1)
	})
}
