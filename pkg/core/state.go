package core

import "time"

// State is everything muster knows about a run, built by reducing its events in order.
// The zero State is a run that has not started yet.
type State struct {
	// Run is the lifecycle of the run.
	Run Run `json:"run"`
}

// Run is the lifecycle of a run.
type Run struct {
	// StartedAt is the time of the run_started event, zero until the run starts.
	StartedAt time.Time `json:"started_at,omitzero"`
	// FinishedAt is the time of the run_finished event, zero while the run is not finished.
	FinishedAt time.Time `json:"finished_at,omitzero"`
	// FinishReason is the reason given by the run_finished event.
	FinishReason string `json:"finish_reason,omitempty"`
	// Config is the configuration the run was started with.
	Config RunConfig `json:"config"`
	// Started is true once a run_started event has been reduced.
	Started bool `json:"started"`
	// Finished is true once a run_finished event has been reduced.
	Finished bool `json:"finished"`
}
