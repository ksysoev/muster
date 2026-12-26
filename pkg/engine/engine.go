// Package engine runs the loop of a run: it records what the ports observe, lets core.Reduce decide and executes the
// commands that come back. It decides nothing itself, and everything it did can be replayed from the event log.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/observe"
)

// Default times between two looks.
const (
	// DefaultPollInterval is for the workers.
	DefaultPollInterval = 30 * time.Second
	// DefaultPullRequestInterval is for the pull requests that wait to be merged.
	DefaultPullRequestInterval = time.Minute
	// DefaultBacklogInterval is for the backlog, which is also read whenever core finds that it may have changed.
	DefaultBacklogInterval = 5 * time.Minute
	// DefaultAnswerInterval is for the answers that "muster answer" hands over, whose user waits.
	DefaultAnswerInterval = time.Second
)

// DefaultPullRequestsTimeout limits one look at all waiting pull requests, so that many of them, or a GitHub that hangs,
// do not keep the run from watching its workers.
const DefaultPullRequestsTimeout = time.Minute

// maxBacklogFailures is how many reads of the backlog may fail in a row before a run with nothing to watch gives up. As
// the time between two tries doubles from PollInterval, that is about a quarter of an hour by default: enough for a
// network that comes back.
const maxBacklogFailures = 7

// Config holds what an Engine needs.
type Config struct {
	// Store is the run's event log. It may hold an earlier part of the run, which is resumed then.
	Store core.Store
	// Tracker reads the backlog.
	Tracker core.Tracker
	// Runtime starts and observes the workers.
	Runtime core.Runtime
	// Forge reads the workers' pull requests and merges them.
	Forge core.Forge
	// Advisor judges the issues that wait for triage. Without it or TriageTracker the run triages none.
	Advisor core.Advisor
	// TriageTracker reads and changes the issues that are triaged.
	TriageTracker core.TriageTracker
	// Hints are the commands of the agent's program the user is told to type. It is required.
	Hints core.Hints
	// Clock tells how long something has needed the user, the system's time when nil. It must agree with the clock of
	// Store.
	Clock core.Clock
	// Answers holds the answers the user gives in another process. It is optional.
	Answers core.AnswerBox
	// OnEvent, when set, is called for every event the engine records, with the state after it. It is not called for
	// the events of earlier processes.
	OnEvent func(core.Event, *core.State)
	// OnBatch, when set, is called after each look and the commands that followed from it, when that recorded events, with
	// the state after them. It is not called for the events of earlier processes.
	OnBatch func(*core.State)
	// inline makes the calls that run beside the loop run in it instead, so that tests see one order of events.
	inline bool
	// PollInterval is the time between two looks at the workers, DefaultPollInterval when zero. The other intervals are
	// checked as often, so shorter ones have no effect. A call that failed is made again after PollInterval, and after
	// twice as long each time it fails again, up to core.MaxRetryDelay.
	PollInterval time.Duration
	// PullRequestInterval is the time between two looks at the waiting pull requests, DefaultPullRequestInterval when
	// zero.
	PullRequestInterval time.Duration
	// PullRequestsTimeout limits one look at all waiting pull requests, DefaultPullRequestsTimeout when zero. The next look
	// begins with those that were left.
	PullRequestsTimeout time.Duration
	// BacklogInterval is the longest time between two reads of the backlog, DefaultBacklogInterval when zero. While GitHub
	// has yet to close the issue of a merged pull request, while a worker is idle that may have opened one, and while a
	// verdict of a triage is still to be applied or to be seen, it is
	// PullRequestInterval if that is shorter.
	BacklogInterval time.Duration
	// AnswerInterval is the time between two looks for answers, DefaultAnswerInterval when zero.
	AnswerInterval time.Duration
}

// Engine executes one run. It is used for a single call of Run.
type Engine struct {
	// nextPullRequests is when the waiting pull requests are looked at again, zero for at once.
	nextPullRequests time.Time
	// nextBacklog is when the backlog is read again at the latest, zero for at once.
	nextBacklog time.Time
	// pending are the commands not executed yet, in order.
	pending []core.Command
	// verdicts are the verdicts of a triage that are to be applied, in order, without the one that is being applied.
	verdicts []core.ApplyVerdict
	// ended holds the issues whose worker the last look found ended.
	ended map[int]bool
	// jobCtx is the context of the calls that run beside the loop, canceled when work returns. It is nil outside work.
	jobCtx context.Context //nolint:containedctx // it is the lifetime of the jobs, not a request's
	// cancelJobs cancels jobCtx.
	cancelJobs context.CancelFunc
	// done delivers the jobs that ended to the loop, which records what they found.
	done chan jobDone
	// startUnknown holds the issues whose start nobody can tell the outcome of and is left for later, so that each is
	// logged once.
	startUnknown map[int]bool
	// inflight holds the ids of the jobs that have not been settled yet.
	inflight map[string]bool
	cfg      Config
	state    core.State
	// seq is the sequence number of the last event in state.
	seq uint64
	// firstPullRequest is the issue the next look at the pull requests begins with: the first one that the last look had
	// no time for, or 0.
	firstPullRequest int
	// jobs counts the goroutines of the jobs.
	jobs sync.WaitGroup
	// factsFailures is the number of reads of what a triage needs that failed in a row, without those that GitHub's rate
	// limit refused.
	factsFailures int
	// backlogFailures is the number of reads of the backlog that failed in a row.
	backlogFailures int
	// limitOver is true once the time of a wait for a usage limit has come, until a read of the backlog ends the wait.
	limitOver bool
	// workersUnread is true while some workers cannot be read although their sessions can be listed, so that it is
	// logged once.
	workersUnread bool
	// answersUnreadable is true while the answers of other processes cannot be taken, so that a lasting failure is logged
	// once.
	answersUnreadable bool
	// recorded is true when events were recorded since OnBatch was called last.
	recorded bool
	// looked is true once this process has looked at the workers. What the log says about them may be long out of date
	// before that.
	looked bool
}

