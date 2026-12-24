package store

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

var clockStart = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

// fakeClock returns clockStart, then one second later on every call.
type fakeClock struct {
	now time.Time
	mu  sync.Mutex
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: clockStart}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now
	c.now = c.now.Add(time.Second)

	return now
}

func mustOpen(t *testing.T, dir string) *Log {
	t.Helper()

	l, err := Open(dir, newFakeClock())
	require.NoError(t, err)

	t.Cleanup(func() { _ = l.Close() })

	return l
}

func appendEvent(t *testing.T, l *Log, typ core.EventType, payload string) core.Event {
	t.Helper()

	e, err := l.Append(context.Background(), typ, json.RawMessage(payload))
	require.NoError(t, err)

	return e
}

// line returns a valid log line for the event with sequence number seq.
func line(seq int) string {
	return fmt.Sprintf(`{"v":1,"seq":%d,"time":"2026-12-17T10:00:00Z","type":"run_started","payload":{}}`, seq)
}

func writeLog(t *testing.T, content string) (dir, path string) {
	t.Helper()

	dir = t.TempDir()
	path = filepath.Join(dir, LogFile)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return dir, path
}

// captureLogs sends slog output to the returned buffer for the rest of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer

	prev := slog.Default()

	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))

	return &buf
}

func TestLog_Append(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)

	first := appendEvent(t, l, core.EventRunStarted, "{\n  \"config\": {\"repo\": \"o/r\", \"milestone\": \"<v1>\"}\n}")
	second := appendEvent(t, l, core.EventRunFinished, `{"reason":"done"}`)
	third := appendEvent(t, l, "custom", "")

	assert.Equal(t, core.Event{
		Version: core.SchemaVersion, Seq: 1, Time: clockStart, Type: core.EventRunStarted,
		Payload: json.RawMessage(`{"config":{"repo":"o/r","milestone":"<v1>"}}`),
	}, first)
	assert.Equal(t, uint64(2), second.Seq)
	assert.Equal(t, clockStart.Add(time.Second), second.Time)
	assert.Equal(t, uint64(3), third.Seq)
	assert.JSONEq(t, `{}`, string(third.Payload))

	data, err := os.ReadFile(filepath.Join(dir, LogFile))
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	require.Len(t, lines, 3)
	assert.True(t, strings.HasSuffix(string(data), "\n"))
	assert.JSONEq(t,
		`{"v":1,"seq":1,"time":"2026-12-17T10:00:00Z","type":"run_started","payload":{"config":{"repo":"o/r","milestone":"<v1>"}}}`,
		lines[0])

	loaded, err := Load(filepath.Join(dir, LogFile))
	require.NoError(t, err)
	assert.Equal(t, []core.Event{first, second, third}, loaded)
}

func TestLog_AppendRejects(t *testing.T) {
	l := mustOpen(t, t.TempDir())

	_, err := l.Append(context.Background(), core.EventRunStarted, json.RawMessage(`{broken`))
	require.ErrorContains(t, err, "invalid payload")

	for _, payload := range []string{`null`, `[]`, `"text"`, `42`, ` true `} {
		_, err = l.Append(context.Background(), core.EventRunStarted, json.RawMessage(payload))
		require.ErrorContains(t, err, "invalid payload: not a JSON object", "payload %s", payload)
	}

	_, err = l.Append(context.Background(), "", json.RawMessage(`{}`))
	require.ErrorContains(t, err, "empty type")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err = l.Append(ctx, core.EventRunStarted, json.RawMessage(`{}`))
	require.ErrorIs(t, err, context.Canceled)

	// Rejected events use no sequence number.
	e := appendEvent(t, l, core.EventRunStarted, `{}`)
	assert.Equal(t, uint64(1), e.Seq)
}

func TestLog_ReopenContinuesSequence(t *testing.T) {
	dir := t.TempDir()

	l, err := Open(dir, newFakeClock())
	require.NoError(t, err)

	appendEvent(t, l, core.EventRunStarted, `{}`)
	appendEvent(t, l, core.EventRunFinished, `{}`)
	require.NoError(t, l.Close())

	l = mustOpen(t, dir)
	e := appendEvent(t, l, "next", `{}`)
	assert.Equal(t, uint64(3), e.Seq)

	events, err := l.ReadFrom(context.Background(), 0)
	require.NoError(t, err)
	require.Len(t, events, 3)
	assert.Equal(t, core.EventRunStarted, events[0].Type)
}

