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
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/store"
)

// scene is a run of o/r with one worker, for issue 7, in which a look at the worker takes some minutes of a fake clock.
type scene struct {
	// Forge is nil, as nothing is merged.
	core.Forge
	now time.Time
	// sendErr is what sending an answer leads to.
	sendErr error
	// looks are what the looks at the worker see, in order. After the last one the worker stops with a result.
	looks []look
	// backlogErr, when set, is what the read of the backlog with this number, from 1, fails with, nil for none.
	backlogErr func(read int) error
	// results, when set, are the results that a read of the notes alone finds.
	results func() []core.WorkerFinished
	// backlogs are the reads of the backlog; the last one stays.
	backlogs [][]core.TaskObserved
	// readAt are the times of the reads of the backlog.
	readAt []time.Time
	// sent are the answers the worker got.
	sent []core.SendMessage
	// requests are handed over once the attention item they are for is open, or at once when it is 0.
	requests []core.AnswerRequest
	// step is how long a look at the worker takes, a minute when zero.
	step    time.Duration
	looked  int
	reads   int
	started bool
}

// look is what one look at the worker sees.
type look struct {
	err error
	// before, when set, is called first.
	before func()
	seen   core.WorkerObserved
}

func (s *scene) Now() time.Time { return s.now }

func (s *scene) ReadBacklog(context.Context, string, string, int) (core.BacklogRead, error) {
	tasks := []core.TaskObserved{{Number: 7, Title: "Seven"}}
	if len(s.backlogs) > 0 {
		tasks = s.backlogs[min(s.reads, len(s.backlogs)-1)]
	}

	s.reads++
	s.readAt = append(s.readAt, s.now)

	if s.backlogErr != nil {
		if err := s.backlogErr(s.reads); err != nil {
			return core.BacklogRead{}, err
		}
	}

	read := core.BacklogRead{Tasks: tasks, Backlog: core.BacklogObserved{Repo: "o/r", Viewer: "me"}}
	for i := range tasks {
		read.Backlog.Tasks = append(read.Backlog.Tasks, tasks[i].Number)
	}

	read.Backlog.OpenIssues = read.Backlog.Tasks

	return read, nil
}

func (s *scene) StartWorker( //nolint:gocritic // hugeParam: the signature is core.Runtime's
	_ context.Context, cmd core.StartWorker,
) (core.WorkerRef, error) {
	if cmd.Issue != 7 || s.started {
		return core.WorkerRef{}, fmt.Errorf("issue #%d must not be started", cmd.Issue)
	}

	s.started = true

	return core.WorkerRef{ID: testID}, nil
}

func (*scene) FindWorker(context.Context, core.FindWorker) (core.WorkerRef, bool, error) {
	return core.WorkerRef{}, false, errors.New("not used")
}

func (s *scene) ObserveWorkers(context.Context, []core.Worker) ([]core.Observation, error) {
	step := s.step
	if step == 0 {
		step = time.Minute
	}

	s.now = s.now.Add(step)
	s.looked++

	if s.looked > len(s.looks) {
		return []core.Observation{{Finished: &core.WorkerFinished{Issue: 7, ID: testID, Status: core.ResultStopped, Reason: "enough"}}}, nil
	}

	l := &s.looks[s.looked-1]
	if l.before != nil {
		l.before()
	}

	if l.err != nil {
		return nil, l.err
	}

	l.seen.Issue, l.seen.ID = 7, testID

	return []core.Observation{{Observed: l.seen}}, nil
}

// ReadResults reads the result that results tells, none when it is nil.
func (s *scene) ReadResults(context.Context, []core.Worker) ([]core.WorkerFinished, error) {
	if s.results == nil {
		return nil, nil
	}

	return s.results(), nil
}

func (*scene) KeepNotes(context.Context, core.KeepNotes) (core.NotesKept, error) {
	return core.NotesKept{Outcome: core.NotesNone}, nil
}

func (*scene) RemoveWorker(context.Context, core.RemoveWorker) error { return nil }

func (s *scene) SendMessage(_ context.Context, cmd core.SendMessage) error { //nolint:gocritic // hugeParam: the signature is core.Runtime's
	s.sent = append(s.sent, cmd)

	return s.sendErr
}

func (*scene) PrepareFix(context.Context, core.PrepareFix) (string, error) { return "", nil }

func (*scene) SendFix(context.Context, core.DeliverFix) error { return nil }