// New returns an Engine for cfg.
func New(cfg Config) *Engine { //nolint:gocritic // hugeParam: called once per run
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultPollInterval
	}

	if cfg.PullRequestInterval <= 0 {
		cfg.PullRequestInterval = DefaultPullRequestInterval
	}

	if cfg.PullRequestsTimeout <= 0 {
		cfg.PullRequestsTimeout = DefaultPullRequestsTimeout
	}

	if cfg.BacklogInterval <= 0 {
		cfg.BacklogInterval = DefaultBacklogInterval
	}

	if cfg.AnswerInterval <= 0 {
		cfg.AnswerInterval = DefaultAnswerInterval
	}

	if cfg.Clock == nil {
		cfg.Clock = systemClock{}
	}

	return &Engine{cfg: cfg, done: make(chan jobDone), inflight: make(map[string]bool), startUnknown: make(map[int]bool)}
}

// Run starts the run, or resumes it when the log has one, and works through the queue until core finds that nothing can
// happen any more. Workers of an earlier process that still run are watched, not started again.
//
// When ctx is canceled the run is recorded as interrupted and Run returns nil. Workers are never stopped. Run returns
// an error when a worker was refused by the runtime, when the log or an earlier start cannot be read, or when the first
// read of the backlog fails and there is nothing to watch meanwhile.
func (e *Engine) Run(ctx context.Context, cfg core.RunConfig) error { //nolint:gocritic // hugeParam: called once per run
	if err := e.replay(ctx); err != nil {
		return err
	}

	cfg.Triage = cfg.Triage && e.cfg.Advisor != nil && e.cfg.TriageTracker != nil

	var err error
	if e.state.Run.Started {
		err = e.record(ctx, core.EventRunResumed, core.RunResumed{Config: cfg})
	} else {
		err = e.record(ctx, core.EventRunStarted, core.RunStarted{Config: cfg})
	}

	if err != nil {
		return err
	}

	err = e.work(ctx)

	switch {
	case err == nil && e.state.Run.Finished:
		return e.refusal()
	case ctx.Err() != nil && !e.state.Run.Finished:
		slog.Debug("Run interrupted", slog.Any("error", err))

		return e.finish(ctx, core.ReasonInterrupted)
	case err != nil && !e.state.Run.Finished:
		// Without this the run would look like it is still going.
		return errors.Join(err, e.finish(ctx, core.ReasonError))
	default:
		return err
	}
}

// replay rebuilds the state from the log. The commands of the past are not executed again: core asks anew for what is
// still to be done once the run is resumed.
func (e *Engine) replay(ctx context.Context) error {
	events, err := e.cfg.Store.ReadFrom(ctx, 0)
	if err != nil {
		return fmt.Errorf("failed to read the run's event log: %w", err)
	}

	for i := range events {
		if e.state, _, err = core.Reduce(e.state, events[i]); err != nil {
			return fmt.Errorf("failed to replay the run's event log: %w", err)
		}

		e.seq = events[i].Seq
	}

	return nil
}

// work executes commands and observes until the run is finished or ctx is canceled. The workers come first, so that a
// result is not held up by GitHub, and the backlog last, as the other two may have changed it. The commands that follow
// from one look are executed before the next one, so nothing is started on what an earlier look saw. Keeping notes and
// looking for sessions can take minutes, so they run beside the loop: what they find is recorded by the loop once they
// end, at the next look or during the wait, and dropped when what it was for is over by then.
func (e *Engine) work(ctx context.Context) error {
	e.jobCtx = e.startJobs(ctx)

	defer e.stopJobs()

	// What an earlier process left undone is settled first.
	if err := e.execute(ctx); err != nil {
		return err
	}

	looks := []func(context.Context) error{
		e.collect, e.observeAgents, e.takeAnswers, e.observePullRequests, e.observeIdle, e.observeBacklog,
	}

	for {
		for _, look := range looks {
			if err := ctx.Err(); err != nil {
				return err
			}

			if err := look(ctx); err != nil {
				return err
			}

			if err := e.follow(ctx); err != nil || e.state.Run.Finished {
				return err
			}
		}

		if err := e.wait(ctx); err != nil || e.state.Run.Finished {
			return err
		}
	}
}

// follow does what a look led to: it records what needs the user, executes the commands and tells OnBatch.
func (e *Engine) follow(ctx context.Context) error {
	// Before the commands, as one of them may finish the run.
	if e.looked {
		if err := e.attend(ctx, 0); err != nil {
			return err
		}
	}

	err := e.execute(ctx)
	e.batch()

	return err
}

// batch tells OnBatch that events were recorded since it was told last.
func (e *Engine) batch() {
	if !e.recorded {
		return
	}

	e.recorded = false

	if e.cfg.OnBatch != nil {
		e.cfg.OnBatch(&e.state)
	}
}

// record appends an event and applies it. The event is tried on the current state first, because an event that does
// not fit would make the log impossible to replay. Recording is not cut short when ctx is canceled.
func (e *Engine) record(ctx context.Context, typ core.EventType, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to encode %s: %w", typ, err)
	}

	event := core.Event{Version: core.SchemaVersion, Seq: e.seq + 1, Type: typ, Payload: raw}
	if _, _, err := core.Reduce(e.state, event); err != nil {
		return fmt.Errorf("event not recorded: %w", err)
	}

	if _, err := e.cfg.Store.Append(context.WithoutCancel(ctx), typ, raw); err != nil {
		return fmt.Errorf("failed to record %s: %w", typ, err)
	}

	return e.sync(ctx)
}

