// Package observe turns what muster reads from the outside world into events. It reads through core's ports and
// appends to a core.Store, so core itself stays free of I/O.
package observe

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/ksysoev/muster/pkg/core"
)

// Backlog reads the backlog of repo in scope of milestone (a title or number, empty for every open issue) through
// t and records it in s: one task_observed event per issue in scope, in ascending issue number, then the
// backlog_observed event that closes the read. Nothing is appended when the read fails. When the store fails part
// way, the task_observed events appended before the failure stay in s, but backlog_observed is appended last, so
// the read is never closed: reducing the events leaves the backlog's scope as it was.
func Backlog(ctx context.Context, t core.Tracker, s core.Store, repo, milestone string) error {
	read, err := t.ReadBacklog(ctx, repo, milestone)
	if err != nil {
		return fmt.Errorf("failed to read the backlog of %s: %w", repo, err)
	}

	tasks := slices.Clone(read.Tasks)
	slices.SortStableFunc(tasks, func(a, b core.TaskObserved) int { return cmp.Compare(a.Number, b.Number) })

	for i := range tasks {
		if err := appendEvent(ctx, s, core.EventTaskObserved, &tasks[i]); err != nil {
			return err
		}
	}

	return appendEvent(ctx, s, core.EventBacklogObserved, &read.Backlog)
}

// appendEvent appends an event of type typ with payload encoded as JSON to s.
func appendEvent(ctx context.Context, s core.Store, typ core.EventType, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to encode %s: %w", typ, err)
	}

	if _, err := s.Append(ctx, typ, raw); err != nil {
		return fmt.Errorf("failed to record %s: %w", typ, err)
	}

	return nil
}
