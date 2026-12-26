package core

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// Reasons a run finishes with.
const (
	// ReasonDone is a run with no issue left to work on.
	ReasonDone = "done"
	// ReasonNothingReady is a run with issues left that nothing in the run can make ready.
	ReasonNothingReady = "nothing ready"
	// ReasonNotStarted is a run whose worker was refused by the runtime.
	ReasonNotStarted = "worker not started"
	// ReasonInterrupted is a run the user interrupted. Its workers keep going.
	ReasonInterrupted = "interrupted"
	// ReasonError is a run that ended on an error.
	ReasonError = "error"
)

// commands returns what is to be done after event e led to state s.
func commands(s *State, e *Event) ([]Command, error) {
	switch e.Type {
	case EventRunResumed:
		return resume(s)
	case EventBacklogObserved, EventTriageFinished:
		return withVerdicts(s)
	case EventWorkerStarted, EventWorkerStartFailed, EventVerdictApplied, EventVerdictFailed:
		return decide(s)
	case EventWorkerObserved:
		return fixGivenUp(s, e, func(s *State, _ *Event) ([]Command, error) { return decide(s) })
	case EventWorkerFinished:
		return fixGivenUp(s, e, cleanUpNext)
	case EventFixFailed:
		return fixGivenUp(s, e, func(*State, *Event) ([]Command, error) { return nil, nil })
	case EventPullRequestObserved, EventGateObserved, EventMergeFinished:
		return mergeNext(s, e)
	case EventNotesKept, EventWorkerRemoved, EventWorkerRemoveFailed, EventGaveUp:
		return cleanUpNext(s, e)
	case EventAnswerGiven:
		return sendAnswer(s, e)
	default:
		return nil, nil
	}
}

// resume returns what an earlier process may have left undone: starts that were cut short, pull requests to give up
// on, branches of merged pull requests and cleanups.
func resume(s *State) ([]Command, error) {
	starting, err := findStarting(s)
	if err != nil {
		return nil, err
	}

	branches, err := mergeAll(s)
	if err != nil {
		return nil, err
	}

	cleanups, err := cleanUpAll(s)
	if err != nil {
		return nil, err
	}

	return slices.Concat(starting, branches, cleanups), nil
}

// findStarting returns a command for every worker whose start was cut short: to look for its session, never to start
// it, as what is ready is not known before the backlog is read.
func findStarting(s *State) ([]Command, error) {
	var cmds []Command

	for _, issue := range slices.Sorted(maps.Keys(s.Workers)) {
		w := s.Workers[issue]
		if w.Phase != PhaseStarting {
			continue
		}

		cmd, err := newCommand("find_worker/"+strconv.Itoa(issue), CommandFindWorker, FindWorker{
			Issue: w.Issue, Name: w.Name, Worktree: w.Worktree, RequestedAt: w.RequestedAt,
		})
		if err != nil {
			return nil, err
		}

		cmds = append(cmds, cmd)
	}

	return cmds, nil
}

// decide returns what a run does next: have the issues that wait for triage judged, which takes no slot, and start a
// worker for the first ready issue that had none while a slot is free,
// go on as it is, or, when the stop rule holds, wait for new work or finish. It asks for one start at a time, as the
// event that records the start leads to the next decision. Nothing is decided on a backlog that may have changed since
// it was read.
func decide(s *State) ([]Command, error) {
	if !s.Run.active() {
		return nil, nil
	}

	active, cleaning, refused := countWorkers(s)

	if refused {
		// No other issue could be started either. The workers that run are still brought to their end, and their pull requests
		// merged, as long as they need nothing from the user.
		merging := slices.ContainsFunc(WaitingPRs(s), func(pr WaitingPR) bool {
			w := s.Workers[pr.Issue]

			return !pr.ByUser && w.passesAlone()
		})
		if active > 0 || cleaning || merging || s.triaging() {
			return nil, nil
		}

		return finishCommand(ReasonNotStarted)
	}

	if !s.Backlog.Observed || s.Backlog.Stale {
		return nil, nil
	}

	sc := newSchedule(s)

	triage, err := sc.triageCommands()
	if err != nil {
		return nil, err
	}

	if issue, ok := sc.next(); ok && active < max(1, s.Run.Config.Parallel) {
		start, err := startCommand(s, issue)

		return append(triage, start...), err
	}

	switch {
	case len(triage) > 0:
		return triage, nil
	case sc.remaining() != ActivityNone:
		return nil, nil
	case len(sc.left()) > 0:
		return waitOrFinish(s, ReasonNothingReady)
	default:
		return waitOrFinish(s, ReasonDone)
	}
}

// countWorkers returns how many workers take up a slot, whether a finished one is being put away and whether the
// runtime refused to start one.
func countWorkers(s *State) (active int, cleaning, refused bool) {
	for issue := range s.Workers {
		w := s.Workers[issue]
		if w.Active() {
			active++
		}

		cleaning = cleaning || w.Cleanup.pending()
		refused = refused || w.StartFailure == StartFailedRefused
	}

	return active, cleaning, refused
}

// startCommand returns the command that starts a worker for issue.
func startCommand(s *State, issue int) ([]Command, error) {
	repo := s.Backlog.Repo

	cmd, err := newCommand("start_worker/"+strconv.Itoa(issue), CommandStartWorker, StartWorker{
		Issue: issue, Repo: repo, Name: repo[strings.LastIndex(repo, "/")+1:] + "-" + strconv.Itoa(issue),
		Worktree: "issue-" + strconv.Itoa(issue), PermissionMode: s.Run.Config.PermissionMode, Rounds: s.Run.Config.Rounds,
	})
	if err != nil {
		return nil, err
	}

	return []Command{cmd}, nil
}

// finishCommand returns the command that ends the run for reason.
func finishCommand(reason string) ([]Command, error) {
	cmd, err := newCommand("finish_run", CommandFinishRun, FinishRun{Reason: reason})
	if err != nil {
		return nil, err
	}

	return []Command{cmd}, nil
}

// newCommand returns a command with payload encoded as JSON.
func newCommand(id string, typ CommandType, payload any) (Command, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Command{}, fmt.Errorf("failed to encode %s: %w", typ, err)
	}

	return Command{ID: id, Type: typ, Payload: raw}, nil
}