// sync applies the events the store has and the state does not.
func (e *Engine) sync(ctx context.Context) error {
	events, err := e.cfg.Store.ReadFrom(context.WithoutCancel(ctx), e.seq+1)
	if err != nil {
		return fmt.Errorf("failed to read the run's event log: %w", err)
	}

	for i := range events {
		state, cmds, err := core.Reduce(e.state, events[i])
		if err != nil {
			return err
		}

		e.state, e.seq = state, events[i].Seq
		e.recorded = true

		for _, cmd := range cmds {
			// Several events recorded one after the other can lead to the same decision.
			if !slices.ContainsFunc(e.pending, func(c core.Command) bool { return c.ID == cmd.ID }) {
				e.pending = append(e.pending, cmd)
			}
		}

		if e.cfg.OnEvent != nil {
			e.cfg.OnEvent(events[i], &e.state)
		}
	}

	return nil
}

// execute runs the pending commands, and those that follow from them, until none is left.
func (e *Engine) execute(ctx context.Context) error {
	for len(e.pending) > 0 {
		cmd := e.pending[0]
		e.pending = e.pending[1:]

		var err error

		switch cmd.Type {
		case core.CommandStartWorker:
			err = e.startWorker(ctx, &cmd)
		case core.CommandFindWorker:
			err = e.findWorker(ctx, &cmd)
		case core.CommandCheckPullRequest:
			err = e.checkPullRequest(ctx, &cmd)
		case core.CommandMergePullRequest:
			err = e.mergePullRequest(ctx, &cmd)
		case core.CommandDeleteBranch:
			err = e.deleteBranch(ctx, &cmd)
		case core.CommandKeepNotes:
			err = e.keepNotes(ctx, &cmd)
		case core.CommandRemoveWorker:
			err = e.removeWorker(ctx, &cmd)
		case core.CommandSendMessage:
			err = e.sendMessage(ctx, &cmd)
		case core.CommandSendFix:
			err = e.sendFix(ctx, &cmd)
		case core.CommandRunTriage:
			err = e.runTriage(ctx, &cmd)
		case core.CommandApplyVerdict:
			err = e.applyVerdict(ctx, &cmd)
		case core.CommandGiveUp:
			var p core.GaveUp
			if err = decode(&cmd, &p); err == nil {
				err = e.record(ctx, core.EventGaveUp, p)
			}
		case core.CommandWaitForWork:
			err = e.waitForWork(ctx, &cmd)
		case core.CommandFinishRun:
			var p core.FinishRun
			if err = decode(&cmd, &p); err == nil {
				// What was asked for after it is for the next run.
				e.pending = nil
				err = e.finish(ctx, p.Reason)
			}
		default:
			err = fmt.Errorf("unknown command type %q", cmd.Type)
		}

		if err != nil {
			return err
		}
	}

	return nil
}

// startWorker starts a worker and records how that went. Once the start is recorded, canceling ctx does not stop it,
// so that no session is left without its id in the log.
func (e *Engine) startWorker(ctx context.Context, cmd *core.Command) error {
	var p core.StartWorker
	if err := decode(cmd, &p); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	err := e.record(ctx, core.EventWorkerStarting, core.WorkerStarting{Issue: p.Issue, Name: p.Name, Worktree: p.Worktree})
	if err != nil {
		return err
	}

	ref, err := e.cfg.Runtime.StartWorker(context.WithoutCancel(ctx), p)
	if err == nil {
		return e.recordStarted(ctx, p.Issue, ref)
	}

	// Nothing is recorded, so the worker stays starting and its session is looked for later, by the next run when this
	// one has nothing else to do.
	if errors.Is(err, core.ErrStartUnknown) {
		// Another slot may be free. No event says so, hence a fresh backlog leads to the next decision.
		e.nextBacklog = time.Time{}

		err = fmt.Errorf("failed to start a worker for issue #%d, run again to look for it: %w", p.Issue, err)

		return e.leaveStarting(ctx, p.Issue, err)
	}

	failure := core.WorkerStartFailed{Issue: p.Issue, Kind: core.StartFailedRefused, Reason: err.Error()}

	if exists, ok := errors.AsType[*core.WorktreeExistsError](err); ok {
		failure.Kind, failure.Reason = core.StartFailedWorktreeExists, exists.Error()
	}

	return e.record(ctx, core.EventWorkerStartFailed, failure)
}

// findWorker looks for the session of a worker whose start was cut short and records whether there is one. When that
// is not known, or ctx is canceled, nothing is recorded: the worker stays starting and is looked for again.
func (e *Engine) findWorker(ctx context.Context, cmd *core.Command) error {
	var p core.FindWorker
	if err := decode(cmd, &p); err != nil {
		return err
	}

	return e.lookForWorker(ctx, &p)
}

// lookForWorker does the work of findWorker. The look is a call of core.CallAgents, so it is not made while that call
// is to be made again later, and how it went is recorded as how that call went. It is made beside the loop, as it may
// take until 2 minutes after the start.
func (e *Engine) lookForWorker(ctx context.Context, p *core.FindWorker) error {
	started := e.cfg.Clock.Now()
	if !e.due(core.CallAgents, started) {
		return nil
	}

	r := beginFinds(started)

	if err := e.spawnFind(ctx, p, r); err != nil {
		return err
	}

	return e.endFinds(ctx, r)
}

// findRound is the looks for sessions that began at the same time, which are recorded as one call of core.CallAgents
// once all have ended.
type findRound struct {
	// started is when the round began.
	started time.Time
	// failed is the first error of a look, nil while all worked.
	failed error
	// left is the number of looks that have not ended, and 1 more while looks may still be begun.
	left int
	// looked is true once a look was begun. A round without looks records nothing.
	looked bool
}

// beginFinds opens a round of looks that begins at the time started. endFinds closes it.
func beginFinds(started time.Time) *findRound { return &findRound{started: started, left: 1} }

