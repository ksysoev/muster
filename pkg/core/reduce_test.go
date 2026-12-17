package core

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	startTime  = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	finishTime = time.Date(2026, 12, 17, 11, 30, 0, 0, time.UTC)
)

func event(seq uint64, typ EventType, at time.Time, payload string) Event {
	return Event{Version: SchemaVersion, Seq: seq, Time: at, Type: typ, Payload: json.RawMessage(payload)}
}

func startedState() State {
	return State{Run: Run{Started: true, StartedAt: startTime, Config: RunConfig{Repo: "o/r"}}}
}

func TestReduce(t *testing.T) {
	rounds := 2

	tests := []struct {
		name    string
		wantErr string
		event   Event
		want    State
		in      State
	}{
		{
			name: "run started",
			event: event(1, EventRunStarted, startTime,
				`{"config":{"repo":"o/r","milestone":"v1","parallel":3,"rounds":2,"update_every":10,"idle_exit":5,"permission_mode":"auto","no_merge":true}}`),
			want: State{Run: Run{Started: true, StartedAt: startTime, Config: RunConfig{
				Repo: "o/r", Milestone: "v1", Parallel: 3, Rounds: &rounds, UpdateEvery: 10, IdleExit: 5,
				PermissionMode: "auto", NoMerge: true,
			}}},
		},
		{
			name:  "run started ignores unknown payload fields",
			event: event(1, EventRunStarted, startTime, `{"config":{"repo":"o/r"},"extra":1}`),
			want:  startedState(),
		},
		{
			name:  "run finished",
			in:    startedState(),
			event: event(2, EventRunFinished, finishTime, `{"reason":"done"}`),
			want: State{Run: Run{
				Started: true, StartedAt: startTime, Config: RunConfig{Repo: "o/r"},
				Finished: true, FinishedAt: finishTime, FinishReason: "done",
			}},
		},
		{
			name:  "run finished without reason",
			in:    startedState(),
			event: event(2, EventRunFinished, finishTime, `{}`),
			want: State{Run: Run{
				Started: true, StartedAt: startTime, Config: RunConfig{Repo: "o/r"}, Finished: true, FinishedAt: finishTime,
			}},
		},
		{
			name:    "finish before start",
			event:   event(1, EventRunFinished, finishTime, `{}`),
			wantErr: "run_finished (seq 1): run not started",
		},
		{
			name:    "double start",
			in:      startedState(),
			event:   event(2, EventRunStarted, finishTime, `{"config":{}}`),
			wantErr: "run_started (seq 2): run already started",
		},
		{
			name: "double finish",
			in: State{Run: Run{
				Started: true, StartedAt: startTime, Finished: true, FinishedAt: finishTime,
			}},
			event:   event(3, EventRunFinished, finishTime, `{}`),
			wantErr: "run_finished (seq 3): run already finished",
		},
		{
			name:    "unknown type",
			event:   event(4, "task_exploded", startTime, `{}`),
			wantErr: `unknown event type "task_exploded"`,
		},
		{
			name:    "bad payload",
			event:   event(1, EventRunStarted, startTime, `{"config":{"parallel":"many"}}`),
			wantErr: "run_started (seq 1): bad payload",
		},
		{
			name:    "missing payload",
			in:      startedState(),
			event:   event(2, EventRunFinished, finishTime, ``),
			wantErr: "run_finished (seq 2): bad payload",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, cmds, err := Reduce(tt.in, tt.event)

			assert.Empty(t, cmds)

			if tt.wantErr != "" {
				require.ErrorIs(t, err, ErrInvalidEvent)
				assert.ErrorContains(t, err, tt.wantErr)
				assert.Equal(t, tt.in, got, "state must be unchanged on error")

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestReduce_DoesNotModifyInput(t *testing.T) {
	in := startedState()
	before := in

	out, _, err := Reduce(in, event(2, EventRunFinished, finishTime, `{"reason":"done"}`))

	require.NoError(t, err)
	assert.Equal(t, before, in)
	assert.True(t, out.Run.Finished)
}

func TestReduce_SameInputSameOutput(t *testing.T) {
	e := event(1, EventRunStarted, startTime, `{"config":{"repo":"o/r","parallel":2}}`)

	first, firstCmds, firstErr := Reduce(State{}, e)
	second, secondCmds, secondErr := Reduce(State{}, e)

	require.NoError(t, firstErr)
	require.NoError(t, secondErr)
	assert.Equal(t, first, second)
	assert.Equal(t, firstCmds, secondCmds)
}

// TestCore_NoIOClockOrRandomness guards the purity of core: no non-test file may import packages that do I/O or
// produce randomness, or read the wall clock.
func TestCore_NoIOClockOrRandomness(t *testing.T) {
	forbidden := []string{
		"os", "os/exec", "io/fs", "net", "net/http", "math/rand", "math/rand/v2", "crypto/rand", "syscall", "log", "log/slog",
	}

	files, err := filepath.Glob("*.go")
	require.NoError(t, err)

	fset := token.NewFileSet()

	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}

		src, err := os.ReadFile(name)
		require.NoError(t, err)

		f, err := parser.ParseFile(fset, name, src, parser.ImportsOnly|parser.ParseComments)
		require.NoError(t, err)

		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			assert.NotContains(t, forbidden, path, "%s imports %s", name, path)
		}

		full, err := parser.ParseFile(fset, name, src, 0)
		require.NoError(t, err)

		ast.Inspect(full, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}

			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "time" {
				assert.NotContains(t, []string{"Now", "Since", "Until", "Sleep", "After", "Tick", "NewTimer", "NewTicker"},
					sel.Sel.Name, "%s calls time.%s", name, sel.Sel.Name)
			}

			return true
		})
	}
}
