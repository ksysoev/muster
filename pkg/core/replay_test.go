package core_test

import (
	"flag"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core/replaytest"
)

// update makes TestReplay rewrite the golden files instead of comparing against them.
var update = flag.Bool("update", false, "rewrite golden files from the replayed event logs")

// replayLogs returns the event logs in testdata/replay.
func replayLogs(t *testing.T) []string {
	t.Helper()

	logs, err := filepath.Glob(filepath.Join("testdata", "replay", "*.jsonl"))
	require.NoError(t, err)
	require.NotEmpty(t, logs)

	return logs
}

// TestReplay replays every log in testdata/replay and compares the outcome with its golden file.
// Run with -update to rewrite the golden files.
func TestReplay(t *testing.T) {
	for _, log := range replayLogs(t) {
		t.Run(filepath.Base(log), func(t *testing.T) {
			replaytest.Run(t, log, strings.TrimSuffix(log, ".jsonl")+".golden.json", *update)
		})
	}
}

// TestReplay_Deterministic replays every log twice and checks the outputs are byte for byte the same.
func TestReplay_Deterministic(t *testing.T) {
	for _, log := range replayLogs(t) {
		t.Run(filepath.Base(log), func(t *testing.T) {
			first, err := replaytest.Golden(log)
			require.NoError(t, err)

			second, err := replaytest.Golden(log)
			require.NoError(t, err)

			assert.Equal(t, string(first), string(second))
		})
	}
}