// endFinds marks one look of r as ended, with the error failed, or closes r to more looks, and records how the round
// went once all its looks have ended: as a failure when one of them failed. While the list works for the active
// workers, a look that fails is not a failure of the call.
func (e *Engine) endFinds(ctx context.Context, r *findRound, failed ...error) error {
	for _, err := range failed {
		if r.failed == nil {
			r.failed = err
		}
	}

	r.left--

	if r.left > 0 || !r.looked {
		return nil
	}

	if r.failed != nil && len(e.activeWorkers()) > 0 {
		return nil
	}

	return e.settleAgents(ctx, r.started, r.failed, true)
}

// spawnFind looks for the session of the worker that p is about beside the loop, as a look of the round r, unless a
// look for it is under way. When it ends, the session is recorded, or that there is none.
func (e *Engine) spawnFind(ctx context.Context, p *core.FindWorker, r *findRound) error {
	id := "find_worker/" + strconv.Itoa(p.Issue)
	if e.inflight[id] {
		return nil
	}

	r.left++
	r.looked = true

	return e.spawn(ctx, id, func(jobCtx context.Context) func(context.Context) error {
		ref, ok, failed := e.cfg.Runtime.FindWorker(jobCtx, *p)

		return func(ctx context.Context) error {
			// The loop went on meanwhile, and something else may have settled the start.
			if w := e.state.Workers[p.Issue]; w.Phase != core.PhaseStarting {
				return e.endFinds(ctx, r)
			}

			if failed == nil {
				if err := e.found(ctx, p, ref, ok); err != nil {
					return err
				}
			}

			if err := e.endFinds(ctx, r, failed); err != nil {
				return err
			}

			if failed != nil {
				return e.leaveStarting(ctx, p.Issue, unknownStart(p.Issue, failed))
			}

			return nil
		}
	})
}

// unknownStart returns the error that it is not known whether the worker for issue was started, as err says.
func unknownStart(issue int, err error) error {
	return fmt.Errorf("failed to find out whether the worker for issue #%d was started: %w", issue, err)
}

// found records the outcome of a look for the session of the worker that p is about: the session ref when ok, else
// that there is none.
func (e *Engine) found(ctx context.Context, p *core.FindWorker, ref core.WorkerRef, ok bool) error {
	delete(e.startUnknown, p.Issue)

	if ok {
		return e.recordStarted(ctx, p.Issue, ref)
	}

	return e.record(ctx, core.EventWorkerStartFailed, core.WorkerStartFailed{
		Issue: p.Issue, Kind: core.StartFailedNoSession, Reason: "the start was cut short and left no session",
	})
}

// settleAgents records how the calls of core.CallAgents that began at the time started went, see settle.
func (e *Engine) settleAgents(ctx context.Context, started time.Time, failed error, read bool) error {
	return e.settle(ctx, core.ProviderAgent, core.CallAgents, started, failed, read, core.ErrWorkersUnreadable.Error()+": ")
}

// leaveStarting returns err, which says why it is not known whether the worker of issue was started, unless the run
// has other workers or pull requests to watch or waits for new work. Then the worker stays starting, and takes up its
// slot, until it is known; that is logged once for each issue, until a look tells.
func (e *Engine) leaveStarting(ctx context.Context, issue int, err error) error {
	keep := ctx.Err() == nil && e.watching()
	if keep && !e.startUnknown[issue] {
		slog.Warn("Looking for a session again later", slog.Int("issue", issue), slog.Any("error", err))
	}

	e.startUnknown[issue] = true

	if !keep {
		return err
	}

	return nil
}

// watching reports whether the run has an active worker with a session or a pull request that waits, has issues judged
// or waits for new work or for a usage limit to reset.
func (e *Engine) watching() bool {
	return core.WaitsForWork(&e.state) || len(e.state.Triage.Judging) > 0 || len(e.activeWorkers()) > 0 ||
		len(core.WaitingPRs(&e.state)) > 0 || e.awaitsReset()
}

// awaitsReset reports whether issues wait for a usage limit to reset whose time has not come. Once it has, only a read of
// the backlog is missing.
func (e *Engine) awaitsReset() bool {
	l, limited := core.TriageLimited(&e.state)
	if !limited || !l.Waits() || core.TriageWaitOver(&e.state, e.cfg.Clock.Now()) {
		return false
	}

	// Which issues wait is not known before the first read of a resumed run.
	return !e.state.Backlog.Observed || len(core.WaitingForLimit(&e.state)) > 0
}

// recordStarted records the session ref of the worker for issue.
func (e *Engine) recordStarted(ctx context.Context, issue int, ref core.WorkerRef) error {
	return e.record(ctx, core.EventWorkerStarted, core.WorkerStarted{Issue: issue, ID: ref.ID, SessionID: ref.SessionID})
}

// checkPullRequest reads a pull request and records its state. One that cannot be read is recorded as unknown, so that
// the run goes on; when ctx is canceled nothing is recorded and the next run checks again. Of a pull request that is
// known to be merged, only the head is read.
func (e *Engine) checkPullRequest(ctx context.Context, cmd *core.Command) error {
	var p core.CheckPullRequest
	if err := decode(cmd, &p); err != nil {
		return err
	}

	if p.Merged {
		return e.readMergedHead(ctx, &p)
	}

	observed := core.PullRequestObserved{Issue: p.Issue, URL: p.URL}

	state, err := e.cfg.Forge.PullRequestState(ctx, p.Repo, p.URL)

	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, core.ErrNoPullRequest):
		observed.State, observed.Reason = core.PullRequestNone, err.Error()
	case err != nil:
		observed.State, observed.Reason = core.PullRequestUnknown, err.Error()
	default:
		observed.State = state
	}

	return e.record(ctx, core.EventPullRequestObserved, observed)
}