func TestLog_ReadFrom(t *testing.T) {
	l := mustOpen(t, t.TempDir())

	for range 3 {
		appendEvent(t, l, "tick", `{"n":1}`)
	}

	tests := []struct {
		name string
		want []uint64
		from uint64
	}{
		{name: "zero", from: 0, want: []uint64{1, 2, 3}},
		{name: "one", from: 1, want: []uint64{1, 2, 3}},
		{name: "middle", from: 2, want: []uint64{2, 3}},
		{name: "last", from: 3, want: []uint64{3}},
		{name: "past end", from: 4, want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			events, err := l.ReadFrom(context.Background(), tt.from)
			require.NoError(t, err)

			var got []uint64
			for _, e := range events {
				got = append(got, e.Seq)
			}

			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("returns a copy", func(t *testing.T) {
		events, err := l.ReadFrom(context.Background(), 1)
		require.NoError(t, err)

		events[0].Payload[0] = 'X'
		events[1].Type = "changed"

		again, err := l.ReadFrom(context.Background(), 1)
		require.NoError(t, err)
		assert.JSONEq(t, `{"n":1}`, string(again[0].Payload))
		assert.Equal(t, core.EventType("tick"), again[1].Type)
	})
}

func TestLog_Closed(t *testing.T) {
	l, err := Open(t.TempDir(), newFakeClock())
	require.NoError(t, err)

	require.NoError(t, l.Close())
	require.NoError(t, l.Close())

	_, err = l.Append(context.Background(), "x", nil)
	require.ErrorIs(t, err, ErrClosed)

	_, err = l.ReadFrom(context.Background(), 0)
	require.ErrorIs(t, err, ErrClosed)
}

// TestLog_BrokenAfterFailedUndo makes a write and the undo of it fail, by swapping in a closed file, and checks that
// the Log refuses every later Append instead of reusing the sequence number, and that reopening repairs it.
func TestLog_BrokenAfterFailedUndo(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)
	first := appendEvent(t, l, core.EventRunStarted, `{}`)

	closed, err := os.Create(filepath.Join(t.TempDir(), "closed"))
	require.NoError(t, err)
	require.NoError(t, closed.Close())

	good := l.file
	l.file = closed

	_, err = l.Append(context.Background(), "x", nil)
	require.ErrorIs(t, err, ErrBroken)

	// The file works again, but the Log does not know what the failed write left behind.
	l.file = good

	_, err = l.Append(context.Background(), "x", nil)
	require.ErrorIs(t, err, ErrBroken)

	events, err := l.ReadFrom(context.Background(), 0)
	require.NoError(t, err)
	assert.Equal(t, []core.Event{first}, events)

	loaded, err := Load(filepath.Join(dir, LogFile))
	require.NoError(t, err)
	assert.Equal(t, []core.Event{first}, loaded)

	require.NoError(t, l.Close())

	l = mustOpen(t, dir)
	e := appendEvent(t, l, core.EventRunFinished, `{}`)
	assert.Equal(t, uint64(2), e.Seq)
}

func TestOpen_CreatesMissingParents(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "muster", "run")

	assert.Equal(t, []string{dir, filepath.Join(base, "muster")}, missingDirs(dir))
	assert.Empty(t, missingDirs(base))

	l := mustOpen(t, dir)
	appendEvent(t, l, core.EventRunStarted, `{}`)

	assert.Empty(t, missingDirs(dir))
	assert.FileExists(t, filepath.Join(dir, LogFile))
}

func TestLog_ConcurrentAppends(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir)

	const n = 20

	var wg sync.WaitGroup

	for range n {
		wg.Go(func() {
			_, err := l.Append(context.Background(), "tick", json.RawMessage(`{}`))
			assert.NoError(t, err)
		})
	}

	wg.Wait()

	loaded, err := Load(filepath.Join(dir, LogFile))
	require.NoError(t, err)
	require.Len(t, loaded, n)

	for i, e := range loaded {
		assert.Equal(t, uint64(i+1), e.Seq)
	}
}

func TestLoad_Missing(t *testing.T) {
	events, err := Load(filepath.Join(t.TempDir(), LogFile))

	require.NoError(t, err)
	assert.Empty(t, events)
}

func TestLoad_Valid(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    int
	}{
		{name: "empty file", content: "", want: 0},
		{name: "one line", content: line(1) + "\n", want: 1},
		{name: "three lines", content: line(1) + "\n" + line(2) + "\n" + line(3) + "\n", want: 3},
		{name: "valid last line without newline is kept", content: line(1) + "\n" + line(2), want: 2},
		{name: "long line", content: strings.Replace(line(1), `"payload":{}`,
			`"payload":{"x":"`+strings.Repeat("a", 200_000)+`"}`, 1) + "\n", want: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, path := writeLog(t, tt.content)

			events, err := Load(path)

			require.NoError(t, err)
			assert.Len(t, events, tt.want)
		})
	}
}

