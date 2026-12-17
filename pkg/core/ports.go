package core

import (
	"context"
	"encoding/json"
	"time"
)

// Store is the event log of one run.
//
// The store assigns sequence numbers: the first event gets 1 and every later one the previous number plus one,
// without gaps. It also stamps each event with SchemaVersion and the time from its clock.
// Implementations must be safe for use by several goroutines.
type Store interface {
	// Append records an event of type typ with the given JSON payload and returns it as stored.
	// It returns only once the event is durable; on error nothing is recorded.
	Append(ctx context.Context, typ EventType, payload json.RawMessage) (Event, error)
	// ReadFrom returns, in order, every event whose sequence number is at least seq.
	// A seq of 0 or 1 returns the whole log; a seq past the end returns no events.
	ReadFrom(ctx context.Context, seq uint64) ([]Event, error)
}

// Clock tells the time. It is a port so that time can be fixed in tests and is never read inside Reduce.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
}