func (*scene) PullRequestState(context.Context, string, string) (core.PullRequestState, error) {
	return core.PullRequestMerged, nil
}

func (s *scene) Take(context.Context) ([]core.AnswerRequest, error) {
	if s.looked == 0 || len(s.requests) == 0 {
		return nil, nil
	}

	r := s.requests[0]
	s.requests = s.requests[1:]

	return []core.AnswerRequest{r}, nil
}

// config is the configuration of an engine in the scene.
func (s *scene) config(log core.Store) Config {
	return Config{
		Store: log, Tracker: s, Runtime: s, Forge: s, Clock: s, Answers: s, Hints: claude.Hints{}, AnswerInterval: time.Hour,
		PollInterval: time.Millisecond, PullRequestInterval: time.Nanosecond, BacklogInterval: time.Nanosecond,
	}
}

// marks returns the events of s about attention and answers: "+kind" for an item that was opened, "-kind" for one that
// was resolved, and the type of the others.
func marks(t *testing.T, s core.Store) []string {
	t.Helper()

	events, err := s.ReadFrom(t.Context(), 0)
	require.NoError(t, err)

	var (
		out   []string
		state core.State
	)

	for _, e := range events {
		state, _, err = core.Reduce(state, e)
		require.NoError(t, err)

		var p struct {
			Kind string `json:"kind"`
		}

		require.NoError(t, json.Unmarshal(e.Payload, &p))

		switch e.Type {
		case core.EventAttentionOpened:
			out = append(out, "+"+p.Kind)
		case core.EventAttentionResolved:
			out = append(out, "-"+p.Kind)
		case core.EventAnswerGiven, core.EventAnswerDelivered, core.EventAnswerFailed, core.EventAnswerRefused,
			core.EventProviderDegraded, core.EventProviderRecovered:
			out = append(out, string(e.Type))
		default:
		}
	}

	return out
}

// asksAt is a worker that waits for the same permission while its transcript was last written to after d.
func asksAt(d time.Duration) core.WorkerObserved {
	o := asks(core.BlockedOnPermission, "approve Bash: ls")
	o.AskedAt = startTime.Add(d)

	return o
}

// sees returns n looks that all see o.
func sees(n int, o core.WorkerObserved) []look { //nolint:gocritic // hugeParam: called with literals
	looks := make([]look, n)
	for i := range looks {
		looks[i].seen = o
	}

	return looks
}

// fails returns n looks at which no worker's state can be read.
func fails(n int) []look {
	looks := make([]look, n)
	for i := range looks {
		looks[i].err = fmt.Errorf("%w: no login", core.ErrWorkersUnreadable)
	}

	return looks
}

// degradedTimes returns n marks of failed calls.
func degradedTimes(n int) []string {
	return slices.Repeat([]string{string(core.EventProviderDegraded)}, n)
}

func join(looks ...[]look) []look {
	var all []look
	for _, l := range looks {
		all = append(all, l...)
	}

	return all
}

var (
	working = core.WorkerObserved{State: core.WorkerWorking}
	idle    = core.WorkerObserved{State: core.WorkerIdle}
)

// asks returns a worker blocked on what it asks in text, asked at startTime.
func asks(on core.BlockedOn, text string) core.WorkerObserved {
	return core.WorkerObserved{State: core.WorkerBlocked, BlockedOn: on, AskedAt: startTime, Ask: text}
}

