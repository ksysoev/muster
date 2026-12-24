package cmd

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// script writes an executable shell script and returns its path.
func script(t *testing.T, body string) string {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}

	path := filepath.Join(t.TempDir(), "notify")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700)) //nolint:gosec // G306: the script must be executable

	return path
}

// captureLogs collects what is logged until t ends. It must not be read before the logging goroutine is done.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()

	var logs bytes.Buffer

	prev := slog.Default()

	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	return &logs
}

// Every message is the last argument of one call, as it is: no shell looks at it.
func TestNotifier_Arguments(t *testing.T) {
	logs := captureLogs(t)
	got := filepath.Join(t.TempDir(), "got")
	n := newNotifier(t.Context(), " "+script(t, `printf '<%s>' "$@" >> '`+got+`'; echo >> '`+got+`'`)+"  --title $HOME ")

	n.notify("#7 asks: $(date) `x` \"y\" ; rm z")
	n.notify("#8")
	n.close(t.Context())

	data, err := os.ReadFile(got)
	require.NoError(t, err)
	assert.Equal(t, "<--title><$HOME><#7 asks: $(date) `x` \"y\" ; rm z>\n<--title><$HOME><#8>\n", string(data))
	assert.Empty(t, logs.String())
}

func TestNotifier_None(t *testing.T) {
	n := newNotifier(t.Context(), "  ")
	assert.Nil(t, n)

	n.notify("x")
	n.close(t.Context())
}

func TestNotifier_Fails(t *testing.T) {
	notExecutable := filepath.Join(t.TempDir(), "secret-file")
	require.NoError(t, os.WriteFile(notExecutable, nil, 0o600))

	tests := []struct {
		name string
		want string
		args []string
	}{
		{name: "exit status", args: []string{script(t, "echo secret >&2; exit 3"), "secret"}, want: "exit status 3"},
		{name: "not found", args: []string{"secret-program-that-is-not-there"}, want: "executable file not found"},
		{name: "not executable", args: []string{notExecutable}, want: "permission denied"},
		{name: "hangs", args: []string{script(t, "exec sleep 60"), "secret"}, want: "it took longer than"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)
			n := startNotifier(t.Context(), tt.args, 500*time.Millisecond, 10*time.Second)

			n.notify("one")
			n.notify("two")
			require.Eventually(t, func() bool { _, ok, _ := n.next(); return !ok }, 20*time.Second, time.Millisecond)
			n.close(t.Context())

			assert.Equal(t, 2, bytes.Count(logs.Bytes(), []byte("level=WARN")), "the next message is sent all the same: %s", logs)
			assert.Contains(t, logs.String(), tt.want)
			assert.NotContains(t, logs.String(), "secret")
		})
	}
}

// Nothing waits for the notify command while the run goes on, however much there is to say.
func TestNotifier_NeverBlocks(t *testing.T) {
	logs := captureLogs(t)
	n := startNotifier(t.Context(), []string{script(t, "exec sleep 60")}, time.Minute, 50*time.Millisecond)
	start := time.Now()

	for range 1000 {
		n.notify("x")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	n.close(ctx)

	assert.Less(t, time.Since(start), 10*time.Second)
	assert.Contains(t, logs.String(), "left=1000")
}

// An interrupt of the run does not stop the notifier: what is said after it is still sent.
func TestNotifier_OutlivesInterrupt(t *testing.T) {
	logs := captureLogs(t)
	got := filepath.Join(t.TempDir(), "got")

	ctx, cancel := context.WithCancel(t.Context())
	n := startNotifier(ctx, []string{script(t, `echo "$1" >> '`+got+`'`)}, 20*time.Second, 20*time.Second)

	cancel()
	n.notify("x")
	n.close(ctx)

	data, err := os.ReadFile(got)
	require.NoError(t, err)
	assert.Equal(t, "x\n", string(data))
	assert.Empty(t, logs.String())
}

// When the run ended by itself everything that is left is sent, however long that takes together.
func TestNotifier_SendsWhatIsLeft(t *testing.T) {
	logs := captureLogs(t)
	got := filepath.Join(t.TempDir(), "got")
	n := startNotifier(t.Context(), []string{script(t, `sleep 0.05; echo "$1" >> '`+got+`'`)}, 20*time.Second, time.Millisecond)

	for range 5 {
		n.notify("x")
	}

	n.close(t.Context())

	data, err := os.ReadFile(got)
	require.NoError(t, err)
	assert.Equal(t, "x\nx\nx\nx\nx\n", string(data))
	assert.Empty(t, logs.String())
}

// One call that hangs is enough to give up at the end of a run, as the next ones would take as long.
func TestNotifier_GivesUpOnHang(t *testing.T) {
	logs := captureLogs(t)
	n := startNotifier(t.Context(), []string{script(t, "exec sleep 60")}, 200*time.Millisecond, time.Minute)

	for range 50 {
		n.notify("x")
	}

	n.close(t.Context())

	assert.Equal(t, 1, strings.Count(logs.String(), "it took longer than"), logs)
	assert.Contains(t, logs.String(), "left=50")
}
