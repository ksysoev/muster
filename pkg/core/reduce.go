package core

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ErrInvalidEvent is wrapped by every error Reduce returns: the event cannot be applied to the state.
var ErrInvalidEvent = errors.New("invalid event")

// Reduce applies event e to state s and returns the new state and the commands to execute.
// It is pure: it does no I/O, reads no clock, uses no randomness and does not modify s.
// It returns an error wrapping ErrInvalidEvent when the event has an unknown type or a payload that cannot be
// decoded, or does not fit the state, such as a second run_started or a run_finished before the run started.
// On error the returned state is s.
//
//nolint:gocritic // s and e are taken by value so that Reduce cannot change the caller's state or event
func Reduce(s State, e Event) (State, []Command, error) {
	// next is a copy of s. The apply functions change only its fields; they must copy any slice or map they change.
	next := s

	var err error

	switch e.Type {
	case EventRunStarted:
		err = applyRunStarted(&next.Run, &e)
	case EventRunFinished:
		err = applyRunFinished(&next.Run, &e)
	default:
		err = invalidEvent(&e, fmt.Sprintf("unknown event type %q", e.Type))
	}

	if err != nil {
		return s, nil, err
	}

	return next, nil, nil
}

// applyRunStarted records the start of the run and its configuration in run.
func applyRunStarted(run *Run, e *Event) error {
	if run.Started {
		return invalidEvent(e, "run already started")
	}

	var p RunStarted
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	run.Started = true
	run.StartedAt = e.Time
	run.Config = p.Config

	return nil
}

// applyRunFinished records the end of the run in run.
func applyRunFinished(run *Run, e *Event) error {
	if !run.Started {
		return invalidEvent(e, "run not started")
	}

	if run.Finished {
		return invalidEvent(e, "run already finished")
	}

	var p RunFinished
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	run.Finished = true
	run.FinishedAt = e.Time
	run.FinishReason = p.Reason

	return nil
}

// decodePayload decodes the payload of e into v. Unknown fields are ignored, so that a newer writer may add fields.
func decodePayload(e *Event, v any) error {
	if err := json.Unmarshal(e.Payload, v); err != nil {
		return fmt.Errorf("%w %s (seq %d): bad payload: %w", ErrInvalidEvent, e.Type, e.Seq, err)
	}

	return nil
}

// invalidEvent returns an error wrapping ErrInvalidEvent that names the event's type and sequence number.
func invalidEvent(e *Event, reason string) error {
	return fmt.Errorf("%w %s (seq %d): %s", ErrInvalidEvent, e.Type, e.Seq, reason)
}
