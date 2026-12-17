package replaytest

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

const startedLog = `{"v":1,"seq":1,"time":"2026-12-17T10:00:00Z","type":"run_started","payload":{"config":{"repo":"o/r"}}}` + "\n"

func writeFile(t *testing.T, name, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

func TestReplay(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		wantErr string
		events  []core.Event
		want    Result
	}{
		{name: "no events", want: Result{Steps: []Step{}}},
		{
			name: "started",
			events: []core.Event{
				{Version: 1, Seq: 1, Time: at, Type: core.EventRunStarted, Payload: json.RawMessage(`{"config":{"repo":"o/r"}}`)},
			},
			want: Result{Steps: []Step{}, State: core.State{Run: core.Run{
				Started: true, StartedAt: at, Config: core.RunConfig{Repo: "o/r"},
			}}},
		},
		{
			name: "rejected event",
			events: []core.Event{
				{Version: 1, Seq: 1, Time: at, Type: core.EventRunFinished, Payload: json.RawMessage(`{}`)},
			},
			wantErr: "run_finished (seq 1): run not started",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Replay(tt.events)

			if tt.wantErr != "" {
				require.ErrorIs(t, err, core.ErrInvalidEvent)
				assert.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGolden_Errors(t *testing.T) {
	_, err := Golden(writeFile(t, "corrupt.jsonl", "{nope\n"+startedLog))
	require.ErrorContains(t, err, "line 1")

	_, err = Golden(writeFile(t, "rejected.jsonl", startedLog+
		`{"v":1,"seq":2,"time":"2026-12-17T10:00:00Z","type":"run_started","payload":{}}`+"\n"))
	require.ErrorContains(t, err, "run already started")
}

func TestRun_Update(t *testing.T) {
	logPath := writeFile(t, "started.jsonl", startedLog)
	goldenPath := filepath.Join(t.TempDir(), "sub", "started.golden.json")

	Run(t, logPath, goldenPath, true)

	written, err := os.ReadFile(goldenPath)
	require.NoError(t, err)

	want, err := Golden(logPath)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(written))

	// Without update the freshly written golden file matches.
	Run(t, logPath, goldenPath, false)
}

func TestRun_Mismatch(t *testing.T) {
	logPath := writeFile(t, "started.jsonl", startedLog)
	goldenPath := writeFile(t, "started.golden.json", "{}\n")

	rec := &recorder{TB: t}
	Run(rec, logPath, goldenPath, false)

	assert.True(t, rec.failed, "a golden file that differs must fail the test")
}

// recorder is a testing.TB that records failures instead of failing the test.
type recorder struct {
	testing.TB
	failed bool
}

func (r *recorder) Errorf(string, ...any) { r.failed = true }

func (r *recorder) FailNow() { r.failed = true }

func (*recorder) Helper() {}

// TestPackage_RegistersNoFlags checks that importing replaytest leaves the flag namespace to the test package, so a
// test package that defines its own -update flag does not panic on a duplicate.
func TestPackage_RegistersNoFlags(t *testing.T) {
	assert.Nil(t, flag.Lookup("update"), "replaytest must not register an -update flag")
}
