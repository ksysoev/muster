package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Provider names a program muster reads its facts through.
type Provider string

// Providers.
const (
	// ProviderGitHub is the GitHub CLI, gh.
	ProviderGitHub Provider = "gh"
	// ProviderAgent is the worker agent's own program, as the runtime runs it.
	ProviderAgent Provider = "agent"
)

// Calls are the reads of a provider that the run makes again and again. A failure of one is recorded as
// EventProviderDegraded and its end as EventProviderRecovered.
const (
	// CallAgents is the list of the agent's sessions, which tells how the workers are and whether a start left a session.
	CallAgents = "agent sessions"
	// CallBacklog is the read of the backlog from GitHub.
	CallBacklog = "gh backlog"
	// CallPullRequests is the read of the pull requests of finished workers from GitHub, for their state and the merge
	// gate.
	CallPullRequests = "gh pull requests"
	// CallTriage is what the triage reads and changes on GitHub, a refusal of a single change aside.
	CallTriage = "gh triage"
)

// The names of the provider and call of the agent's sessions in logs written before they were agent-neutral. Such logs
// are replayed as ProviderAgent and CallAgents.
const (
	// legacyProviderClaude is what ProviderAgent was recorded as.
	legacyProviderClaude Provider = "claude"
	// legacyCallAgents is what CallAgents was recorded as.
	legacyCallAgents = "claude agents"
)

// MaxRetryDelay is the longest wait before a failed call is made again.
const MaxRetryDelay = 5 * time.Minute

// maxErrorLength is the most runes LastLine keeps of an error.
const maxErrorLength = 200

// ProviderDegraded is the payload of EventProviderDegraded.
type ProviderDegraded struct {
	// RetryAt is when the call is made again, zero when not known.
	RetryAt time.Time `json:"retry_at,omitzero"`
	// Provider is the provider whose call failed.
	Provider Provider `json:"provider"`
	// Call names the call, one of the Call constants.
	Call string `json:"call"`
	// Error is the last line of the call's error, see LastLine.
	Error string `json:"error"`
	// RateLimited is true when GitHub refused the call because of its rate limit.
	RateLimited bool `json:"rate_limited,omitempty"`
}

// ProviderRecovered is the payload of EventProviderRecovered.
type ProviderRecovered struct {
	// Provider is the provider whose call works again.
	Provider Provider `json:"provider"`
	// Call names the call, one of the Call constants.
	Call string `json:"call"`
}

// Degradation is a call that has failed since Since and not worked since: a streak of failures.
type Degradation struct {
	// Since is when the first failure of the streak was recorded.
	Since time.Time `json:"since"`
	// RetryAt is when the call is made again, zero when not known.
	RetryAt time.Time `json:"retry_at,omitzero"`
	// Provider is the provider of the call.
	Provider Provider `json:"provider"`
	// Call names the call.
	Call string `json:"call"`
	// Error is the error of the last failure.
	Error string `json:"error"`
	// Failures is the number of failures of the streak, 1 for the first.
	Failures int `json:"failures"`
	// RateLimited is true when the last failure was because of GitHub's rate limit.
	RateLimited bool `json:"rate_limited,omitempty"`
}

// degraded returns the streak of failures of call, if it has one.
func (s *State) degraded(call string) (Degradation, bool) {
	d, ok := s.Degraded[call]

	return d, ok
}

// RateLimitError is returned by an adapter of GitHub when GitHub refused a call because of its rate limit. Callers find
// it with errors.As.
type RateLimitError struct {
	// Reset is when GitHub takes calls again, zero when not known.
	Reset time.Time
	// Err is the error of the call.
	Err error
}

// Error says that GitHub's rate limit was hit, until when if that is known, and what the call failed with.
func (e *RateLimitError) Error() string {
	msg := "GitHub rate limit exceeded"
	if !e.Reset.IsZero() {
		msg += " until " + e.Reset.UTC().Format(time.RFC3339)
	}

	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}

	return msg
}

// Unwrap returns the error of the call.
func (e *RateLimitError) Unwrap() error { return e.Err }

// LastLine returns the last line of err's message that is not blank, without surrounding white space and at most 200
// runes long, cut at the front: what a provider said last is what tells why it failed. It returns "unknown error" when there is no such
// line.
func LastLine(err error) string {
	if err == nil {
		return "unknown error"
	}

	lines := strings.Split(err.Error(), "\n")
	for _, line := range slices.Backward(lines) {
		line := strings.TrimSpace(line)
		if line == "" {
			continue
		}

		// The provider's own words come last, after what muster put in front of them.
		if runes := []rune(line); len(runes) > maxErrorLength {
			line = "…" + string(runes[len(runes)-maxErrorLength+1:])
		}

		return line
	}

	return "unknown error"
}

