// Package replaytest replays event logs through core.Reduce and compares the outcome with golden files.
//
// A replay test keeps a log in testdata and the expected outcome next to it:
//
//	var update = flag.Bool("update", false, "rewrite golden files from the replayed event logs")
//
//	func TestReplay(t *testing.T) {
//		replaytest.Run(t, "testdata/replay/started.jsonl", "testdata/replay/started.golden.json", *update)
//	}
//
// The package registers no flags: the calling test package owns its -update flag (or any other switch) and passes
// its value to Run, which then writes the golden files from the current reducer.
package replaytest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// Step holds the commands Reduce returned for one event.
type Step struct {
	// Commands are the commands returned for the event.
	Commands []core.Command `json:"commands"`
	// Seq is the sequence number of the event.
	Seq uint64 `json:"seq"`
}

// Result is the outcome of a replay: the final state and, for every event that produced commands, those commands.
type Result struct {
	// Steps lists the events that produced commands, in log order.
	Steps []Step `json:"steps"`
	// State is the state after the last event.
	State core.State `json:"state"`
}

// Replay reduces events in order, starting from the zero core.State.
// It returns an error naming the event if Reduce rejects one.
func Replay(events []core.Event) (Result, error) {
	res := Result{Steps: []Step{}}

	for _, e := range events {
		s, cmds, err := core.Reduce(res.State, e)
		if err != nil {
			return Result{}, fmt.Errorf("failed to replay: %w", err)
		}

		res.State = s

		if len(cmds) > 0 {
			res.Steps = append(res.Steps, Step{Seq: e.Seq, Commands: cmds})
		}
	}

	return res, nil
}

// Golden loads the event log at logPath, replays it and returns the result as indented JSON ending in a newline,
// the content of a golden file.
func Golden(logPath string) ([]byte, error) {
	events, err := store.Load(logPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load %s: %w", logPath, err)
	}

	res, err := Replay(events)
	if err != nil {
		return nil, err
	}

	out, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("failed to encode replay result: %w", err)
	}

	return append(out, '\n'), nil
}

// Run replays the event log at logPath and fails tb unless the result equals the golden file at goldenPath.
// When update is true it writes the golden file instead, creating its directory if needed.
func Run(tb testing.TB, logPath, goldenPath string, update bool) {
	tb.Helper()

	got, err := Golden(logPath)
	require.NoError(tb, err)

	if update {
		require.NoError(tb, os.MkdirAll(filepath.Dir(goldenPath), 0o750))
		require.NoError(tb, os.WriteFile(goldenPath, got, 0o600))

		return
	}

	want, err := os.ReadFile(goldenPath)
	require.NoError(tb, err, "missing golden file: run the test in update mode (-update) to create it")

	if !bytes.Equal(want, got) {
		assert.Equal(tb, string(want), string(got), "replay of %s differs from %s (run in update mode (-update) to accept)",
			logPath, goldenPath)
	}
}
