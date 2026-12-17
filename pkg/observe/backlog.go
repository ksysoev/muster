// Package observe turns what muster reads from the outside world into events. It reads through core's ports and
// appends to a core.Store, so core itself stays free of I/O.
package observe

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// readTimeout limits one read of the backlog, which may take many calls, so that a tracker that hangs does not stop the
// run from watching its workers.
const readTimeout = 2 * time.Minute

// ErrUnreadable is wrapped by the error Backlog returns when the tracker fails. Nothing is recorded then.
var ErrUnreadable = errors.New("failed to read the backlog")

// Backlog reads the backlog of repo in scope of milestone (a title or number, empty for every open issue) through
// t and records it in s: one task_observed event per issue in scope, in ascending issue number, then the
// backlog_observed event that closes the read. last is the backlog as s has it so far: issues whose facts are still the
// same are only named by the closing event, so that reading often does not swell the log. Nothing is appended when the
// read fails. When the store fails part way, the task_observed events appended before the failure stay in s, but
// backlog_observed is appended last, so the read is never closed: reducing the events leaves the backlog's scope as it
// was.
func Backlog(ctx context.Context, t core.Tracker, s core.Store, last *core.Backlog, repo, milestone string) error {
	readCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	read, err := t.ReadBacklog(readCtx, repo, milestone)
	if err != nil {
		return fmt.Errorf("%w of %s: %w", ErrUnreadable, repo, err)
	}

	tasks := slices.Clone(read.Tasks)
	slices.SortStableFunc(tasks, func(a, b core.TaskObserved) int { return cmp.Compare(a.Number, b.Number) })

	for i := range tasks {
		same, err := unchanged(last, &tasks[i])
		if err != nil {
			return err
		}

		if same {
			read.Backlog.Unchanged = append(read.Backlog.Unchanged, tasks[i].Number)

			continue
		}

		if err := appendEvent(ctx, s, core.EventTaskObserved, &tasks[i]); err != nil {
			return err
		}
	}

	return appendEvent(ctx, s, core.EventBacklogObserved, &read.Backlog)
}

// unchanged reports whether last has the same facts about the issue of t. They are compared as the log holds them.
func unchanged(last *core.Backlog, t *core.TaskObserved) (bool, error) {
	known, ok := last.Tasks[t.Number]
	if !ok {
		return false, nil
	}

	before, err := json.Marshal(&known)
	if err != nil {
		return false, fmt.Errorf("failed to encode issue #%d: %w", t.Number, err)
	}

	now, err := json.Marshal(t)
	if err != nil {
		return false, fmt.Errorf("failed to encode issue #%d: %w", t.Number, err)
	}

	return bytes.Equal(before, now), nil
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