// RetryDelay returns how long to wait before a call that has failed failures times in a row is made again: base after
// the first failure, doubled after each further one, and never more than maxDelay. It returns base, capped at maxDelay,
// when failures is less than 1.
func RetryDelay(failures int, base, maxDelay time.Duration) time.Duration {
	d := base
	for i := 1; i < failures && d < maxDelay; i++ {
		d *= 2
	}

	return min(d, maxDelay)
}

// applyProviderDegraded records a failure of a call: it starts a streak or adds to the one going on.
func applyProviderDegraded(s *State, e *Event) error {
	var p ProviderDegraded
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	return s.degrade(e, &p)
}

// degrade records the failure p of a call, recorded by e.
func (s *State) degrade(e *Event, p *ProviderDegraded) error {
	if p.Provider == "" || p.Call == "" {
		return invalidEvent(e, "provider and call must be given")
	}

	provider, call := currentProvider(p.Provider), currentCall(p.Call)

	d, ok := s.degraded(call)
	if !ok {
		d = Degradation{Since: e.Time, Provider: provider, Call: call}
	}

	d.Error, d.RetryAt, d.RateLimited = p.Error, p.RetryAt, p.RateLimited
	d.Failures++

	s.Degraded = maps.Clone(s.Degraded)
	if s.Degraded == nil {
		s.Degraded = make(map[string]Degradation, 1)
	}

	s.Degraded[call] = d

	return nil
}

// currentProvider returns the name provider has now, which differs from the one a log written before agent-neutral
// names recorded.
func currentProvider(provider Provider) Provider {
	if provider == legacyProviderClaude {
		return ProviderAgent
	}

	return provider
}

// currentCall returns the name call has now, which differs from the one a log written before agent-neutral names
// recorded.
func currentCall(call string) string {
	if call == legacyCallAgents {
		return CallAgents
	}

	return call
}

// applyProviderRecovered records that a call works again, which ends its streak of failures.
func applyProviderRecovered(s *State, e *Event) error {
	var p ProviderRecovered
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	return s.endStreak(e, p.Call)
}

// endStreak ends the streak of failures of the call named name, recorded by e. The name may be one a log written before
// agent-neutral names recorded.
func (s *State) endStreak(e *Event, name string) error {
	call := currentCall(name)
	if _, ok := s.degraded(call); !ok {
		return invalidEvent(e, fmt.Sprintf("%q is not failing", name))
	}

	s.Degraded = maps.Clone(s.Degraded)
	delete(s.Degraded, call)

	if len(s.Degraded) == 0 {
		s.Degraded = nil
	}

	return nil
}

// applyWorkersUnreadable records the event of older versions that the workers' states cannot be read as a failure of
// CallAgents, under the names those versions gave it.
func applyWorkersUnreadable(s *State, e *Event) error {
	var p WorkersUnreadable
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	return s.degrade(e, &ProviderDegraded{Provider: legacyProviderClaude, Call: legacyCallAgents, Error: p.Reason})
}

// applyWorkersReadable records the event of older versions that the workers' states can be read again as the end of
// the failures of CallAgents, under the name those versions gave it.
func applyWorkersReadable(s *State, e *Event) error {
	return s.endStreak(e, legacyCallAgents)
}

// forgetDegraded drops, when the run is resumed, the streaks of failures the user has not been told of: the time without
// muster does not count. A streak whose attention item is open goes on.
func (s *State) forgetDegraded() {
	if len(s.Degraded) == 0 {
		return
	}

	s.Degraded = maps.Clone(s.Degraded)
	maps.DeleteFunc(s.Degraded, func(_ string, d Degradation) bool {
		return !s.hasItem("", degradedKind(d.Provider))
	})

	if len(s.Degraded) == 0 {
		s.Degraded = nil
	}
}

// degradedKind returns the kind of the attention item of a streak of failures of provider.
func degradedKind(provider Provider) AttentionKind {
	if provider == ProviderAgent {
		return AttentionUnreadable
	}

	return AttentionGitHubUnreadable
}

// gitHubDegraded returns the streak of failures of a call of GitHub that began first, if there is one. Of streaks that
// began at the same time, the one of the call that sorts first is taken.
func (s *State) gitHubDegraded() (Degradation, bool) {
	var (
		first Degradation
		found bool
	)

	for _, call := range slices.Sorted(maps.Keys(s.Degraded)) {
		d := s.Degraded[call]
		if d.Provider != ProviderGitHub {
			continue
		}

		if !found || d.Since.Before(first.Since) {
			first, found = d, true
		}
	}

	return first, found
}
