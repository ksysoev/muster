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
	// ReasonDone is a run whose worker reached its end.
	ReasonDone = "done"
	// ReasonNothingReady is a run with no issue left to start.
	ReasonNothingReady = "nothing ready"
	// ReasonNotStarted is a run whose worker was refused by the runtime.
	ReasonNotStarted = "worker not started"
	// ReasonInterrupted is a run the user interrupted. Its workers keep going.
	ReasonInterrupted = "interrupted"
	// ReasonError is a run that ended on an error.
	ReasonError = "error"
)

// commands returns what is to be done after an event of type typ led to state s.
func commands(s *State, typ EventType) ([]Command, error) {
	switch typ {
	case EventRunResumed:
		return findStarting(s)
	case EventBacklogObserved, EventWorkerStartFailed, EventWorkerObserved, EventWorkerFinished:
		return decide(s)
	default:
		return nil, nil
	}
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

// decide returns what a run does next: wait for its worker, start one for the first ready issue that has none, or
// finish. A run brings one worker to its end.
func decide(s *State) ([]Command, error) {
	if !s.Run.active() {
		return nil, nil
	}

	for issue := range s.Workers {
		if s.Workers[issue].StartFailure == StartFailedRefused {
			return finishCommand(ReasonNotStarted)
		}
	}

	if !s.Backlog.Observed {
		return nil, nil
	}

	for issue := range s.Workers {
		if w := s.Workers[issue]; w.Active() {
			return nil, nil
		}
	}

	if s.Run.Settled {
		return finishCommand(ReasonDone)
	}

	issue, ok := nextIssue(s)
	if !ok {
		return finishCommand(ReasonNothingReady)
	}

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

// nextIssue returns the first ready issue of the queue that has no worker yet.
func nextIssue(s *State) (int, bool) {
	rules := DefaultRules()
	queue := BuildQueue(&s.Backlog, &rules)

	for i := range queue {
		if _, ok := s.Workers[queue[i].Number]; !ok && queue[i].Status == StatusReady {
			return queue[i].Number, true
		}
	}

	return 0, false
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
