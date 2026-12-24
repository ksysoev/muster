package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// answerCmd executes "muster answer" with args and in as its standard input and returns its output and error.
func answerCmd(ctx context.Context, in string, args ...string) (string, error) {
	cmd := InitCommand(BuildInfo{Version: "dev", AppName: "app"}) //nolint:contextcheck // cmd.ExecuteContext below passes ctx, which the linter does not see

	var out bytes.Buffer

	cmd.SetIn(strings.NewReader(in))
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(append([]string{"answer", "--log-level=error"}, args...))

	err := cmd.ExecuteContext(ctx)

	return out.String(), err
}

// answered returns the message that the worker of issue 7 was sent.
func (w *world) answered(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(w.bin, "answered-7"))
	require.NoError(t, err)

	return string(data)
}

// interruptedRun runs muster until its output holds text and interrupts it then.
func (w *world) interruptedRun(t *testing.T, text string) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var out output

	out.when(t, cancel, text)
	require.NoError(t, w.muster(ctx, &out))
	require.ErrorIs(t, ctx.Err(), context.Canceled, out.String())
}

// The answer goes through the run that is going, as only that one may write the log.
func TestAnswer_WhileRunning(t *testing.T) {
	w := newWorld(t)
	got := filepath.Join(t.TempDir(), "notified")
	config := writeConfig(t, "c.yaml", "notify_command: "+script(t, `printf '%s\n' "$1" >> '`+got+`'`)+"\n")

	w.write(t, "A or B?", w.bin, "ask-7")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var out output

	ended := make(chan error, 1)

	go func() { ended <- w.muster(ctx, &out, "--config", config) }()

	asked := `#7 asks: A or B? — muster answer 7 --repo o/repo "<your answer>", or claude attach aaaa0007` + "\n"

	require.Eventually(t, func() bool { return strings.Contains(out.String(), asked) }, 20*time.Second, 5*time.Millisecond)

	status, err := statusCmd(t)
	require.NoError(t, err)
	assert.Contains(t, status, "status: running\n")
	assert.Contains(t, status, "attention: 1\n  0m  "+asked)

	answer, err := answerCmd(t.Context(), "", "7", "Use A")
	require.NoError(t, err)
	assert.Equal(t, "#7: answer sent to worker aaaa0007\n", answer)
	assert.Equal(t, "The user's answer to your question:\n\nUse A", w.answered(t))
	assert.Equal(t, []string{"stop aaaa0007\n"}, w.calls(t, "stop "))
	assert.Equal(t, []string{"resume sid-7\n"}, w.calls(t, "resume "))

	// The run settles the item in the event after the answer's outcome, which is what muster answer waits for.
	assert.Eventually(t, func() bool {
		status, err = statusCmd(t)

		return err == nil && strings.Contains(status, "attention: none\n")
	}, 5*time.Second, 5*time.Millisecond, "the item is settled")

	_, err = answerCmd(t.Context(), "", "7", "Use B")
	require.Error(t, err)
	assert.Equal(t, "The user's answer to your question:\n\nUse A", w.answered(t))

	cancel()
	require.NoError(t, <-ended)

	assert.Equal(t, 1, strings.Count(out.String(), asked), out.String())
	assert.Contains(t, out.String(), "#7: your answer reached worker aaaa0007\n")

	notified, err := os.ReadFile(got)
	require.NoError(t, err)
	assert.Equal(t, asked, string(notified))
}

func TestAnswer_WithoutRun(t *testing.T) {
	w := newWorld(t)
	w.write(t, "A or B?", w.bin, "ask-7")
	w.interruptedRun(t, "#7 asks: A or B?")

	out, err := answerCmd(t.Context(), " From\nstdin \n", "#7")
	require.NoError(t, err)
	assert.Equal(t, "#7: answer sent to worker aaaa0007\n", out)
	assert.Equal(t, "The user's answer to your question:\n\nFrom\nstdin", w.answered(t))

	status, err := statusCmd(t)
	require.NoError(t, err)
	assert.Contains(t, status, "(interrupted)\n")
	assert.Contains(t, status, "\nattention: none\n")
}