func TestLoad_Errors(t *testing.T) {
	tests := []struct {
		wantIs  error
		name    string
		content string
		wantMsg string
	}{
		{
			name: "corrupt middle line", content: line(1) + "\n{not json\n" + line(2) + "\n",
			wantIs: ErrCorrupt, wantMsg: "events.jsonl line 2: corrupt event",
		},
		{
			name: "blank line", content: line(1) + "\n\n" + line(2) + "\n",
			wantIs: ErrCorrupt, wantMsg: "line 2: corrupt event",
		},
		{
			name: "sequence gap", content: line(1) + "\n" + line(2) + "\n" + line(4) + "\n",
			wantIs: ErrSequence, wantMsg: "line 3: unexpected sequence number: want 3, got 4",
		},
		{
			name: "repeated sequence", content: line(1) + "\n" + line(1) + "\n",
			wantIs: ErrSequence, wantMsg: "line 2: unexpected sequence number: want 2, got 1",
		},
		{
			name: "does not start at 1", content: line(2) + "\n",
			wantIs: ErrSequence, wantMsg: "line 1: unexpected sequence number: want 1, got 2",
		},
		{
			name: "unknown version", content: line(1) + "\n" + strings.Replace(line(2), `"v":1`, `"v":2`, 1) + "\n",
			wantIs: ErrVersion, wantMsg: "line 2: unknown schema version 2",
		},
		{
			name: "missing version", content: strings.Replace(line(1), `"v":1,`, ``, 1) + "\n",
			wantIs: ErrCorrupt, wantMsg: "line 1: corrupt event: missing schema version",
		},
		{
			name: "null line", content: "null\n" + line(1) + "\n",
			wantIs: ErrCorrupt, wantMsg: "line 1: corrupt event: missing schema version",
		},
		{
			name: "valid JSON last line with newline that is not an event", content: line(1) + "\nnull\n",
			wantIs: ErrCorrupt, wantMsg: "line 2: corrupt event: missing schema version",
		},
		{
			name: "explicit version 0", content: strings.Replace(line(1), `"v":1`, `"v":0`, 1) + "\n",
			wantIs: ErrVersion, wantMsg: "line 1: unknown schema version 0",
		},
		{
			name: "missing type", content: strings.Replace(line(1), `"type":"run_started",`, ``, 1) + "\n",
			wantIs: ErrCorrupt, wantMsg: "line 1: corrupt event: missing type",
		},
		{
			name: "missing time", content: strings.Replace(line(1), `"time":"2026-12-17T10:00:00Z",`, ``, 1) + "\n",
			wantIs: ErrCorrupt, wantMsg: "line 1: corrupt event: missing time",
		},
		{
			name: "zero time", content: line(1) + "\n" + strings.Replace(line(2), `2026-12-17T10:00:00Z`, `0001-01-01T00:00:00Z`, 1) + "\n",
			wantIs: ErrCorrupt, wantMsg: "line 2: corrupt event: missing time",
		},
		{
			name: "missing payload", content: strings.Replace(line(1), `,"payload":{}`, ``, 1) + "\n",
			wantIs: ErrCorrupt, wantMsg: "line 1: corrupt event: payload is missing or not a JSON object",
		},
		{
			name: "null payload", content: line(1) + "\n" + strings.Replace(line(2), `"payload":{}`, `"payload":null`, 1) + "\n",
			wantIs: ErrCorrupt, wantMsg: "line 2: corrupt event: payload is missing or not a JSON object",
		},
		{
			name: "array payload", content: strings.Replace(line(1), `"payload":{}`, `"payload":[]`, 1) + "\n",
			wantIs: ErrCorrupt, wantMsg: "line 1: corrupt event: payload is missing or not a JSON object",
		},
		{
			name: "bad field type", content: strings.Replace(line(1), `"seq":1`, `"seq":"one"`, 1) + "\n",
			wantIs: ErrCorrupt, wantMsg: "line 1: corrupt event",
		},
		{
			name: "valid JSON last line without newline that breaks the sequence", content: line(1) + "\n" + line(3),
			wantIs: ErrSequence, wantMsg: "line 2: unexpected sequence number: want 2, got 3",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, path := writeLog(t, tt.content)

			_, err := Load(path)

			require.ErrorIs(t, err, tt.wantIs)
			require.ErrorContains(t, err, tt.wantMsg)

			var lineErr *LineError
			require.ErrorAs(t, err, &lineErr)
			assert.Equal(t, path, lineErr.Path)

			// Open refuses the same log.
			_, err = Open(filepath.Dir(path), newFakeClock())
			require.ErrorIs(t, err, tt.wantIs)
		})
	}
}