// readMergedHead reads the head of a merged pull request with the read of the merge gate, and records it for the removal
// of the worker. A head that cannot be read is recorded with the reason and no head, so that the worker is removed without
// it; when ctx is canceled nothing is recorded and the next run reads it again.
func (e *Engine) readMergedHead(ctx context.Context, p *core.CheckPullRequest) error {
	observed := core.PullRequestObserved{Issue: p.Issue, URL: p.URL, State: core.PullRequestMerged}

	facts, err := e.cfg.Forge.ReadGate(ctx, p.Repo, p.URL)

	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		observed.Reason = err.Error()
	case facts.State != core.PullRequestMerged:
		observed.Reason = fmt.Sprintf("the pull request was read %s, so its merged head is not known", facts.State)
	default:
		observed.Head = facts.Head
	}

	return e.record(ctx, core.EventPullRequestObserved, observed)
}

// mergePullRequest asks GitHub to merge a pull request and records how that went. Commands are executed one by one, so
// only one merge runs at a time. Once the request is recorded, canceling ctx does not stop it, so that its outcome is in
// the log.
func (e *Engine) mergePullRequest(ctx context.Context, cmd *core.Command) error {
	var p core.MergePullRequest
	if err := decode(cmd, &p); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := e.record(ctx, core.EventMergeStarted, core.MergeStarted{Issue: p.Issue, Head: p.Head}); err != nil {
		return err
	}

	finished, err := e.cfg.Forge.MergePullRequest(context.WithoutCancel(ctx), p)
	if err != nil {
		finished = core.MergeFinished{State: core.MergeFailed, Reason: err.Error()}
	}

	finished.Issue = p.Issue

	return e.record(ctx, core.EventMergeFinished, finished)
}

// deleteBranch deletes the branch of a merged pull request and records how that went. It is not tried again, unless ctx
// was canceled before it began.
func (e *Engine) deleteBranch(ctx context.Context, cmd *core.Command) error {
	var p core.DeleteBranch
	if err := decode(cmd, &p); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := e.cfg.Forge.DeleteBranch(context.WithoutCancel(ctx), p); err != nil {
		return e.record(ctx, core.EventBranchDeleteFailed, core.BranchDeleteFailed{Issue: p.Issue, Reason: err.Error()})
	}

	return e.record(ctx, core.EventBranchDeleted, core.BranchDeleted{Issue: p.Issue})
}

// keepNotes keeps the notes of a worker and records what became of them. It does not hold up the loop: the notes are
// kept beside it, and what became of them is recorded when that ends. When ctx is canceled before they are kept nothing
// is recorded, and the next run starts the cleanup again.
func (e *Engine) keepNotes(ctx context.Context, cmd *core.Command) error {
	var p core.KeepNotes
	if err := decode(cmd, &p); err != nil {
		return err
	}

	return e.spawn(ctx, cmd.ID, func(jobCtx context.Context) func(context.Context) error {
		kept, err := e.cfg.Runtime.KeepNotes(jobCtx, p)

		return func(ctx context.Context) error {
			// The loop went on meanwhile: the pull request may have been closed, which skips the cleanup.
			if w := e.state.Workers[p.Issue]; w.Cleanup != core.CleanupKeepNotes || w.ID != p.ID {
				slog.Debug("Notes kept for a cleanup that is over", slog.Int("issue", p.Issue), slog.String("cleanup", string(w.Cleanup)))

				return nil
			}

			switch {
			case err != nil && ctx.Err() != nil:
				return ctx.Err()
			case err != nil:
				kept = core.NotesKept{Outcome: core.NotesFailed, Reason: err.Error()}
			}

			kept.Issue, kept.ID = p.Issue, p.ID

			return e.record(ctx, core.EventNotesKept, kept)
		}
	})
}

// removeWorker removes a worker and records how that went. Once begun, canceling ctx does not stop it.
func (e *Engine) removeWorker(ctx context.Context, cmd *core.Command) error {
	var p core.RemoveWorker
	if err := decode(cmd, &p); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := e.cfg.Runtime.RemoveWorker(context.WithoutCancel(ctx), p); err != nil {
		return e.record(ctx, core.EventWorkerRemoveFailed, core.WorkerRemoveFailed{Issue: p.Issue, ID: p.ID, Reason: err.Error()})
	}

	return e.record(ctx, core.EventWorkerRemoved, core.WorkerRemoved{Issue: p.Issue, ID: p.ID})
}

// sendFix sends a pull request that failed the merge gate back to its worker and records how that went: the details
// are written to the worker's notes and its result is set aside, which is recorded as fix_started, and then the message
// is sent. A fix that could not be prepared is recorded as failed, with nothing sent. Canceling ctx ends the wait for
// the worker's turn to end, and records nothing; once the fix is prepared it stops nothing, so that no worker is left
// stopped halfway.
func (e *Engine) sendFix(ctx context.Context, cmd *core.Command) error {
	var p core.SendFix
	if err := decode(cmd, &p); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	// What is read of the logs and reviews goes into the file only, and what could not be read does not stop the fix.
	read := e.cfg.Forge.ReadFixContext(ctx, p.Repo, p.URL, p.Kind)
	if err := ctx.Err(); err != nil {
		return err
	}

	path, err := e.cfg.Runtime.PrepareFix(ctx, core.PrepareFix{
		Issue: p.Issue, ID: p.ID, Worktree: p.Worktree, File: p.File, Aside: p.Aside, Details: core.FixDetails(&p, &read),
	})

	switch {
	case err != nil && ctx.Err() != nil:
		// Nothing is recorded: the next run asks for the fix again.
		return ctx.Err()
	case err != nil:
		return e.record(ctx, core.EventFixFailed, core.FixFailed{
			Issue: p.Issue, ID: p.ID, Reason: err.Error(), NotSent: true, Gone: errors.Is(err, core.ErrWorkerGone),
		})
	}

	err = e.record(ctx, core.EventFixStarted, core.FixStarted{
		Issue: p.Issue, ID: p.ID, Kind: p.Kind, Detail: p.Detail, Attempt: p.Attempt, URL: p.URL, File: path,
	})
	if err != nil {
		return err
	}

	w := e.state.Workers[p.Issue]

	err = e.cfg.Runtime.SendFix(context.WithoutCancel(ctx), core.DeliverFix{Issue: p.Issue, ID: p.ID, Worktree: p.Worktree, Text: w.Fix.Text})
	if err != nil {
		return e.record(ctx, core.EventFixFailed, core.FixFailed{
			Issue: p.Issue, ID: p.ID, Reason: err.Error(), NotSent: errors.Is(err, core.ErrNotSent),
		})
	}

	return e.record(ctx, core.EventFixDelivered, core.FixDelivered{Issue: p.Issue, ID: p.ID})
}