func TestEngine_Run_Attention(t *testing.T) {
	seven := core.TaskObserved{Number: 7, Title: "Seven"}
	withPR := core.TaskObserved{Number: 7, Title: "Seven", ClosingPRs: []core.PullRef{{Number: 9, Open: true}}}
	labelled := func(n int, label string) core.TaskObserved {
		return core.TaskObserved{Number: n, Title: "Other", Labels: []string{label}}
	}

	// The pull request is opened while the worker works and merged once the worker is done.
	opened := make([][]core.TaskObserved, 0, 42)
	opened = append(opened, []core.TaskObserved{seven})

	for range 40 {
		opened = append(opened, []core.TaskObserved{withPR})
	}

	opened = append(opened, []core.TaskObserved{seven})

	tests := []struct {
		name     string
		looks    []look
		backlogs [][]core.TaskObserved
		want     []string
	}{
		{name: "nothing", looks: sees(40, working)},
		{
			name:  "permission, resolved as the worker moves on",
			looks: join(sees(3, asks(core.BlockedOnPermission, "approve Bash: ls")), sees(1, working)),
			want:  []string{"+permission", "-permission"},
		},
		{
			// The second prompt shows up before the next look, and the main transcript has no new message.
			name: "two prompts of a subagent in a row",
			looks: join(sees(2, asks(core.BlockedOnPermission, "approve Bash: ls")),
				sees(2, asks(core.BlockedOnPermission, "approve Bash: rm x"))),
			want: []string{"+permission", "-permission", "+permission", "-permission"},
		},
		{
			name:  "prompt of a subagent while the main session goes on writing",
			looks: join(sees(1, asksAt(0)), sees(1, asksAt(time.Minute)), sees(1, asksAt(2*time.Minute)), sees(1, working)),
			want:  []string{"+permission", "-permission"},
		},
		{
			name: "prompt whose text shows up late, then another one at the same time",
			looks: join(sees(1, asks(core.BlockedOnPermission, "")), sees(2, asks(core.BlockedOnPermission, "approve Bash: ls")),
				sees(1, asks(core.BlockedOnPermission, "approve Bash: rm x"))),
			want: []string{"+permission", "-permission", "+permission", "-permission"},
		},
		{
			name: "question, resolved by the result", looks: sees(30, asks(core.BlockedOnQuestion, "A or B?")),
			want: []string{"+question", "-question"},
		},
		{
			name: "dialog", looks: join(sees(1, asks(core.BlockedOnDialog, "A or B?")), sees(1, working)),
			want: []string{"+dialog", "-dialog"},
		},
		{name: "idle for a while", looks: join(sees(19, idle), sees(1, working))},
		{name: "stalled", looks: join(sees(25, idle), sees(1, working)), want: []string{"+stalled", "-stalled"}},
		{
			name:  "not found by a look just when it would be stalled, and then ended",
			looks: join(sees(20, idle), sees(2, core.WorkerObserved{State: core.WorkerEnded, EndState: core.EndGone})),
		},
		{
			name: "idle twice, stalled once", looks: join(sees(15, idle), sees(1, working), sees(15, idle), sees(1, working)),
		},
		{
			name: "idle with an open pull request, at once and never stalled", looks: join(sees(30, idle), sees(1, working)),
			backlogs: opened, want: []string{"+no_result", "-no_result"},
		},
		{
			name: "issues, until the label goes or the issue is closed", looks: sees(3, working),
			backlogs: [][]core.TaskObserved{
				{seven, labelled(8, "needs-triage"), labelled(9, "needs-review")},
				{seven, labelled(8, "other"), labelled(9, "needs-review")},
				{seven},
			},
			// Issue 8 is ready then, but the only slot is taken.
			want: []string{"+needs_triage", "+needs_review", "-needs_triage", "-needs_review"},
		},
		{
			name: "workers unreadable for a moment", looks: join(sees(1, working), fails(4), sees(1, working)),
			want: slices.Concat(degradedTimes(4), []string{"provider_recovered"}),
		},
		{
			name: "workers unreadable", looks: join(sees(1, working), fails(8), sees(1, working)),
			want: slices.Concat(degradedTimes(6), []string{"+workers_unreadable"}, degradedTimes(2),
				[]string{"provider_recovered", "-workers_unreadable"}),
		},
		{
			name: "a prompt stays open while nothing can be read", looks: join(sees(1, asks(core.BlockedOnPermission, "x")), fails(2),
				sees(1, asks(core.BlockedOnPermission, "x"))),
			want: slices.Concat([]string{"+permission"}, degradedTimes(2), []string{"provider_recovered", "-permission"}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &scene{now: startTime, looks: tt.looks, backlogs: tt.backlogs}
			log := store.NewMemory(s)

			require.NoError(t, New(s.config(log)).Run(t.Context(), testConfig()))
			assert.Equal(t, tt.want, marks(t, log))
		})
	}
}

// An item that is open when muster stops is the same one when the run is resumed, so it is not announced again.
func TestEngine_Run_AttentionResumed(t *testing.T) {
	triage := []core.TaskObserved{{Number: 7, Title: "Seven"}, {Number: 8, Title: "Eight", Labels: []string{"needs-triage"}}}
	ctx, cancel := context.WithCancel(t.Context())
	s := &scene{now: startTime, backlogs: [][]core.TaskObserved{triage}}
	s.looks = join(sees(2, asks(core.BlockedOnPermission, "x")), []look{{seen: asks(core.BlockedOnPermission, "x"), before: cancel}},
		sees(2, asks(core.BlockedOnPermission, "x")))
	log := store.NewMemory(s)

	require.NoError(t, New(s.config(log)).Run(ctx, testConfig()))
	require.Equal(t, []string{"+needs_triage", "+permission"}, marks(t, log))

	s.now = s.now.Add(time.Hour)

	require.NoError(t, New(s.config(log)).Run(t.Context(), testConfig()))
	assert.Equal(t, []string{"+needs_triage", "+permission", "-permission"}, marks(t, log))
}

