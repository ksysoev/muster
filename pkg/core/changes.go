package core

import (
	"fmt"
	"maps"
	"slices"
)

// ChangeKind is how an issue changed between two reads of the backlog.
type ChangeKind string

// Change kinds.
const (
	// ChangeNew is an issue that appeared in scope, also one that was gone before.
	ChangeNew ChangeKind = "new"
	// ChangeStatus is an issue whose status is another one.
	ChangeStatus ChangeKind = "changed"
	// ChangeGone is an issue that was closed or left the scope.
	ChangeGone ChangeKind = "gone"
)

// IssueChanged is the payload of EventIssueChanged.
type IssueChanged struct {
	// Kind is how the issue changed.
	Kind ChangeKind `json:"kind"`
	// Status is the status the issue has now, empty when it is gone.
	Status Status `json:"status,omitempty"`
	// Detail explains Status like QueueItem.Detail, empty when there is nothing to say.
	Detail string `json:"detail,omitempty"`
	// Worker is the short id of the session that still works on an issue that is gone, or empty.
	Worker string `json:"worker,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// BacklogChanges compares the backlog as it was last read with the issues the run has seen, s.Seen, and returns what
// changed, by issue number. Recording every change as an event makes them equal again.
//
// An issue that had a worker, or that could not be started, is no news any more. The exception is one that is gone while
// its worker is still active. Neither is one that the triage closes as a duplicate, which its verdict tells.
func BacklogChanges(s *State) []IssueChanged {
	if !s.Backlog.Observed || s.Seen == nil {
		return nil
	}

	rules := DefaultRules()
	queue := BuildQueue(&s.Backlog, &rules)
	inScope := make(map[int]bool, len(queue))

	var changes []IssueChanged

	for i := range queue {
		item := &queue[i]
		inScope[item.Number] = true

		// GitHub may still show an issue as open that muster closed a moment ago.
		t := s.Triage.Issues[item.Number]

		before, seen := s.Seen[item.Number]
		if _, taken := s.Workers[item.Number]; taken || (seen && before == item.Status) || t.closedLately() {
			continue
		}

		c := IssueChanged{Kind: ChangeStatus, Issue: item.Number, Status: item.Status}
		if !seen {
			c.Kind = ChangeNew
		}

		if item.Detail != "-" {
			c.Detail = item.Detail
		}

		changes = append(changes, c)
	}

	for issue := range s.Seen {
		w, taken := s.Workers[issue]

		// The session of a worker that is being started is not known yet, so the next read tells. What became of a duplicate
		// is told once it is recorded.
		if inScope[issue] || (taken && (!w.Active() || w.ID == "")) || s.closesDuplicate(issue) {
			continue
		}

		changes = append(changes, IssueChanged{Kind: ChangeGone, Issue: issue, Worker: w.ID})
	}

	slices.SortFunc(changes, func(a, b IssueChanged) int { return a.Issue - b.Issue })

	return changes
}

// settleSeen brings s.Seen up to date with queue, the backlog that was just read, as far as nobody is told: the first
// read of a run is what later ones are compared with, and what becomes of an issue that had a worker is followed
// silently, and so is what became of triaged, the issues that muster itself took the triage label from.
func (s *State) settleSeen(queue []QueueItem, triaged []int) {
	if !s.Run.Started {
		return
	}

	statuses := make(map[int]Status, len(queue))
	for i := range queue {
		statuses[queue[i].Number] = queue[i].Status
	}

	if s.Seen == nil {
		s.Seen = statuses

		return
	}

	s.Seen = maps.Clone(s.Seen)

	for issue := range s.Workers {
		w := s.Workers[issue]

		if status, ok := statuses[issue]; ok {
			s.Seen[issue] = status
		} else if !w.Active() {
			delete(s.Seen, issue)
		}
	}

	for _, issue := range triaged {
		if status, ok := statuses[issue]; ok {
			s.Seen[issue] = status
		}
	}
}

// applyIssueChanged records that the user was told of a change of an issue.
func applyIssueChanged(s *State, e *Event) error {
	var p IssueChanged
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	if s.Seen == nil {
		return invalidEvent(e, "no backlog was read yet")
	}

	_, seen := s.Seen[p.Issue]

	switch p.Kind {
	case ChangeNew, ChangeStatus, ChangeGone:
	default:
		return invalidEvent(e, fmt.Sprintf("unknown kind %q", p.Kind))
	}

	if seen == (p.Kind == ChangeNew) {
		return invalidEvent(e, fmt.Sprintf("issue #%d cannot be %s", p.Issue, p.Kind))
	}

	if p.Kind != ChangeGone && !slices.Contains(Statuses(), p.Status) {
		return invalidEvent(e, fmt.Sprintf("unknown status %q", p.Status))
	}

	s.Seen = maps.Clone(s.Seen)

	if p.Kind == ChangeNew && !slices.Contains(s.Added, p.Issue) {
		s.Added = append(slices.Clone(s.Added), p.Issue)
	}

	if p.Kind == ChangeGone {
		delete(s.Seen, p.Issue)
	} else {
		s.Seen[p.Issue] = p.Status
	}

	return nil
}