// waitForWork records until when the run waits for new work.
func (e *Engine) waitForWork(ctx context.Context, cmd *core.Command) error {
	var p core.WaitForWork
	if err := decode(cmd, &p); err != nil {
		return err
	}

	until := e.cfg.Clock.Now().Add(time.Duration(p.Minutes) * time.Minute)

	return e.record(ctx, core.EventIdleStarted, core.IdleStarted{Until: until})
}

// observeIdle records when the time to wait for new work has run out. The last read of the backlog gets its own tries:
// the failures that were put up with during the wait do not count.
func (e *Engine) observeIdle(ctx context.Context) error {
	if !core.IdleOver(&e.state, e.cfg.Clock.Now()) {
		return nil
	}

	e.backlogFailures = 0

	return e.record(ctx, core.EventIdleExpired, struct{}{})
}

// finish records the end of the run.
func (e *Engine) finish(ctx context.Context, reason string) error {
	return e.record(ctx, core.EventRunFinished, core.RunFinished{Reason: reason})
}

// observeBacklog reads the backlog when it is time to, or when core waits for a fresh one, and records it and what
// changed in it. A read that fails is recorded as a failure of core.CallBacklog and tried again after the delay that
// gives, and no issue is started meanwhile. A run with no worker and no pull request to watch that does not wait, see watching,
// gives up at once when it has read no backlog yet, and else after maxBacklogFailures.
func (e *Engine) observeBacklog(ctx context.Context) error {
	// A read now could show an issue whose labels are being changed, which nothing recorded explains yet.
	if e.inflight[verdictJob] {
		return nil
	}

	started := e.cfg.Clock.Now()

	// The read that ends the wait gets its own tries: the failures that were put up with meanwhile do not count.
	limitOver := core.TriageWaitOver(&e.state, started)
	if limitOver && !e.limitOver {
		e.backlogFailures = 0
	}

	e.limitOver = limitOver

	wanted := !e.state.Backlog.Observed || e.state.Backlog.Stale || core.IdleUnchecked(&e.state) || e.triageAgain(started) ||
		limitOver
	if (!wanted || e.backlogFailures > 0) && time.Now().Before(e.nextBacklog) {
		return nil
	}

	if !e.due(core.CallBacklog, started) {
		return nil
	}

	cfg := &e.state.Run.Config

	err := observe.Backlog(ctx, e.cfg.Tracker, e.cfg.Store, &e.state.Backlog, cfg.Repo, cfg.Milestone, cfg.MilestoneNumber)
	if err != nil {
		return e.backlogFailed(ctx, started, err)
	}

	return e.backlogRead(ctx)
}

// backlogRead records what changed in the backlog, which was just read, and sets when it is read next.
func (e *Engine) backlogRead(ctx context.Context) error {
	if err := e.sync(ctx); err != nil {
		return err
	}

	if err := e.recovered(ctx, core.CallBacklog); err != nil {
		return err
	}

	for _, change := range core.BacklogChanges(&e.state) {
		// The last look did not find the worker, and the next one tells whether it ended.
		if change.Worker != "" && e.ended[change.Issue] {
			continue
		}

		if err := e.record(ctx, core.EventIssueChanged, change); err != nil {
			return err
		}
	}

	// Nothing would make the call again, and so tell that it works.
	if !core.Triaging(&e.state) {
		if err := e.recovered(ctx, core.CallTriage); err != nil {
			return err
		}
	}

	interval := e.cfg.BacklogInterval
	if core.Closing(&e.state) || core.IdleWithoutPR(&e.state) || core.TriageUnsettled(&e.state) {
		interval = min(interval, e.cfg.PullRequestInterval)
	}

	e.backlogFailures, e.nextBacklog = 0, time.Now().Add(interval)

	return nil
}

// backlogFailed records that the read of the backlog that began at the time started failed with err. It returns err when
// the run gives up, see observeBacklog.
func (e *Engine) backlogFailed(ctx context.Context, started time.Time, err error) error {
	if ctx.Err() != nil || !errors.Is(err, observe.ErrUnreadable) {
		return err
	}

	prefix := fmt.Sprintf("%s of %s: ", observe.ErrUnreadable, e.state.Run.Config.Repo)
	if err := e.degraded(ctx, core.ProviderGitHub, core.CallBacklog, started, err, prefix); err != nil {
		return err
	}

	e.backlogFailures++

	// A run that waited for new work or for a usage limit had read the backlog, if perhaps in an earlier process.
	unread := !e.state.Backlog.Observed && e.state.Idle == nil && !e.limitOver

	if !e.watching() && (unread || e.backlogFailures >= maxBacklogFailures) {
		return err
	}

	// When it is tried again is up to the failure's delay.
	e.nextBacklog = time.Time{}

	return nil
}

