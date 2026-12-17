package core

import (
	"encoding/json"
	"time"
)

// SchemaVersion is the version of the event format written to the log. A log line with another version is rejected.
const SchemaVersion = 1

// EventType names the kind of an event and decides how its payload is decoded.
type EventType string

// Event types.
const (
	// EventRunStarted starts a run. Its payload is RunStarted.
	EventRunStarted EventType = "run_started"
	// EventRunFinished ends a run. Its payload is RunFinished.
	EventRunFinished EventType = "run_finished"
)

// Event is one entry of a run's event log.
type Event struct {
	// Time is when the event was recorded, taken from the store's clock.
	Time time.Time `json:"time"`
	// Type names the kind of event.
	Type EventType `json:"type"`
	// Payload holds the event's data as JSON; its shape depends on Type.
	Payload json.RawMessage `json:"payload"`
	// Seq is the position of the event in the log: 1 for the first event, then 2, 3 and so on without gaps.
	Seq uint64 `json:"seq"`
	// Version is the schema version of the event, SchemaVersion when written by this build.
	Version int `json:"v"`
}

// RunConfig is the configuration a run was started with. The notify command is left out on purpose:
// it may carry a token or a webhook URL, and the log is not a place for secrets.
type RunConfig struct {
	// Rounds is the number of review rounds per issue, or nil when the worker chooses.
	Rounds *int `json:"rounds,omitempty"`
	// Repo is the repository as "owner/repo".
	Repo string `json:"repo"`
	// Milestone is the milestone title or number the run is limited to, or empty for all open issues.
	Milestone string `json:"milestone,omitempty"`
	// PermissionMode is the permission mode of the workers.
	PermissionMode string `json:"permission_mode"`
	// Parallel is the number of workers running at once.
	Parallel int `json:"parallel"`
	// UpdateEvery is the number of minutes between progress updates.
	UpdateEvery int `json:"update_every"`
	// IdleExit is the number of minutes to wait for new work once the queue is empty.
	IdleExit int `json:"idle_exit"`
	// NoMerge is true when passing pull requests are not merged.
	NoMerge bool `json:"no_merge"`
}

// RunStarted is the payload of EventRunStarted.
type RunStarted struct {
	// Config is the configuration of the run.
	Config RunConfig `json:"config"`
}

// RunFinished is the payload of EventRunFinished.
type RunFinished struct {
	// Reason says why the run ended, for example "done" or "interrupted". It may be empty.
	Reason string `json:"reason,omitempty"`
}