func TestAnswer_NotDelivered(t *testing.T) {
	w := newWorld(t)
	w.write(t, "A or B?", w.bin, "ask-7")
	w.write(t, "\x1b[2Jno", w.bin, "refuse-resume")
	w.interruptedRun(t, "#7 asks: A or B?")

	out, err := answerCmd(t.Context(), "", "7", "Use A")
	require.ErrorContains(t, err, "the answer was not delivered to worker aaaa0007: ")
	require.ErrorContains(t, err, "(exit 1): [2Jno")
	assert.NotContains(t, err.Error(), "\x1b")
	assert.Equal(t, "The answer to #7 is recorded but was not delivered. Open the worker and paste it:\n\n  claude attach aaaa0007\n\n"+
		"Or give the worker up, with claude rm aaaa0007. Until then it keeps its place in the run.\n\nUse A\n", out)

	status, err := statusCmd(t)
	require.NoError(t, err)
	assert.Contains(t, status, "#7 asks: A or B? — claude attach aaaa0007 and paste your answer, or claude rm aaaa0007 to give the worker up. Your answer: Use A\n")

	_, err = answerCmd(t.Context(), "", "7", "Use B")
	require.ErrorContains(t, err, "and paste it: Use A")
}

// When nothing was sent the question can be answered again, with and without a run that is going.
func TestAnswer_NotSent(t *testing.T) {
	const asked = "#7 asks: A or B?"

	check := func(t *testing.T, w *world) {
		t.Helper()

		out, err := answerCmd(t.Context(), "", "7", "Use A")
		require.ErrorContains(t, err, "nothing was sent to the worker: failed to stop session aaaa0007")
		require.ErrorContains(t, err, "run muster answer again once that is fixed")
		assert.Empty(t, out)
		assert.Empty(t, w.calls(t, "resume "))

		status, err := statusCmd(t)
		require.NoError(t, err)
		assert.Contains(t, status, asked+` — muster answer 7`)

		require.NoError(t, os.Remove(filepath.Join(w.bin, "refuse-stop")))

		_, err = answerCmd(t.Context(), "", "7", "Use A")
		require.NoError(t, err)
		assert.Equal(t, "The user's answer to your question:\n\nUse A", w.answered(t))
	}

	t.Run("without a run", func(t *testing.T) {
		w := newWorld(t)
		w.write(t, "A or B?", w.bin, "ask-7")
		w.write(t, "no", w.bin, "refuse-stop")
		w.interruptedRun(t, asked)
		check(t, w)
	})

	t.Run("while running", func(t *testing.T) {
		w := newWorld(t)
		w.write(t, "A or B?", w.bin, "ask-7")
		w.write(t, "no", w.bin, "refuse-stop")

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var out output

		ended := make(chan error, 1)

		go func() { ended <- w.muster(ctx, &out) }()

		require.Eventually(t, func() bool { return strings.Contains(out.String(), asked) }, 20*time.Second, 5*time.Millisecond)
		check(t, w)
		cancel()
		require.NoError(t, <-ended)
		assert.Contains(t, out.String(), `(exit 1): no. Once that is fixed: muster answer 7 --repo o/repo "<your answer>"`)
	})
}

// A worker that this command wakes bills what the environment of this command says.
func TestAnswer_Billing(t *testing.T) {
	const key = "would bill metered usage"

	tests := []struct {
		name    string
		in      string
		wantErr string
		args    []string
	}{
		{name: "declined", in: "n\n", args: []string{"7", "Use A"}, wantErr: key},
		{name: "cannot ask", in: "Use A", args: []string{"7"}, wantErr: "pass --yes"},
		{name: "cannot ask, dash", in: "Use A", args: []string{"7", "-"}, wantErr: "you cannot be asked"},
		{name: "accepted", in: "y\n", args: []string{"7", "Use A"}},
		{name: "accepted before", in: "Use A", args: []string{"7", "--yes"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.write(t, "A or B?", w.bin, "ask-7")
			w.interruptedRun(t, "#7 asks: A or B?")
			t.Setenv("ANTHROPIC_API_KEY", "k")

			_, err := answerCmd(t.Context(), tt.in, tt.args...)
			if tt.wantErr == "" {
				require.NoError(t, err)
				assert.Equal(t, "The user's answer to your question:\n\nUse A", w.answered(t))

				return
			}

			require.ErrorContains(t, err, tt.wantErr)
			assert.Empty(t, w.calls(t, "stop "))

			// Nothing is recorded, so the question can still be answered.
			_, err = answerCmd(t.Context(), "", "7", "Use A", "--yes")
			require.NoError(t, err)
		})
	}
}