// observePullRequests looks at the pull requests that wait to be merged, when it is time to, and records what changed. One
// that muster gave up on is looked at as well while a follow-up waits for it.
// One that cannot be read is left as it is; the next look may work. A look in which no read worked, or in which GitHub's
// rate limit was hit, is recorded as a failure of core.CallPullRequests, and the next one waits for the delay that
// gives; one in which a read worked is recorded as working. A look ends when its time is over or the rate limit is hit,
// and the next one begins with the pull request it did not read.
//
// A run that merges reads what the merge gate needs to know. It does so once it knows the backlog, as it tells what a
// merge unblocks. A pull request that is to be merged, sent back to its worker or given up on ends the look, and the
// next one begins after it: what was seen of the others may not be true any more once it is merged.
func (e *Engine) observePullRequests(ctx context.Context) error {
	merges := !e.state.Run.Config.NoMerge

	// A call that is no longer made has no failure to wait for: GitHub is told about by the calls that are made.
	if len(core.PullRequestsToRead(&e.state)) == 0 {
		return e.recovered(ctx, core.CallPullRequests)
	}

	if time.Now().Before(e.nextPullRequests) || (merges && !e.state.Backlog.Observed) {
		return nil
	}

	started := e.cfg.Clock.Now()
	if !e.due(core.CallPullRequests, started) {
		return nil
	}

	look := e.lookAtPullRequest
	if merges {
		look = e.lookAtGate
	}

	return e.lookThroughPullRequests(ctx, started, look)
}

// lookThroughPullRequests calls look for every worker whose pull request waits to be merged and records how that went,
// where started is the time it began. Of one that muster gave up on only the state is read. See
// observePullRequests for when it ends early and where the next one begins.
func (e *Engine) lookThroughPullRequests(ctx context.Context, started time.Time, look func(context.Context, *core.Worker) error) error {
	var (
		unreadable error
		read       bool
	)

	lookCtx, cancel := context.WithTimeout(ctx, e.cfg.PullRequestsTimeout)
	defer cancel()

	issues := core.PullRequestsToRead(&e.state)
	first, _ := slices.BinarySearch(issues, e.firstPullRequest)
	e.firstPullRequest = 0

pullRequests:
	for _, issue := range slices.Concat(issues[first:], issues[:first]) {
		w := e.state.Workers[issue]
		if !w.WaitsForMerge() && !w.LeftOpen() {
			continue
		}

		if lookCtx.Err() != nil {
			e.firstPullRequest = issue

			break
		}

		lookAt := look
		if w.LeftOpen() {
			// It is the user's: whether it is merged or closed is all that matters.
			lookAt = e.lookAtPullRequest
		}

		err := lookAt(lookCtx, &w)

		var (
			unread  *unreadError
			limited *core.RateLimitError
		)

		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.As(err, &limited):
			e.firstPullRequest = issue
			e.nextPullRequests = time.Now().Add(e.cfg.PullRequestInterval)

			return e.degraded(ctx, core.ProviderGitHub, core.CallPullRequests, started, err)
		case errors.As(err, &unread):
			unreadable = errors.Join(unreadable, err)

			if lookCtx.Err() == nil {
				continue
			}

			// The read ran out of the time of the look: the next look begins with it.
			e.firstPullRequest = issue

			break pullRequests
		case err != nil:
			return err
		}

		read = true

		if w = e.state.Workers[issue]; w.Merge.Wanted || w.Fix.Wanted || w.Fix.GiveUp {
			e.firstPullRequest = issue + 1
			e.nextPullRequests = time.Time{}

			return e.settlePullRequests(ctx, started, unreadable, read)
		}
	}

	e.nextPullRequests = time.Now().Add(e.cfg.PullRequestInterval)

	return e.settlePullRequests(ctx, started, unreadable, read)
}

// settlePullRequests records how a look at the pull requests that began at the time started went: failed is the error
// of the reads that did not work, and read whether one did. A look in which a read worked is one in which GitHub works;
// the pull requests that it could not read are left as they are.
func (e *Engine) settlePullRequests(ctx context.Context, started time.Time, failed error, read bool) error {
	if read {
		failed = nil
	}

	return e.settle(ctx, core.ProviderGitHub, core.CallPullRequests, started, failed, read)
}

// unreadError is a pull request that could not be read, as opposed to one whose state could not be recorded.
type unreadError struct {
	err error
}

// Error returns the message of the port.
func (e *unreadError) Error() string { return e.err.Error() }

// Unwrap returns the error of the port.
func (e *unreadError) Unwrap() error { return e.err }

// lookAtPullRequest reads the state of the pull request of w and records it when it changed. It returns an *unreadError
// when the state cannot be read.
func (e *Engine) lookAtPullRequest(ctx context.Context, w *core.Worker) error {
	state, err := e.cfg.Forge.PullRequestState(ctx, e.state.Run.Config.Repo, w.PRURL())

	switch {
	case ctx.Err() == nil && errors.Is(err, core.ErrNoPullRequest):
		return e.recordNoPullRequest(ctx, w, err)
	case err != nil:
		return &unreadError{err: err}
	case state == w.PullRequest:
		return nil
	}

	return e.record(ctx, core.EventPullRequestObserved, core.PullRequestObserved{Issue: w.Issue, URL: w.PRURL(), State: state})
}

// lookAtGate reads what the merge gate needs to know about the pull request of w and records it when core finds that it
// is news, also that it cannot be read. It returns an *unreadError when the time for the look is over, and when the
// facts cannot be read, once that is recorded.
func (e *Engine) lookAtGate(ctx context.Context, w *core.Worker) error {
	facts, err := e.cfg.Forge.ReadGate(ctx, e.state.Run.Config.Repo, w.Result.PRURL)

	var failed error

	switch {
	case err != nil && ctx.Err() != nil:
		return &unreadError{err: err}
	case errors.Is(err, core.ErrNoPullRequest):
		return e.recordNoPullRequest(ctx, w, err)
	case err != nil:
		facts, failed = core.GateObserved{Reason: err.Error()}, &unreadError{err: err}
	}

	facts.Issue, facts.URL = w.Issue, w.Result.PRURL

	if core.GateNews(&e.state, &facts, e.cfg.Clock.Now()) {
		if err := e.record(ctx, core.EventGateObserved, facts); err != nil {
			return err
		}
	}

	return failed
}

