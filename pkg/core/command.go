package core

import (
	"encoding/json"
	"time"
)

// CommandType names the kind of a command and decides how its payload is decoded.
type CommandType string

// Command types.
const (
	// CommandStartWorker starts a worker on an issue. Its payload is StartWorker.
	CommandStartWorker CommandType = "start_worker"
	// CommandFinishRun ends the run. Its payload is FinishRun.
	CommandFinishRun CommandType = "finish_run"
)

// Command is an action Reduce asks the executor to perform through a port.
type Command struct {
	// ID identifies the command. It is derived from the state that produced it, so the same log always
	// yields the same IDs and a command can be recognized after a crash.
	ID string `json:"id"`
	// Type names the kind of command.
	Type CommandType `json:"type"`
	// Payload holds the command's data as JSON; its shape depends on Type.
	Payload json.RawMessage `json:"payload,omitempty"`
}

// StartWorker is the payload of CommandStartWorker.
type StartWorker struct {
	// RequestedAt is when the start was first asked for. It is set only with Recover.
	RequestedAt time.Time `json:"requested_at,omitzero"`
	// Rounds is the number of review rounds, or nil when the worker chooses.
	Rounds *int `json:"rounds,omitempty"`
	// Repo is the repository as "owner/repo".
	Repo string `json:"repo"`
	// Name is the name of the worker's session.
	Name string `json:"name"`
	// Worktree is the name of the worker's git worktree, not its path.
	Worktree string `json:"worktree"`
	// PermissionMode is the permission mode of the worker.
	PermissionMode string `json:"permission_mode"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// Recover is true when an earlier start of this worker was cut short, so its session may exist already.
	Recover bool `json:"recover,omitempty"`
}

// FinishRun is the payload of CommandFinishRun.
type FinishRun struct {
	// Reason says why the run ends.
	Reason string `json:"reason"`
}