func TestLoad_IgnoresIncompleteLastLine(t *testing.T) {
	tests := []struct {
		name     string
		tail     string
		wantLine string
	}{
		{name: "cut before the newline", tail: line(3)[:20], wantLine: "line=3"},
		{name: "cut with the newline on disk", tail: line(3)[:20] + "\n", wantLine: "line=3"},
		{name: "garbage last line", tail: "{not json\n", wantLine: "line=3"},
		{name: "blank last line", tail: "\n", wantLine: "line=3"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)
			content := line(1) + "\n" + line(2) + "\n" + tt.tail
			_, path := writeLog(t, content)

			events, err := Load(path)

			require.NoError(t, err)
			assert.Len(t, events, 2)
			assert.Contains(t, logs.String(), "level=WARN")
			assert.Contains(t, logs.String(), "Ignoring incomplete last line of event log")
			assert.NotContains(t, logs.String(), "Dropping")
			assert.Contains(t, logs.String(), tt.wantLine)

			// Load never changes the file.
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, content, string(data))
		})
	}
}

func TestOpen_RepairsTail(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		want     string
		wantWarn bool
	}{
		{name: "truncated line is cut off", content: line(1) + "\n" + line(2)[:30], want: line(1) + "\n", wantWarn: true},
		{name: "missing newline is added", content: line(1) + "\n" + line(2), want: line(1) + "\n" + line(2) + "\n"},
		{name: "truncated first line", content: `{"v":1,"se`, want: "", wantWarn: true},
		{
			name: "corrupt last line with newline is cut off", content: line(1) + "\n" + line(2)[:30] + "\n",
			want: line(1) + "\n", wantWarn: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)

			dir, path := writeLog(t, tt.content)
			l := mustOpen(t, dir)

			data, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(data))

			if tt.wantWarn {
				assert.Contains(t, logs.String(), "Cutting incomplete last line off event log")
			} else {
				assert.NotContains(t, logs.String(), "incomplete last line")
			}

			e := appendEvent(t, l, "next", `{}`)

			events, err := Load(path)
			require.NoError(t, err)
			require.NotEmpty(t, events)
			assert.Equal(t, uint64(len(events)), e.Seq)
			assert.Equal(t, e, events[len(events)-1])
		})
	}
}

func TestOpen_SecondWriterFails(t *testing.T) {
	dir := t.TempDir()

	l, err := Open(dir, newFakeClock())
	require.NoError(t, err)

	appendEvent(t, l, core.EventRunStarted, `{}`)

	pid, err := os.ReadFile(filepath.Join(dir, LockFile))
	require.NoError(t, err)
	assert.Equal(t, strconv.Itoa(os.Getpid())+"\n", string(pid))

	_, err = Open(dir, newFakeClock())

	var locked *LockedError
	require.ErrorAs(t, err, &locked)
	assert.Equal(t, os.Getpid(), locked.PID)
	assert.Equal(t, filepath.Join(dir, LockFile), locked.Path)
	require.EqualError(t, err, fmt.Sprintf("run is in use by another muster process (pid %d, lock %s)",
		os.Getpid(), filepath.Join(dir, LockFile)))

	// Readers do not need the lock.
	events, err := Load(filepath.Join(dir, LogFile))
	require.NoError(t, err)
	assert.Len(t, events, 1)

	// Closing releases the lock.
	require.NoError(t, l.Close())

	l = mustOpen(t, dir)
	e := appendEvent(t, l, core.EventRunFinished, `{}`)
	assert.Equal(t, uint64(2), e.Seq)
}

func TestOpen_ReplacesStalePID(t *testing.T) {
	tests := []struct {
		name  string
		stale string
	}{
		{name: "longer stale content", stale: "123456789012345678901234567890\n"},
		{name: "shorter stale content", stale: "1\n"},
		{name: "empty", stale: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, LockFile), []byte(tt.stale), 0o600))

			mustOpen(t, dir)

			pid, err := os.ReadFile(filepath.Join(dir, LockFile))
			require.NoError(t, err)
			assert.Equal(t, strconv.Itoa(os.Getpid())+"\n", string(pid))
		})
	}
}

