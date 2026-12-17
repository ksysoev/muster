package cmd

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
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
	n := newNotifier(" " + script(t, `printf '<%s>' "$@" >> '`+got+`'; echo >> '`+got+`'`) + "  --title $HOME ")

	n.notify("#7 asks: $(date) `x` \"y\" ; rm z")
	n.notify("#8")
	n.close()

	data, err := os.ReadFile(got)
	require.NoError(t, err)
	assert.Equal(t, "<--title><$HOME><#7 asks: $(date) `x` \"y\" ; rm z>\n<--title><$HOME><#8>\n", string(data))
	assert.Empty(t, logs.String())
}

func TestNotifier_None(t *testing.T) {
	n := newNotifier("  ")
	assert.Nil(t, n)

	n.notify("x")
	n.close()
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
		{name: "hangs", args: []string{script(t, "exec sleep 60"), "secret"}, want: "deadline exceeded"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)
			n := startNotifier(tt.args, 500*time.Millisecond, 10*time.Second)

			n.notify("one")
			n.notify("two")
			n.close()

			assert.Equal(t, 2, bytes.Count(logs.Bytes(), []byte("level=WARN")), "the next message is sent all the same: %s", logs)
			assert.Contains(t, logs.String(), tt.want)
			assert.NotContains(t, logs.String(), "secret")
		})
	}
}

// A command that hangs holds up neither the run nor, for long, its end.
func TestNotifier_HangDoesNotHoldUpRun(t *testing.T) {
	captureLogs(t)

	n := startNotifier([]string{script(t, "exec sleep 60")}, time.Minute, 50*time.Millisecond)
	start := time.Now()

	for range 20 {
		n.notify("x")
	}

	n.close()
	assert.Less(t, time.Since(start), 10*time.Second)
}