// recordNoPullRequest records that the pull request that w reported does not exist, as err says.
func (e *Engine) recordNoPullRequest(ctx context.Context, w *core.Worker, err error) error {
	return e.record(ctx, core.EventPullRequestObserved, core.PullRequestObserved{
		Issue: w.Issue, URL: w.PRURL(), State: core.PullRequestNone, Reason: err.Error(),
	})
}

// observeAgents looks for the sessions of workers whose start is not settled and then at the active workers, and records
// what changed. Both are calls of core.CallAgents: they are made together, once its last failure allows it, and are
// recorded as one call that failed when either did.
func (e *Engine) observeAgents(ctx context.Context) error {
	e.looked = true

	started := e.cfg.Clock.Now()
	if !e.due(core.CallAgents, started) {
		return e.observeResults(ctx)
	}

	if !e.watchesAgents() {
		return e.probeAgents(ctx, started)
	}

	if err := e.observeStarts(ctx, started); err != nil {
		return err
	}

	unread, looked, err := e.observeWorkers(ctx)
	if err != nil {
		return err
	}

	// Only the list of sessions is the call. A worker whose notes cannot be read does not make it fail.
	failed := listFailure(unread)

	others := unread != nil && failed == nil
	if others && !e.workersUnread {
		slog.Warn("Failed to read some workers, trying again", slog.Any("error", unread))
	}

	e.workersUnread = others

	return e.settleAgents(ctx, started, failed, looked)
}

// watchesAgents reports whether a worker is active, also one whose start is not settled, so that the agent's session list is read.
func (e *Engine) watchesAgents() bool {
	for issue := range e.state.Workers {
		if w := e.state.Workers[issue]; w.Active() {
			return true
		}
	}

	return false
}

// probeAgents lists the sessions, when core.CallAgents failed last time, to find out whether it works again although no
// worker needs it any more, and records how that went. Without it the streak would never end.
func (e *Engine) probeAgents(ctx context.Context, started time.Time) error {
	if _, ok := e.state.Degraded[core.CallAgents]; !ok {
		return nil
	}

	_, err := e.cfg.Runtime.ObserveWorkers(ctx, nil)

	return e.settleAgents(ctx, started, listFailure(err), true)
}

// observeResults records the results of the active workers while the sessions cannot be listed: they are in the
// workers' notes, which do not need the list, and are not held back until it works again. A result that cannot be read
// is read again at the next look.
func (e *Engine) observeResults(ctx context.Context) error {
	active := e.activeWorkers()
	if len(active) == 0 {
		return nil
	}

	results, err := e.cfg.Runtime.ReadResults(ctx, active)
	if err != nil {
		slog.Debug("Failed to read some results, trying again", slog.Any("error", err))
	}

	for i := range results {
		if err := e.record(ctx, core.EventWorkerFinished, &results[i]); err != nil {
			return err
		}
	}

	return nil
}

// observeStarts starts a look, beside the loop, for the session of every worker whose start is not settled, unless one is
// under way. What a look finds is recorded when it ends, and how the looks went once all of them have ended.
func (e *Engine) observeStarts(ctx context.Context, started time.Time) error {
	r := beginFinds(started)

	for _, n := range slices.Sorted(maps.Keys(e.state.Workers)) {
		w := e.state.Workers[n]
		if w.Phase != core.PhaseStarting {
			continue
		}

		p := core.FindWorker{Issue: n, Name: w.Name, Worktree: w.Worktree, RequestedAt: w.RequestedAt}

		if err := e.spawnFind(ctx, &p, r); err != nil {
			return err
		}
	}

	return e.endFinds(ctx, r)
}

// observeWorkers looks at the active workers once and records what changed. Workers that cannot be read are left as
// they are; the next look may work. It returns failed, the error of the look, and looked, whether the look was made;
// err when what was seen cannot be recorded.
//
// An end is recorded only when two looks in a row find it: a session can be missing from the list right after its start
// or while Claude's daemon restarts, and an issue whose worker ended is never started again.
func (e *Engine) observeWorkers(ctx context.Context) (failed error, looked bool, err error) {
	active := e.activeWorkers()
	if len(active) == 0 {
		return nil, false, nil
	}

	observations, failed := e.cfg.Runtime.ObserveWorkers(ctx, active)

	endedBefore := e.ended
	e.ended = make(map[int]bool)

	for i := range observations {
		o := &observations[i]

		if o.Finished != nil {
			if err := e.record(ctx, core.EventWorkerFinished, o.Finished); err != nil {
				return failed, true, err
			}

			continue
		}

		if w := e.state.Workers[o.Observed.Issue]; !w.Changed(&o.Observed) && !w.Progressed(&o.Observed) {
			continue
		}

		if o.Observed.State == core.WorkerEnded && !endedBefore[o.Observed.Issue] {
			e.ended[o.Observed.Issue] = true

			continue
		}

		if err := e.record(ctx, core.EventWorkerObserved, &o.Observed); err != nil {
			return failed, true, err
		}
	}

	return failed, true, nil
}

// activeWorkers returns the workers with a session that have not reached their end, by issue number.
func (e *Engine) activeWorkers() []core.Worker {
	var active []core.Worker

	for _, issue := range slices.Sorted(maps.Keys(e.state.Workers)) {
		if w := e.state.Workers[issue]; w.Active() && w.Phase != core.PhaseStarting {
			active = append(active, w)
		}
	}

	return active
}

// refusal returns an error when the run ended because the runtime refused to start a worker, otherwise nil.
func (e *Engine) refusal() error {
	for issue := range e.state.Workers {
		if w := e.state.Workers[issue]; w.StartFailure == core.StartFailedRefused {
			return fmt.Errorf("failed to start a worker for issue #%d: %s", issue, w.Reason)
		}
	}

	return nil
}

// decode decodes the payload of cmd into v.
func decode(cmd *core.Command, v any) error {
	if err := json.Unmarshal(cmd.Payload, v); err != nil {
		return fmt.Errorf("failed to decode command %s: %w", cmd.ID, err)
	}

	return nil
}
