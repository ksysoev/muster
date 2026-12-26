package core

import "time"

const (
	// MaxLimitWait is the longest that a run waits for a usage limit to reset. Issues that would have to wait longer are
	// left to the user at once.
	MaxLimitWait = 6 * time.Hour
	// minLimitWait is the shortest that a run waits, so that a limit that is still reported after its reset does not start
	// one session after the other. A reset that is past for longer is not believed.
	minLimitWait = 5 * time.Minute
)

// UsageLimit is a limit on what the user's account may use of an agent, as an adapter reports it.
type UsageLimit struct {
	// ResetsAt is when the limit is over, zero when not known.
	ResetsAt time.Time `json:"resets_at,omitzero"`
	// Name is what the agent calls the limit, such as "weekly limit".
	Name string `json:"name"`
}

// UsageLimitError is returned by an adapter when a session failed because a usage limit was reached. Callers find it with
// errors.As.
type UsageLimitError struct {
	// Err is the error of the session. Its message names the limit.
	Err error
	// Limit is the limit that was reached.
	Limit UsageLimit
}

// Error returns the message of the session's error, or names the limit when there is none.
func (e *UsageLimitError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}

	return "usage limit reached: " + e.Limit.Name
}

// Unwrap returns the error of the session.
func (e *UsageLimitError) Unwrap() error { return e.Err }

// TriageLimit is a usage limit that keeps the triage from starting sessions.
type TriageLimit struct {
	// Since is when a session ended at the limit.
	Since time.Time `json:"since,omitzero"`
	// Until is when the triage goes on, which the run waits for. It is zero when the issues are left to the user instead.
	Until time.Time `json:"until,omitzero"`
	UsageLimit
}

// Waits reports whether the run waits for the end of the limit.
func (l *TriageLimit) Waits() bool { return !l.Until.IsZero() }

// over reports whether sessions may be started again at the time now. When the reset is not known, that is never so.
func (l *TriageLimit) over(now time.Time) bool {
	end := l.ResetsAt
	if l.Waits() {
		end = l.Until
	}

	return !end.IsZero() && !now.Before(end)
}

// newTriageLimit returns what follows for the triage from limit, at which a session ended at the time at: the run waits
// for a reset within MaxLimitWait and for no other. One that was over long before the session ended is taken as not known:
// the limit still holds, and a run that believed it would try again for ever.
func newTriageLimit(limit *UsageLimit, at time.Time) *TriageLimit {
	l := &TriageLimit{Since: at, UsageLimit: *limit}
	if limit.ResetsAt.Before(at.Add(-minLimitWait)) {
		l.ResetsAt = time.Time{}
	}

	if l.ResetsAt.IsZero() || limit.ResetsAt.Sub(at) > MaxLimitWait {
		return l
	}

	l.Until = at.Add(minLimitWait)
	if limit.ResetsAt.After(l.Until) {
		l.Until = limit.ResetsAt
	}

	return l
}

// TriageLimited returns the usage limit that keeps the triage of a run from starting sessions, or false when there is none
// or the run does not triage.
func TriageLimited(s *State) (TriageLimit, bool) {
	if !s.Run.Config.Triage || s.Triage.Limit == nil {
		return TriageLimit{}, false
	}

	return *s.Triage.Limit, true
}

// TriageWaitOver reports whether the run waited for a usage limit to reset and its time has come at the time now. The next
// read of the backlog ends the wait.
func TriageWaitOver(s *State, now time.Time) bool {
	l, limited := TriageLimited(s)

	return limited && l.Waits() && l.over(now)
}

// WaitingForLimit returns the issues, in queue order, that are judged once a usage limit is reset, which the run waits for.
func WaitingForLimit(s *State) []int {
	if l, limited := TriageLimited(s); !limited || !l.Waits() {
		return nil
	}

	var issues []int

	for _, task := range newSchedule(s).untriaged() {
		issues = append(issues, task.Issue)
	}

	return issues
}

// noVerdict records that the session that ended gave no verdict on issue that can be used, for reason. At a usage limit
// that is no try: the issue waits for the next session or, when the run does not wait for the reset, is the user's.
func (s *State) noVerdict(issue int, reason string, limit *TriageLimit) {
	t := s.Triage.Issues[issue]

	if limit != nil {
		s.Triage.Limit = limit

		if limit.Waits() {
			return
		}

		t.Limited = true
	} else {
		t.Tries++
	}

	t.Reason = reason
	s.setTriaged(issue, &t)
}

// endLimit forgets the usage limit of the triage when it is over at the time now.
func (s *State) endLimit(now time.Time) {
	if s.Triage.Limit != nil && s.Triage.Limit.over(now) {
		s.Triage.Limit = nil
	}
}

// resumeLimit prepares the usage limit of the triage for a run that goes on at the time at with the configuration cfg: the
// run goes on waiting for a reset that is still to come, and what was left to the user is tried again. The limit of one
// agent says nothing about another.
func (s *State) resumeLimit(at time.Time, cfg *RunConfig) {
	l := s.Triage.Limit
	if l != nil && (!l.Waits() || l.over(at) || cfg.Agent != s.Run.Config.Agent) {
		s.Triage.Limit = nil
	}
}
