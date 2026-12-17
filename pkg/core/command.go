package core

import "encoding/json"

// CommandType names the kind of a command and decides how its payload is decoded.
type CommandType string

// Command is an action Reduce asks the executor to perform through a port.
// No event of the current set produces a command yet; workers, pull requests and notifications will.
type Command struct {
	// ID identifies the command. It is derived from the state that produced it, so the same log always
	// yields the same IDs and a command can be recognized after a crash.
	ID string `json:"id"`
	// Type names the kind of command.
	Type CommandType `json:"type"`
	// Payload holds the command's data as JSON; its shape depends on Type.
	Payload json.RawMessage `json:"payload,omitempty"`
}
