package core

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReduce_AnswerEvents(t *testing.T) {
	const given = `{"issue":1,"id":"aaaa0001","text":"a","request":"r"}`

	question := asking(BlockedOnQuestion, "A?")
	answer := Answer{AskedAt: askedTime, GivenAt: finishTime, Ask: "A?", Text: "a"}
	with := func(change func(a *Answer)) State {
		return changeWorker(question, func(w *Worker) {
			a := answer
			change(&a)
			w.Answer = &a
		})
	}
	sent := with(func(*Answer) {})
	delivered := with(func(a *Answer) { a.DeliveredAt = finishTime })
	failed := with(func(a *Answer) { a.Failure = "no" })
	notRunning := question
	notRunning.Run.Finished = true

	tests := []struct {
		want    *Answer
		name    string
		typ     EventType
		payload string
		wantErr string
		in      State
		sends   bool
	}{
		{name: "given", in: question, typ: EventAnswerGiven, payload: given, want: &answer, sends: true},
		{name: "given while nobody runs muster", in: notRunning, typ: EventAnswerGiven, payload: given, want: &answer, sends: true},
		{name: "given twice", in: delivered, typ: EventAnswerGiven, payload: given, wantErr: "has an answer"},
		{name: "given after a failure", in: failed, typ: EventAnswerGiven, payload: given, wantErr: "has an answer"},
		{
			name: "next question", in: changeWorker(delivered, func(w *Worker) { w.Ask = "B?" }), typ: EventAnswerGiven, payload: given,
			want: &Answer{AskedAt: askedTime, GivenAt: finishTime, Ask: "B?", Text: "a"}, sends: true,
		},
		{name: "permission", in: asking(BlockedOnPermission, "ls"), typ: EventAnswerGiven, payload: given, wantErr: "asks no question"},
		{name: "dialog", in: asking(BlockedOnDialog, "A?"), typ: EventAnswerGiven, payload: given, wantErr: "asks no question"},
		{name: "working", in: workerState(PhaseWorking), typ: EventAnswerGiven, payload: given, wantErr: "asks no question"},
		{name: "finished", in: workerState(PhaseFinished), typ: EventAnswerGiven, payload: given, wantErr: "no active worker"},
		{name: "empty", in: question, typ: EventAnswerGiven, payload: `{"issue":1,"id":"aaaa0001"}`, wantErr: "empty answer"},
		{name: "bad payload", in: question, typ: EventAnswerGiven, payload: `{"issue":"x"}`, wantErr: "bad payload"},
		{
			name: "delivered", in: sent, typ: EventAnswerDelivered, payload: `{"issue":1,"id":"aaaa0001"}`,
			want: &Answer{AskedAt: askedTime, GivenAt: finishTime, DeliveredAt: finishTime, Ask: "A?", Text: "a"},
		},
		{
			name: "delivered twice", in: delivered, typ: EventAnswerDelivered, payload: `{"issue":1,"id":"aaaa0001"}`,
			wantErr: "no answer is on its way",
		},
		{
			name: "delivered without an answer", in: question, typ: EventAnswerDelivered, payload: `{"issue":1,"id":"aaaa0001"}`,
			wantErr: "no answer is on its way",
		},
		{
			name: "failed", in: sent, typ: EventAnswerFailed, payload: `{"issue":1,"id":"aaaa0001","reason":"no"}`,
			want: &Answer{AskedAt: askedTime, GivenAt: finishTime, Ask: "A?", Text: "a", Failure: "no"},
		},
		{name: "not sent", in: sent, typ: EventAnswerFailed, payload: `{"issue":1,"id":"aaaa0001","reason":"no","not_sent":true}`},
		{
			name: "not sent, no reason", in: sent, typ: EventAnswerFailed,
			payload: `{"issue":1,"id":"aaaa0001","not_sent":true}`, wantErr: "no reason",
		},
		{name: "failed without a reason", in: sent, typ: EventAnswerFailed, payload: `{"issue":1,"id":"aaaa0001"}`, wantErr: "no reason"},
		{
			name: "failed twice", in: failed, typ: EventAnswerFailed, payload: `{"issue":1,"id":"aaaa0001","reason":"no"}`,
			wantErr: "no answer is on its way",
		},
		{name: "other worker", in: sent, typ: EventAnswerFailed, payload: `{"issue":1,"id":"x","reason":"no"}`, wantErr: "no active worker"},
		{
			name: "refused changes nothing", in: sent, typ: EventAnswerRefused,
			payload: `{"issue":99,"request":"r","reason":"no"}`, want: sent.Workers[1].Answer,
		},
		{name: "bad refusal", in: sent, typ: EventAnswerRefused, payload: `{"issue":"x"}`, wantErr: "bad payload"},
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
			assert.Equal(t, tt.want, s.Workers[1].Answer)

			if !tt.sends {
				assert.Empty(t, cmds)

				return
			}

			require.Len(t, cmds, 1)
			assert.Equal(t, CommandSendMessage, cmds[0].Type)
			assert.Equal(t, "send_message/1/9", cmds[0].ID)

			var p SendMessage

			require.NoError(t, json.Unmarshal(cmds[0].Payload, &p))
			assert.Equal(t, SendMessage{Issue: 1, ID: "aaaa0001", Worktree: "issue-1", AskedAt: askedTime, Text: "a"}, p)
		})
	}

	assert.Equal(t, &answer, sent.Workers[1].Answer, "the input is not changed")
}

