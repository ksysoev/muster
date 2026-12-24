package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// State is everything muster knows about a run, built by reducing its events in order.
// The zero State is a run that has not started yet.
type State struct {
	// Workers holds the workers of the run by issue number. An issue with a worker here is never started again.
	Workers map[int]Worker `json:"workers,omitempty"`
	// Seen holds the status of every issue in scope as the user last heard of it, by issue number: what the next read of the
	// backlog is compared with. It is nil until the run has read the backlog, and outlives a pause of the run.
	Seen map[int]Status `json:"seen,omitzero"`
	// Added holds the numbers of the issues that appeared in the backlog after the run's first read of it, in the order they
	// were told of, gone ones included.
	Added []int `json:"added,omitempty"`
	// Watch is what the waits for new work of the run came to so far.
	Watch Watch `json:"watch,omitzero"`
	// Idle is the wait for new work, or nil when the run does not wait. A finished run keeps it.
	Idle *Idle `json:"idle,omitempty"`
	// Degraded holds the calls of providers that fail, by call name (one of the Call constants), until they work again.
	Degraded map[string]Degradation `json:"degraded,omitempty"`
	// Attention holds what needs the user now, in the order it came up.
	Attention []Attention `json:"attention,omitempty"`
	// Backlog is the backlog as last observed.
	Backlog Backlog `json:"backlog"`
	// Run is the lifecycle of the run.
	Run Run `json:"run"`
}

// Watch is what the waits for new work of a run came to, kept after each of them is over.
type Watch struct {
	// Started holds the numbers of the issues whose workers were asked for while the run waited for new work, in order.
	Started []int `json:"started,omitempty"`
	// Total is how long the run waited for new work in the waits that are over, a wait that was cut short by a resumed
	// run not counted.
	Total time.Duration `json:"total,omitempty"`
}

// Backlog is the backlog of a repository as last observed. The zero Backlog has not been observed yet.
type Backlog struct {
	// ObservedAt is the time of the last backlog_observed event, zero until the backlog is observed.
	ObservedAt time.Time `json:"observed_at,omitzero"`
	// Tasks holds the facts of the observed issues by number. Once a read is closed it holds only the issues in
	// Scope.
	Tasks map[int]TaskObserved `json:"tasks,omitempty"`
	// Pending holds the issues observed by task_observed events since the last backlog_observed event: the read in
	// progress. A backlog_observed event may only name these, or issues it lists as unchanged, and empties it.
	// Tasks keeps the facts of the last closed read until then.
	Pending *PendingTasks `json:"pending,omitempty"`
	// Repo is the repository as "owner/repo".
	Repo string `json:"repo,omitempty"`
	// Milestone is the title of the milestone the backlog is limited to, or empty for all open issues.
	Milestone string `json:"milestone,omitempty"`
	// Viewer is the login of the user muster acts as.
	Viewer string `json:"viewer,omitempty"`
	// OpenIssues are the numbers of every open issue of the repository, in any milestone.
	OpenIssues []int `json:"open_issues,omitempty"`
	// Scope are the numbers of the issues in scope, as listed by the last backlog_observed event.
	Scope []int `json:"scope,omitempty"`
	// Observed is true once a backlog_observed event has been reduced.
	Observed bool `json:"observed"`
	// Stale is true when something happened since the last read that may have changed the backlog: a worker reached its
	// end, or a pull request was merged or closed. Nothing is decided before the backlog is read again.
	Stale bool `json:"stale,omitempty"`
}

// PendingTasks is the facts of the issues a read of the backlog observed so far, newest first. It is an immutable list:
// adding an issue returns a new list that shares the older ones, so a state never sees a task that a later event
// added, and an event costs no copy of what is there. The nil list is empty.
type PendingTasks struct {
	prev *PendingTasks
	task TaskObserved
}

// add returns the list with t added to it. It does not change l.
func (l *PendingTasks) add(t *TaskObserved) *PendingTasks {
	return &PendingTasks{prev: l, task: *t}
}

// latest returns the facts of each issue in the list by number; an issue observed twice has its newest facts.
func (l *PendingTasks) latest() map[int]TaskObserved {
	out := make(map[int]TaskObserved)

	for n := l; n != nil; n = n.prev {
		if _, ok := out[n.task.Number]; !ok {
			out[n.task.Number] = n.task
		}
	}

	return out
}

// Numbers returns the numbers of the issues in the list, in the order they were first observed.
func (l *PendingTasks) Numbers() []int {
	var all []int

	for n := l; n != nil; n = n.prev {
		all = append(all, n.task.Number)
	}

	slices.Reverse(all)

	seen := make(map[int]struct{}, len(all))
	out := make([]int, 0, len(all))

	for _, n := range all {
		if _, ok := seen[n]; !ok {
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}

	return out
}

// MarshalJSON encodes the list as the numbers of its issues, for people to read. The facts are not encoded, so a State
// does not decode back into the same value.
func (l *PendingTasks) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(l.Numbers())
	if err != nil {
		return nil, fmt.Errorf("failed to encode the pending tasks: %w", err)
	}

	return b, nil
}

// Run is the lifecycle of a run.
type Run struct {
	// StartedAt is the time of the run_started event, zero until the run starts. Resuming does not change it.
	StartedAt time.Time `json:"started_at,omitzero"`
	// FinishedAt is the time of the run_finished event, zero while the run is not finished.
	FinishedAt time.Time `json:"finished_at,omitzero"`
	// FinishReason is the reason given by the run_finished event.
	FinishReason string `json:"finish_reason,omitempty"`
	// Config is the configuration the run was started, or last resumed, with.
	Config RunConfig `json:"config"`
	// Started is true once a run_started event has been reduced.
	Started bool `json:"started"`
	// Finished is true once a run_finished event has been reduced, until the run is resumed.
	Finished bool `json:"finished"`
}

// active reports whether the run is started and not finished.
func (r *Run) active() bool { return r.Started && !r.Finished }
