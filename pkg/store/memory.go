package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/ksysoev/muster/pkg/core"
)

var _ core.Store = (*Memory)(nil)

// Memory is an event log kept in memory and lost when the process exits. It numbers, stamps and returns events
// exactly like Log, so code that records observations can run without a log on disk, as "muster plan" does.
// It implements core.Store and is safe for use by several goroutines.
type Memory struct {
	clock  core.Clock
	events []core.Event
	mu     sync.Mutex
}

// NewMemory returns an empty in-memory event log whose event times are read from clock.
func NewMemory(clock core.Clock) *Memory {
	return &Memory{clock: clock}
}

// Append records an event of type typ with payload, stamped with the next sequence number, SchemaVersion and the
// clock's time in UTC. An empty payload is stored as {}; any other payload must be a JSON object and is stored
// compacted. On error nothing is recorded.
func (m *Memory) Append(ctx context.Context, typ core.EventType, payload json.RawMessage) (core.Event, error) {
	if err := ctx.Err(); err != nil {
		return core.Event{}, fmt.Errorf("failed to append event: %w", err)
	}

	if typ == "" {
		return core.Event{}, errors.New("failed to append event: empty type")
	}

	if len(payload) == 0 {
		payload = json.RawMessage("{}")
	}

	var compact bytes.Buffer
	if err := json.Compact(&compact, payload); err != nil {
		return core.Event{}, fmt.Errorf("failed to append event: invalid payload: %w", err)
	}

	if !isObject(compact.Bytes()) {
		return core.Event{}, errors.New("failed to append event: invalid payload: not a JSON object")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	e := core.Event{
		Version: core.SchemaVersion,
		Seq:     uint64(len(m.events)) + 1,
		Time:    m.clock.Now().UTC(),
		Type:    typ,
		Payload: compact.Bytes(),
	}

	m.events = append(m.events, e)
	e.Payload = slices.Clone(e.Payload)

	return e, nil
}

// ReadFrom returns, in order, a copy of every event with a sequence number of at least seq.
func (m *Memory) ReadFrom(ctx context.Context, seq uint64) ([]core.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("failed to read events: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var events []core.Event

	for _, e := range m.events {
		if e.Seq >= seq {
			e.Payload = slices.Clone(e.Payload)
			events = append(events, e)
		}
	}

	return events, nil
}