// The answer outlives the worker going on, so that a question that comes back is not answered twice.
func TestReduce_AnswerKept(t *testing.T) {
	answered := changeWorker(asking(BlockedOnQuestion, "A?"), func(w *Worker) {
		w.Answer = &Answer{AskedAt: askedTime, Ask: "A?", Text: "a", DeliveredAt: finishTime}
	})
	observe := func(s State, o WorkerObserved) State {
		o.Issue, o.ID = 1, "aaaa0001"
		raw, err := json.Marshal(&o)
		require.NoError(t, err)

		s, _, err = Reduce(s, event(9, EventWorkerObserved, finishTime, string(raw)))
		require.NoError(t, err)

		return s
	}

	s := observe(answered, WorkerObserved{State: WorkerWorking})
	require.NotNil(t, s.Workers[1].Answer)

	same := observe(s, WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnQuestion, AskedAt: askedTime, Ask: "A?"})
	assert.NotNil(t, same.Workers[1].Answer)

	next := observe(s, WorkerObserved{State: WorkerBlocked, BlockedOn: BlockedOnQuestion, AskedAt: finishTime, Ask: "A?"})
	assert.Nil(t, next.Workers[1].Answer, "asked again")
}

// An answer that was not sent leaves the question as it was before, but for the note that the session may be stopped.
func TestReduce_AnswerNotSent(t *testing.T) {
	const given = `{"issue":1,"id":"aaaa0001","text":"a"}`

	question := withItem(asking(BlockedOnQuestion, "A?"), AttentionOpened{
		Kind: AttentionQuestion, Issue: 1, Worker: "aaaa0001", Since: askedTime, Text: "A?",
	})
	apply := func(s State, typ EventType, payload string) State {
		s, _, err := Reduce(s, event(9, typ, finishTime, payload))
		require.NoError(t, err)

		return s
	}

	s := apply(apply(question, EventAnswerGiven, given), EventAnswerFailed, `{"issue":1,"id":"aaaa0001","reason":"no","not_sent":true}`)
	assert.Equal(t, "no", s.Workers[1].NotSent)
	require.NoError(t, CheckAnswer(&s, &AnswerRequest{Issue: 1, Item: 5, Text: "a"}, testHints{}))

	opened, resolved := AttentionChanges(&s, finishTime)
	assert.Empty(t, opened)
	assert.Empty(t, resolved)

	again := apply(s, EventAnswerGiven, given)
	assert.Empty(t, again.Workers[1].NotSent)

	for _, payload := range []string{
		`{"issue":1,"id":"aaaa0001","state":"working"}`,
		`{"issue":1,"id":"aaaa0001","state":"blocked","blocked_on":"question","asked_at":"2026-12-17T10:00:00Z","ask":"B?"}`,
	} {
		assert.Empty(t, apply(s, EventWorkerObserved, payload).Workers[1].NotSent, "the worker went on")
	}
}