func TestCleanError(t *testing.T) {
	require.NoError(t, cleanError(nil))

	err := cleanError(core.NewAnswerRefusedError("asks: \x1b[2JA\tor\x07 B?\nRun it again"))
	require.EqualError(t, err, "asks: [2JA or B?\nRun it again")

	var refused *core.AnswerRefusedError

	require.ErrorAs(t, err, &refused)
}

// Nothing that muster does answers a permission prompt.
func TestAnswer_Permission(t *testing.T) {
	w := newWorld(t)
	w.write(t, "", w.bin, "perm-7")
	w.interruptedRun(t, "#7 needs permission — claude attach aaaa0007\n")

	_, err := answerCmd(t.Context(), "", "7", "yes")
	require.ErrorContains(t, err, "waits for a permission, which muster never gives: claude attach aaaa0007")
	assert.Empty(t, w.calls(t, "stop "))
	assert.Empty(t, w.calls(t, "resume "))
}

func TestAnswer_Errors(t *testing.T) {
	home := stateHome(t)
	writeRun(t, home, "o/r", "", core.EventRunStarted)

	tests := []struct {
		name string
		in   string
		want string
		args []string
	}{
		{name: "no issue", args: []string{"x", "A", "--repo", "o/r"}, want: `invalid issue "x"`},
		{name: "bad repository", args: []string{"7", "A", "--repo", "o"}, want: "invalid repository"},
		{name: "no run", args: []string{"7", "A", "--repo", "o/x"}, want: "no run yet for o/x, milestone (none)"},
		{name: "other milestone", args: []string{"7", "A", "--repo", "o/r", "--milestone", "v1"}, want: "milestone v1"},
		{name: "no worker", args: []string{"7", "A", "--repo", "o/r"}, want: "#7 has no worker in this run"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := answerCmd(t.Context(), tt.in, tt.args...)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestAnswerText(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	never, stop := io.Pipe()
	defer func() { _ = stop.Close() }()

	tests := []struct {
		ctx     context.Context //nolint:containedctx // the case under test
		in      io.Reader
		name    string
		want    string
		wantErr string
		args    []string
	}{
		{name: "argument", args: []string{" A "}, want: "A"},
		{name: "standard input", in: strings.NewReader("A\nB\n"), want: "A\nB"},
		{name: "dash", args: []string{"-"}, in: strings.NewReader("A"), want: "A"},
		{name: "empty", in: strings.NewReader(" \n"), wantErr: "empty"},
		{name: "empty argument", args: []string{""}, wantErr: "empty"},
		{name: "too long", in: strings.NewReader(strings.Repeat("x", maxAnswer+1)), wantErr: "too long"},
		{name: "binary", args: []string{"a\x00b"}, wantErr: "not text"},
		{name: "interrupted", ctx: canceled, in: never, wantErr: "interrupted"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := tt.ctx
			if ctx == nil {
				ctx = t.Context()
			}

			got, err := answerText(ctx, tt.in, io.Discard, tt.args)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// handed is an answerer whose run is held by another process, played by the test.
func handed(t *testing.T) (*answerer, *store.Log) {
	t.Helper()

	prevPoll, prevPatience := answerPoll, answerPatience
	answerPoll = time.Millisecond

	t.Cleanup(func() { answerPoll, answerPatience = prevPoll, prevPatience })

	dir := t.TempDir()

	log, err := store.Open(dir, systemClock{})
	require.NoError(t, err)

	t.Cleanup(func() { _ = log.Close() })

	a := newAnswerer(runKey{Repo: "o/r"}, dir, io.Discard)
	a.inUse = func(string) (bool, error) { return true, nil }

	return a, log
}

func record(t *testing.T, log *store.Log, typ core.EventType, payload any) {
	t.Helper()

	raw, err := json.Marshal(payload)
	require.NoError(t, err)

	_, err = log.Append(context.WithoutCancel(t.Context()), typ, raw)
	require.NoError(t, err)
}

func TestAnswerer_HandOver(t *testing.T) {
	given := core.AnswerGiven{Issue: 7, ID: "aaaa0007", Request: "r1", Text: "A"}

	tests := []struct {
		events   func(t *testing.T, log *store.Log)
		name     string
		wantErr  string
		taken    bool // by the other process
		gone     bool // the other process
		canceled bool
		late     bool
		broken   bool // the log
		settled  bool
	}{
		{
			name: "delivered", taken: true, settled: true,
			events: func(t *testing.T, log *store.Log) {
				t.Helper()
				// An earlier answer to the same issue is not this one.
				record(t, log, core.EventAnswerGiven, core.AnswerGiven{Issue: 7, Request: "r0"})
				record(t, log, core.EventAnswerFailed, core.AnswerFailed{Issue: 7, Reason: "old"})
				record(t, log, core.EventAnswerGiven, given)
				record(t, log, core.EventAnswerDelivered, core.AnswerDelivered{Issue: 7, ID: "aaaa0007"})
			},
		},
		{
			name: "not delivered", taken: true, settled: true, wantErr: "not delivered to worker aaaa0007: copied",
			events: func(t *testing.T, log *store.Log) {
				t.Helper()
				record(t, log, core.EventAnswerGiven, given)
				record(t, log, core.EventAnswerFailed, core.AnswerFailed{Issue: 7, ID: "aaaa0007", Reason: "copied"})
			},
		},
		{
			name: "refused", taken: true, settled: true, wantErr: "because",
			events: func(t *testing.T, log *store.Log) {
				t.Helper()
				record(t, log, core.EventAnswerRefused, core.AnswerRefused{Issue: 7, Request: "r1", Reason: "because"})
			},
		},
		{
			name: "not sent", taken: true, settled: true, wantErr: "run muster answer again",
			events: func(t *testing.T, log *store.Log) {
				t.Helper()
				record(t, log, core.EventAnswerGiven, given)
				record(t, log, core.EventAnswerFailed, core.AnswerFailed{Issue: 7, ID: "aaaa0007", Reason: "no", NotSent: true})
			},
		},
		{name: "run ended before it took the answer", gone: true},
		{name: "run ended with the answer", gone: true, taken: true, settled: true, wantErr: "ended before it sent the answer"},
		{
			name: "run ended while sending", gone: true, taken: true, settled: true, wantErr: "it may have arrived",
			events: func(t *testing.T, log *store.Log) {
				t.Helper()
				record(t, log, core.EventAnswerGiven, given)
			},
		},
		{name: "interrupted", canceled: true, settled: true, wantErr: "interrupted, the answer was not sent"},
		{name: "interrupted too late", canceled: true, taken: true, settled: true, wantErr: "may still send it"},
		{name: "log unreadable", broken: true, settled: true, wantErr: "the answer was not sent"},
		{name: "log unreadable, answer taken", broken: true, taken: true, settled: true, wantErr: "may still send it"},
		{name: "not taken in time", late: true, settled: true, wantErr: "did not send the answer within 1ms"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, log := handed(t)

			if tt.late {
				answerPatience = time.Millisecond
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			checks := 0
			a.inUse = func(string) (bool, error) {
				checks++
				if checks > 1 {
					return !tt.gone, nil
				}

				if tt.taken {
					requests, err := a.box.Take(t.Context())
					require.NoError(t, err)
					require.Len(t, requests, 1)
				}

				if tt.events != nil {
					tt.events(t, log)
				}

				if tt.broken {
					require.NoError(t, os.WriteFile(filepath.Join(a.dir, store.LogFile), []byte("x\nx\n"), 0o600))
				}

				if tt.canceled {
					cancel()
				}

				return true, nil
			}

			settled, err := a.handOver(ctx, &core.AnswerRequest{ID: "r1", Issue: 7, Text: "A"})
			assert.Equal(t, tt.settled, settled)

			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}

			left, err := a.box.Take(t.Context())
			require.NoError(t, err)
			assert.Empty(t, left, "nothing is left for a later run")
		})
	}
}

// When the other process ends without taking the answer, this one sends it.
func TestAnswerer_Give(t *testing.T) {
	a, _ := handed(t)
	a.inUse = func(string) (bool, error) { return false, nil }

	tries := 0
	a.direct = func(context.Context, *core.AnswerRequest) error {
		tries++
		if tries == 1 {
			return &store.LockedError{}
		}

		return errors.New("second")
	}

	require.EqualError(t, a.give(t.Context(), &core.AnswerRequest{ID: "r1"}), "second")
	assert.Equal(t, 2, tries)
}
