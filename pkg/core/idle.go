package core

import "time"

// Idle is the wait for new work of a run that has nothing left to do.
type Idle struct {
	// StartedAt is when the wait began.
	StartedAt time.Time `json:"started_at"`
	// Until is when the wait ends.
	Until time.Time `json:"until"`
	// Expired is true once the time ran out. The backlog is read one last time then.
	Expired bool `json:"expired,omitempty"`
}

// IdleStarted is the payload of EventIdleStarted.
type IdleStarted struct {
	// Until is when the wait ends.
	Until time.Time `json:"until"`
}

// WaitForWork is the payload of CommandWaitForWork.
type WaitForWork struct {
	// Minutes is how long to wait.
	Minutes int `json:"minutes"`
}

// WaitsForWork reports whether the run waits for new work and its time has not run out.
func WaitsForWork(s *State) bool { return s.Idle != nil && !s.Idle.Expired }

// IdleOver reports whether the time in which the run waits for new work has run out at the time now, which is not
// recorded yet. It does not while a worker is being started, as that ends the wait once the session is known,
// nor while issues are being triaged, as one that is accepted does.
func IdleOver(s *State, now time.Time) bool {
	if !WaitsForWork(s) || now.Before(s.Idle.Until) {
		return false
	}

	active, _, _ := countWorkers(s)

	return active == 0 && len(s.Triage.Judging) == 0 && len(newSchedule(s).untriaged()) == 0
}

// waitOrFinish returns what a run that has nothing left to do does: wait for new work, for as long as its configuration
// says, and then finish for reason.
func waitOrFinish(s *State, reason string) ([]Command, error) {
	switch {
	case s.Run.Config.IdleExit <= 0 || (s.Idle != nil && s.Idle.Expired):
		return finishCommand(reason)
	case s.Idle != nil:
		return nil, nil
	}

	cmd, err := newCommand("wait_for_work", CommandWaitForWork, WaitForWork{Minutes: s.Run.Config.IdleExit})
	if err != nil {
		return nil, err
	}

	return []Command{cmd}, nil
}

// applyIdleStarted records that the run waits for new work from now on.
func applyIdleStarted(s *State, e *Event) error {
	if !s.Run.active() {
		return invalidEvent(e, "run not active")
	}

	if s.Idle != nil {
		return invalidEvent(e, "the run already waits for new work")
	}

	var p IdleStarted
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	if p.Until.IsZero() {
		return invalidEvent(e, "no end of the wait")
	}

	s.Idle = &Idle{StartedAt: e.Time, Until: p.Until}

	return nil
}

// applyIdleExpired records that no new work came up in time. An issue may have become ready since the last read of the
// backlog, so nothing is decided before the next one.
func applyIdleExpired(s *State, e *Event) error {
	if s.Idle == nil && s.startFailed() {
		// An older version did not hold follow-ups back: the wait that ended here for one went on there, and also
		// when the follow-up could not be started. Such a log must still replay.
		s.Backlog.Stale = true

		return nil
	}

	if !WaitsForWork(s) {
		return invalidEvent(e, "the run does not wait for new work")
	}

	s.Watch.Total += e.Time.Sub(s.Idle.StartedAt)

	idle := *s.Idle
	idle.Expired = true
	s.Idle = &idle
	s.Backlog.Stale = true

	return nil
}

// startFailed reports whether the worker of an issue could not be started.
func (s *State) startFailed() bool {
	for issue := range s.Workers {
		if s.Workers[issue].Phase == PhaseStartFailed {
			return true
		}
	}

	return false
}

// keepsWait reports whether a run that is resumed with the configuration cfg goes on with the wait of s. A run that came
// to its end by itself begins a new one when it runs out of work, and so does one that is to wait for another time.
func keepsWait(s *State, cfg *RunConfig) bool {
	if cfg.IdleExit != s.Run.Config.IdleExit {
		return false
	}

	return !s.Run.Finished || s.Run.FinishReason == ReasonInterrupted || s.Run.FinishReason == ReasonError
}

// stopWatching ends the wait for new work, if there is one that has not run out, at the time at, which is the zero time
// when nobody knows how long it lasted.
func (s *State) stopWatching(at time.Time) {
	if WaitsForWork(s) && !at.IsZero() {
		s.Watch.Total += at.Sub(s.Idle.StartedAt)
	}

	s.Idle = nil
}

// Watched returns how long the run waited for new work, counting a wait that is not over until the run's end or now.
func Watched(s *State, now time.Time) time.Duration {
	total := s.Watch.Total

	if WaitsForWork(s) {
		end := now
		if s.Run.Finished {
			end = s.Run.FinishedAt
		}

		total += max(end.Sub(s.Idle.StartedAt), 0)
	}

	return total
}