// A worker that was idle before the pause may have gone on since: it is not called stalled before it is looked at.
func TestEngine_Run_NotStalledBeforeLook(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := &scene{now: startTime, looks: join(sees(2, idle), []look{{seen: idle, before: cancel}}, sees(2, working))}
	log := store.NewMemory(s)

	require.NoError(t, New(s.config(log)).Run(ctx, testConfig()))

	s.now = s.now.Add(time.Hour)

	require.NoError(t, New(s.config(log)).Run(t.Context(), testConfig()))
	assert.Empty(t, marks(t, log))
}

// The time between two runs of muster counts neither as idle nor as unreadable, and an item that is open stays the same.
func TestEngine_Run_AttentionPause(t *testing.T) {
	unreadable := join(sees(1, working), fails(2))

	tests := []struct {
		name   string
		before []look
		after  []look
		want   []string
	}{
		{name: "idle", before: sees(2, idle), after: join(sees(10, idle), sees(1, working))},
		{
			name: "idle for long after", before: sees(2, idle), after: join(sees(25, idle), sees(1, working)),
			want: []string{"+stalled", "-stalled"},
		},
		{name: "stalled before", before: sees(25, idle), after: join(sees(25, idle), sees(1, working)), want: []string{"+stalled", "-stalled"}},
		{
			// The failure that the pause cut short is not one.
			name: "unreadable", before: unreadable, after: join(fails(2), sees(1, working)),
			want: slices.Concat(degradedTimes(4), []string{"provider_recovered"}),
		},
		{
			name: "unreadable for long before", before: join(sees(1, working), fails(8)), after: join(fails(2), sees(1, working)),
			want: slices.Concat(degradedTimes(6), []string{"+workers_unreadable"}, degradedTimes(4),
				[]string{"provider_recovered", "-workers_unreadable"}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			last := tt.before[len(tt.before)-1]
			last.before = cancel
			s := &scene{now: startTime, looks: join(tt.before, []look{last}, tt.after)}
			log := store.NewMemory(s)

			require.NoError(t, New(s.config(log)).Run(ctx, testConfig()))

			s.now = s.now.Add(time.Hour)

			require.NoError(t, New(s.config(log)).Run(t.Context(), testConfig()))
			assert.Equal(t, tt.want, marks(t, log))
		})
	}
}