// Nobody is sending an answer any more once another process goes on with the run.
func TestReduce_AnswerInterrupted(t *testing.T) {
	in := changeWorker(asking(BlockedOnQuestion, "A?"), func(w *Worker) {
		w.Answer = &Answer{AskedAt: askedTime, Ask: "A?", Text: "a"}
	})
	require.True(t, in.Workers[1].Answer.Sending())

	s, _, err := Reduce(in, event(9, EventRunResumed, finishTime, `{"config":{"repo":"o/r"}}`))
	require.NoError(t, err)
	assert.False(t, s.Workers[1].Answer.Sending())
	assert.True(t, s.Workers[1].Answer.Undelivered())
	assert.True(t, in.Workers[1].Answer.Sending(), "the input is not changed")
}

func TestCheckAnswer(t *testing.T) {
	question := withItem(asking(BlockedOnQuestion, "A?"), AttentionOpened{Kind: AttentionQuestion, Issue: 1, Text: "A?"})
	answered := func(delivered time.Time) State {
		return changeWorker(question, func(w *Worker) {
			w.Answer = &Answer{AskedAt: askedTime, GivenAt: finishTime, DeliveredAt: delivered, Ask: "A?", Text: "a"}
		})
	}

	tests := []struct {
		name  string
		want  string // empty when the answer may be given
		state State
		item  uint64
		issue int
	}{
		{name: "question", state: question, issue: 1, item: 5},
		{name: "no worker", state: question, issue: 2, want: "#2 has no worker in this run"},
		{name: "finished", state: workerState(PhaseFinished), issue: 1, want: "has reached its end"},
		{name: "permission", state: asking(BlockedOnPermission, "ls"), issue: 1, want: "which muster never gives: claude attach aaaa0001"},
		{name: "dialog", state: asking(BlockedOnDialog, "A?"), issue: 1, want: "which a message cannot answer: claude attach aaaa0001"},
		{name: "working", state: workerState(PhaseWorking), issue: 1, want: "asks no question now, its worker is working"},
		{name: "answered", state: answered(finishTime), issue: 1, item: 5, want: "was answered already"},
		{
			name: "answered, not delivered", state: answered(time.Time{}), issue: 1, item: 5,
			want: "(claude rm aaaa0001 gives the worker up): claude attach aaaa0001 and paste it: a",
		},
		{name: "question not seen", state: question, issue: 1, want: "asks something you may not have seen: A?"},
		{name: "another question", state: question, issue: 1, item: 4, want: "asks something you may not have seen: A?"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckAnswer(&tt.state, &AnswerRequest{Issue: tt.issue, Item: tt.item, Text: "a"}, testHints{})
			if tt.want == "" {
				require.NoError(t, err)

				return
			}

			var refused *AnswerRefusedError

			require.ErrorAs(t, err, &refused)
			assert.Contains(t, refused.Reason, tt.want)
		})
	}
}

// The refusals pass the hints the name of the worktree that the log records.
func TestCheckAnswer_Worktree(t *testing.T) {
	const attach = "attach aaaa0001 in issue-1"

	answered := func(delivered time.Time) State {
		return changeWorker(asking(BlockedOnQuestion, "A?"), func(w *Worker) {
			w.Answer = &Answer{AskedAt: askedTime, GivenAt: finishTime, DeliveredAt: delivered, Ask: "A?", Text: "a"}
		})
	}

	tests := []struct {
		name  string
		want  string
		state State
	}{
		{name: "permission", state: asking(BlockedOnPermission, "ls"), want: "which muster never gives: " + attach},
		{name: "dialog", state: asking(BlockedOnDialog, "A?"), want: "which a message cannot answer: " + attach},
		{name: "answered", state: answered(finishTime), want: "To add something: " + attach},
		{
			name: "answered, not delivered", state: answered(time.Time{}),
			want: "(remove aaaa0001 in issue-1 gives the worker up): " + attach + " and paste it: a",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := changeWorker(tt.state, func(w *Worker) { w.Worktree = "issue-1" })

			err := CheckAnswer(&s, &AnswerRequest{Issue: 1, Text: "b"}, worktreeHints{})

			require.ErrorContains(t, err, tt.want)
		})
	}
}
