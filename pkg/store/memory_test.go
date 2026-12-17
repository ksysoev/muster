package store

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestMemory_Append(t *testing.T) {
	tests := []struct {
		name        string
		typ         core.EventType
		wantErr     string
		wantPayload string
		payload     json.RawMessage
	}{
		{name: "object", typ: core.EventRunStarted, payload: json.RawMessage(`{ "config": {"repo": "o/r"} }`),
			wantPayload: `{"config":{"repo":"o/r"}}`},
		{name: "empty payload", typ: core.EventRunFinished, wantPayload: `{}`},
		{name: "empty type", payload: json.RawMessage(`{}`), wantErr: "empty type"},
		{name: "not JSON", typ: core.EventRunFinished, payload: json.RawMessage(`{`), wantErr: "invalid payload"},
		{name: "not an object", typ: core.EventRunFinished, payload: json.RawMessage(`[1]`), wantErr: "not a JSON object"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewMemory(newFakeClock())

			e, err := m.Append(context.Background(), tt.typ, tt.payload)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)

				events, rerr := m.ReadFrom(context.Background(), 0)
				require.NoError(t, rerr)
				assert.Empty(t, events, "nothing is recorded on error")

				return
			}

			require.NoError(t, err)
			assert.Equal(t, core.Event{
				Version: core.SchemaVersion, Seq: 1, Time: clockStart, Type: tt.typ, Payload: json.RawMessage(tt.wantPayload),
			}, e)
		})
	}
}

func TestMemory_ReadFrom(t *testing.T) {
	m := NewMemory(newFakeClock())

	wantTimes := make([]time.Time, 0, 3)

	for range 3 {
		e, err := m.Append(context.Background(), core.EventRunFinished, json.RawMessage(`{}`))
		require.NoError(t, err)

		wantTimes = append(wantTimes, e.Time)
	}

	assert.Equal(t, []time.Time{clockStart, clockStart.Add(time.Second), clockStart.Add(2 * time.Second)}, wantTimes)

	tests := []struct {
		name string
		want []uint64
		seq  uint64
	}{
		{name: "from zero", seq: 0, want: []uint64{1, 2, 3}},
		{name: "from one", seq: 1, want: []uint64{1, 2, 3}},
		{name: "from the middle", seq: 2, want: []uint64{2, 3}},
		{name: "from the last", seq: 3, want: []uint64{3}},
		{name: "past the end", seq: 4, want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			events, err := m.ReadFrom(context.Background(), tt.seq)
			require.NoError(t, err)

			var seqs []uint64

			times := []time.Time{}

			for _, e := range events {
				seqs = append(seqs, e.Seq)
				times = append(times, e.Time)
			}

			assert.Equal(t, tt.want, seqs)
			assert.Equal(t, wantTimes[len(wantTimes)-len(events):], times)
		})
	}
}

func TestMemory_ReturnsCopies(t *testing.T) {
	m := NewMemory(newFakeClock())

	appended, err := m.Append(context.Background(), core.EventRunFinished, json.RawMessage(`{"reason":"done"}`))
	require.NoError(t, err)

	appended.Payload[2] = 'X'

	read, err := m.ReadFrom(context.Background(), 0)
	require.NoError(t, err)
	require.Len(t, read, 1)

	read[0].Payload[2] = 'Y'

	again, err := m.ReadFrom(context.Background(), 0)
	require.NoError(t, err)
	assert.JSONEq(t, `{"reason":"done"}`, string(again[0].Payload))
}

func TestMemory_CanceledContext(t *testing.T) {
	m := NewMemory(newFakeClock())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := m.Append(ctx, core.EventRunFinished, nil)
	require.ErrorIs(t, err, context.Canceled)

	_, err = m.ReadFrom(ctx, 0)
	require.ErrorIs(t, err, context.Canceled)
}

func TestMemory_ConcurrentAppends(t *testing.T) {
	const writers, perWriter = 8, 25

	m := NewMemory(newFakeClock())

	var wg sync.WaitGroup

	for range writers {
		wg.Go(func() {
			for range perWriter {
				_, err := m.Append(context.Background(), core.EventRunFinished, json.RawMessage(`{}`))
				assert.NoError(t, err)
			}
		})
	}

	wg.Wait()

	events, err := m.ReadFrom(context.Background(), 0)
	require.NoError(t, err)
	require.Len(t, events, writers*perWriter)

	for i, e := range events {
		assert.Equal(t, uint64(i+1), e.Seq)
	}
}