func TestEngine_Run_Answers(t *testing.T) {
	question := asks(core.BlockedOnQuestion, "A or B?")

	// itemOf is the ID of the first item in these runs: run_started, task_observed, backlog_observed, worker_starting,
	// worker_started and worker_observed come before it.
	const itemOf = 7

	tests := []struct {
		name     string
		sendErr  error
		refused  string // in the reason of the first refusal
		looks    []look
		requests []core.AnswerRequest
		want     []string
		sent     int
	}{
		{
			name: "delivered", looks: join(sees(3, question), sees(2, working)), sent: 1,
			requests: []core.AnswerRequest{{ID: "r1", Issue: 7, Item: itemOf, Text: "A"}},
			want:     []string{"+question", "answer_given", "answer_delivered", "-question"},
		},
		{
			name: "still blocked 10 minutes later", looks: join(sees(20, question), sees(1, working)), sent: 1,
			requests: []core.AnswerRequest{{ID: "r1", Issue: 7, Item: itemOf, Text: "A"}},
			want: []string{
				"+question", "answer_given", "answer_delivered", "-question", "+still_blocked", "-still_blocked",
			},
		},
		{
			name: "second answer", looks: join(sees(5, question), sees(1, working)), sent: 1, refused: "was answered already",
			requests: []core.AnswerRequest{{ID: "r1", Issue: 7, Item: itemOf, Text: "A"}, {ID: "r2", Issue: 7, Item: itemOf, Text: "B"}},
			want:     []string{"+question", "answer_given", "answer_delivered", "-question", "answer_refused"},
		},
		{
			name: "not delivered, so the question stays", looks: join(sees(5, question), sees(1, working)), sent: 1,
			sendErr: errors.New("copied"), refused: "claude attach aaaa0001 and paste it: A",
			requests: []core.AnswerRequest{{ID: "r1", Issue: 7, Item: itemOf, Text: "A"}, {ID: "r2", Issue: 7, Item: itemOf, Text: "B"}},
			want:     []string{"+question", "answer_given", "answer_failed", "answer_refused", "-question"},
		},
		{
			name: "not sent, so it can be answered again", looks: join(sees(5, question), sees(1, working)), sent: 2,
			sendErr:  fmt.Errorf("%w: no", core.ErrNotSent),
			requests: []core.AnswerRequest{{ID: "r1", Issue: 7, Item: itemOf, Text: "A"}, {ID: "r2", Issue: 7, Item: itemOf, Text: "A"}},
			want:     []string{"+question", "answer_given", "answer_failed", "answer_given", "answer_failed", "-question"},
		},
		{
			name: "another question by now", refused: "C or D?",
			looks:    join(sees(1, question), sees(3, asks(core.BlockedOnQuestion, "C or D?")), sees(1, working)),
			requests: []core.AnswerRequest{{ID: "r1", Issue: 7, Item: itemOf, Text: "A"}},
			want:     []string{"+question", "-question", "+question", "answer_refused", "-question"},
		},
		{
			name: "permission", looks: join(sees(3, asks(core.BlockedOnPermission, "x")), sees(1, working)), refused: "never gives",
			requests: []core.AnswerRequest{{ID: "r1", Issue: 7, Item: itemOf, Text: "yes"}},
			want:     []string{"+permission", "answer_refused", "-permission"},
		},
		{
			name: "working", looks: sees(3, working), requests: []core.AnswerRequest{{ID: "r1", Issue: 7, Text: "A"}},
			want: []string{"answer_refused"}, refused: "asks no question",
		},
		{
			name: "state unreadable", looks: join(sees(1, question), fails(1), sees(2, working)), refused: "cannot be read",
			requests: []core.AnswerRequest{{ID: "r1", Issue: 7, Item: itemOf, Text: "A"}},
			want:     []string{"+question", "answer_refused", "-question"},
		},
		{
			name: "finished", looks: sees(1, question), refused: "reached its end",
			requests: []core.AnswerRequest{{ID: "r1", Issue: 7, Item: itemOf, Text: "A"}},
			want:     []string{"+question", "answer_refused", "-question"},
		},
		{
			name: "no worker", looks: sees(2, working), requests: []core.AnswerRequest{{ID: "r1", Issue: 99, Text: "A"}},
			want: []string{"answer_refused"}, refused: "no worker",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &scene{now: startTime, looks: tt.looks, requests: tt.requests, sendErr: tt.sendErr}
			log := store.NewMemory(s)

			require.NoError(t, New(s.config(log)).Run(t.Context(), testConfig()))
			assert.Equal(t, tt.want, marks(t, log))
			assert.Len(t, s.sent, tt.sent)

			for _, cmd := range s.sent {
				assert.Equal(t, core.SendMessage{Issue: 7, ID: testID, Worktree: "issue-7", AskedAt: startTime, Text: "A"}, cmd)
			}

			events, err := log.ReadFrom(t.Context(), 0)
			require.NoError(t, err)

			for _, e := range events {
				if e.Type == core.EventAnswerRefused {
					assert.Contains(t, string(e.Payload), tt.refused)

					return
				}
			}

			assert.Empty(t, tt.refused)
		})
	}
}

// The user does not wait for the next round.
func TestEngine_Run_AnswerBetweenRounds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	s := &scene{now: startTime, looks: sees(9, asks(core.BlockedOnQuestion, "A or B?"))}
	cfg := s.config(store.NewMemory(s))
	cfg.PollInterval, cfg.AnswerInterval = time.Hour, time.Millisecond
	rounds := 0
	cfg.OnEvent = func(e core.Event, _ *core.State) {
		switch e.Type {
		case core.EventBacklogObserved:
			rounds++
		case core.EventWorkerStarted:
			// The worker is looked at in the next round, which is an hour away, or for an answer.
			s.looked, s.requests = 1, []core.AnswerRequest{{ID: "r1", Issue: 7, Text: "A"}}
		case core.EventAnswerRefused:
			cancel()
		default:
		}
	}

	require.NoError(t, New(cfg).Run(ctx, testConfig()))
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	assert.Equal(t, 1, rounds)
}