func TestLockedError(t *testing.T) {
	tests := []struct {
		name string
		want string
		pid  int
	}{
		{name: "known pid", pid: 42, want: "run is in use by another muster process (pid 42, lock /x/lock)"},
		{name: "unknown pid", pid: 0, want: "run is in use by another muster process (pid unknown, lock /x/lock)"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.EqualError(t, newLockedError("/x/lock", tt.pid), tt.want)
		})
	}
}

func TestLineError(t *testing.T) {
	err := newLineError("/x/events.jsonl", 3, ErrSequence)

	require.EqualError(t, err, "/x/events.jsonl line 3: unexpected sequence number")
	assert.ErrorIs(t, err, ErrSequence)
}

// holdLock starts a copy of the test binary that opens the log in dir and holds its lock until the returned stdin is
// closed or the process is killed.
func holdLock(t *testing.T, dir string) (*exec.Cmd, io.Closer) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHelperHoldLock$") //nolint:gosec // the test binary itself

	cmd.Env = append(os.Environ(), "MUSTER_TEST_LOCK_DIR="+dir)

	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)

	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)

	require.NoError(t, cmd.Start())

	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})

	ready, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "locked\n", ready)

	return cmd, stdin
}

// TestOpen_LockedByOtherProcess checks that Open names another process that holds the lock.
func TestOpen_LockedByOtherProcess(t *testing.T) {
	dir := t.TempDir()
	cmd, stdin := holdLock(t, dir)

	_, err := Open(dir, newFakeClock())

	var locked *LockedError
	require.ErrorAs(t, err, &locked)
	assert.Equal(t, cmd.Process.Pid, locked.PID)
	require.ErrorContains(t, err, fmt.Sprintf("pid %d", cmd.Process.Pid))

	// When the owner exits, the kernel releases the lock.
	require.NoError(t, stdin.Close())
	require.NoError(t, cmd.Wait())

	l := mustOpen(t, dir)
	assert.NotNil(t, l)
}

func TestInUse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")

	check := func(want bool, msg string) {
		t.Helper()

		got, err := InUse(dir)
		require.NoError(t, err)
		assert.Equal(t, want, got, msg)
	}

	check(false, "no run directory")
	assert.NoDirExists(t, dir, "asking creates nothing")

	l, err := Open(dir, newFakeClock())
	require.NoError(t, err)
	check(true, "open in this process")

	// Asking does not release the lock either.
	_, err = Open(dir, newFakeClock())

	var locked *LockedError
	require.ErrorAs(t, err, &locked)

	require.NoError(t, l.Close())
	check(false, "closed")

	cmd, _ := holdLock(t, dir)

	check(true, "open in another process")

	require.NoError(t, cmd.Process.Kill())
	require.Error(t, cmd.Wait(), "killed")
	assert.FileExists(t, filepath.Join(dir, LockFile))
	check(false, "the other process was killed")
}

func TestInUse_Error(t *testing.T) {
	// The run directory is a file, so the lock file cannot be opened.
	dir := filepath.Join(t.TempDir(), "run")
	require.NoError(t, os.WriteFile(dir, nil, 0o600))

	_, err := InUse(dir)

	assert.ErrorContains(t, err, "failed to open lock file")
}

// TestInUse_NeverBlocksOpen opens the log again and again while others ask for its lock all the time.
func TestInUse_NeverBlocksOpen(t *testing.T) {
	dir := t.TempDir()
	stop := make(chan struct{})

	var wg sync.WaitGroup

	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}

				if _, err := InUse(dir); !assert.NoError(t, err) {
					return
				}
			}
		})
	}

	for range 200 {
		l, err := Open(dir, newFakeClock())
		if !assert.NoError(t, err) {
			break
		}

		assert.NoError(t, l.Close())
	}

	close(stop)
	wg.Wait()
}

// TestHelperHoldLock is not a test: holdLock runs it in a child process to hold the lock
// until its stdin is closed.
func TestHelperHoldLock(t *testing.T) {
	dir := os.Getenv("MUSTER_TEST_LOCK_DIR")
	if dir == "" {
		t.Skip("helper process only")
	}

	l, err := Open(dir, newFakeClock())
	require.NoError(t, err)

	_, _ = fmt.Fprintln(os.Stdout, "locked")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')

	require.NoError(t, l.Close())
}

func TestAtEOF(t *testing.T) {
	tests := []struct {
		r       io.Reader
		wantErr error
		name    string
		want    bool
	}{
		{name: "nothing left", r: strings.NewReader(""), want: true},
		{name: "more to read", r: strings.NewReader("x")},
		{name: "unreadable", r: iotest.ErrReader(fs.ErrPermission), wantErr: fs.ErrPermission},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := atEOF(bufio.NewReader(tt.r))
			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.want, got)
		})
	}
}