// interrupted returns a log of a run that was interrupted while the worker of issue 7 was as in looks.
func interrupted(t *testing.T, s *scene, looks []look) core.Store {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	s.now = startTime

	s.looks = append(slices.Clone(looks), look{seen: looks[len(looks)-1].seen, before: cancel})
	log := store.NewMemory(s)

	require.NoError(t, New(s.config(log)).Run(ctx, testConfig()))

	s.looked = 0

	return log
}

func TestEngine_Answer_NotSent(t *testing.T) {
	question := asks(core.BlockedOnQuestion, "A or B?")
	s := &scene{sendErr: fmt.Errorf("%w: claude stop failed", core.ErrNotSent)}
	log := interrupted(t, s, sees(2, question))
	s.looks = sees(3, question)

	r := core.AnswerRequest{ID: "r1", Issue: 7, Item: 7, Text: "A"}
	err := New(Config{Store: log, Runtime: s, Clock: s, Hints: claude.Hints{}}).Answer(t.Context(), r)

	var notSent *NotSentError

	require.ErrorAs(t, err, &notSent)
	require.ErrorContains(t, err, "nothing was sent to the worker: claude stop failed\nThe question is still open")

	s.sendErr = nil

	require.NoError(t, New(Config{Store: log, Runtime: s, Clock: s, Hints: claude.Hints{}}).Answer(t.Context(), r))
	assert.Len(t, s.sent, 2)
}

func TestEngine_Answer(t *testing.T) {
	question := asks(core.BlockedOnQuestion, "A or B?")

	tests := []struct {
		name    string
		sendErr error
		wantErr string
		before  core.WorkerObserved // in the log
		now     []look
		want    []string // after what the run recorded
		item    bool     // the user saw the open question
		sent    int
	}{
		{
			name: "delivered", before: question, now: sees(1, question), item: true, sent: 1,
			want: []string{"answer_given", "answer_delivered", "-question"},
		},
		{
			name: "not delivered", before: question, now: sees(1, question), item: true, sent: 1, sendErr: errors.New("copied"),
			wantErr: "the answer was not delivered to worker aaaa0001: copied", want: []string{"answer_given", "answer_failed"},
		},
		{
			name: "question not seen yet", before: working, now: sees(1, question), wantErr: "A or B?", want: []string{"+question"},
		},
		{
			name: "permission", before: asks(core.BlockedOnPermission, "x"), now: sees(1, asks(core.BlockedOnPermission, "x")),
			wantErr: "claude attach aaaa0001",
		},
		{name: "went on", before: question, now: sees(1, working), item: true, wantErr: "asks no question now", want: []string{"-question"}},
		{name: "finished, which the run reports", before: question, item: true, wantErr: "reached its end"},
		{
			name: "gone", before: question, now: sees(1, core.WorkerObserved{State: core.WorkerEnded, EndState: core.EndGone}), item: true,
			wantErr: "not listed right now, try again",
		},
		{
			name: "stopped", before: question, now: sees(1, core.WorkerObserved{State: core.WorkerEnded, EndState: core.EndStopped}), item: true,
			wantErr: "reached its end",
		},
		{name: "state unreadable", before: question, now: fails(1), item: true, wantErr: "no login"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &scene{sendErr: tt.sendErr}
			log := interrupted(t, s, sees(2, tt.before))
			before := marks(t, log)
			s.looks = tt.now

			r := core.AnswerRequest{ID: "r1", Issue: 7, Text: "A"}
			if tt.item {
				r.Item = 7
			}

			err := New(Config{Store: log, Runtime: s, Clock: s, Hints: claude.Hints{}}).Answer(t.Context(), r)
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}

			var failed *NotDeliveredError

			assert.Equal(t, tt.sendErr != nil, errors.As(err, &failed))
			assert.Equal(t, tt.want, append([]string(nil), marks(t, log)[len(before):]...))
			assert.Len(t, s.sent, tt.sent)

			if tt.sent > 0 {
				s.looks = append(s.looks, s.looks[0], s.looks[0])

				var refused *core.AnswerRefusedError

				require.ErrorAs(t, New(Config{Store: log, Runtime: s, Clock: s, Hints: claude.Hints{}}).Answer(t.Context(), r), &refused)
				assert.Contains(t, refused.Error(), "was answered")
				assert.Len(t, s.sent, tt.sent, "a question is answered once")
			}
		})
	}
}
