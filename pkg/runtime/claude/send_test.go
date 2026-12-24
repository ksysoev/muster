package claude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestRuntime_SendMessage(t *testing.T) {
	const (
		question = `{"type":"assistant","timestamp":"2026-12-17T10:00:00Z","message":{"content":[{"type":"text","text":"QUESTION: A or B?"}]}}`
		later    = `{"type":"assistant","timestamp":"2026-12-17T10:05:00Z","message":{"content":[{"type":"text","text":"QUESTION: C or D?"}]}}`
		plain    = `{"type":"assistant","timestamp":"2026-12-17T10:00:00Z","message":{"content":[{"type":"text","text":"Done."}]}}`

		asking     = `"state":"done","pid":1,"cwd":"%DIR%/.claude/worktrees/issue-7"`
		blocked    = `"state":"blocked","pid":1,"cwd":"%DIR%/.claude/worktrees/issue-7"`
		working    = `"state":"working","pid":2,"cwd":"%DIR%/.claude/worktrees/issue-7"`
		stopped    = `"state":"done","cwd":"%DIR%"`
		stoppedToo = `"state":"stopped","cwd":"%DIR%"`
		subdir     = `"state":"done","pid":1,"cwd":"%DIR%/.claude/worktrees/issue-7/pkg"`
		otherClone = `"state":"done","pid":1,"cwd":"/elsewhere/repo/.claude/worktrees/issue-7"`
		otherTree  = `"state":"done","pid":1,"cwd":"%DIR%/.claude/worktrees/issue-70"`
		below      = `"state":"working","pid":2,"cwd":"%DIR%/.claude/worktrees/issue-7/pkg"`
		elsewhere  = `"state":"working","pid":2,"cwd":"%DIR%"`
		oops       = "oops"
	)

	ok := &Output{Stdout: []byte("stopped aaaa0007")}
	woke := &Output{Stdout: []byte("note: woke session aaaa0007 with its saved options\nbackgrounded · aaaa0007 · r-7")}
	copied := &Output{Stdout: []byte("note: session aaaa0007 is already running in the background, so this started a copy as bbbb0001")}
	refused := newCommandError([]string{"--bg"}, 1, &Output{Stderr: []byte("no")})

	tests := []struct {
		stopErr    error
		resumeErr  error
		rmErr      error
		wantErr    error
		stop       *Output // nil when claude stop must not be called
		resume     *Output // nil when claude --resume must not be called
		name       string
		transcript string
		wantText   string
		rows       []string // the fields of the worker's row in the lists, in order; "" means no row
		removes    bool     // the copy
	}{
		{name: "delivered", transcript: question, rows: []string{asking, stopped, working}, stop: ok, resume: woke},
		{name: "blocked row", transcript: question, rows: []string{blocked, stoppedToo, working}, stop: ok, resume: woke},
		{
			name: "everything takes a moment", transcript: question, stop: ok, resume: woke,
			rows: []string{asking, asking, stopped, oops, stopped, working},
		},
		{name: "below its worktree", transcript: question, rows: []string{subdir, stopped, working}, stop: ok, resume: woke},
		{name: "back below its worktree", transcript: question, rows: []string{asking, stopped, below}, stop: ok, resume: woke},
		{name: "has no process", transcript: question, rows: []string{stopped, working}, resume: woke},
		{name: "stopped before", transcript: question, rows: []string{stoppedToo, working}, resume: woke},
		{
			name: "claude timed out after it woke the session", transcript: question, rows: []string{asking, stopped, working},
			stop: ok, resume: &Output{}, resumeErr: context.DeadlineExceeded,
		},

		// The worker does not wait for this answer: nothing may touch it.
		{name: "permission", transcript: question, rows: []string{blocked + `,"waitingFor":"permission prompt"`}, wantErr: ErrNotAsking},
		{name: "dialog", transcript: question, rows: []string{blocked + `,"waitingFor":"question"`}, wantErr: ErrNotAsking},
		{name: "working", transcript: question, rows: []string{working}, wantErr: ErrNotAsking},
		{name: "idle", transcript: plain, rows: []string{asking}, wantErr: ErrNotAsking},
		{name: "another question", transcript: later, rows: []string{asking}, wantErr: ErrNotAsking},
		{name: "another checkout", transcript: question, rows: []string{otherClone}, wantErr: ErrOtherCheckout},
		{name: "another worktree", transcript: question, rows: []string{otherTree}, wantErr: ErrOtherCheckout},
		{name: "gone", transcript: question, rows: []string{""}, wantErr: ErrNotAsking},
		{name: "no list", transcript: question, rows: []string{oops}, wantErr: ErrAgentList},

		// A session that a process holds would be copied, so it is not resumed.
		{
			name: "stop fails", transcript: question, rows: []string{asking}, stop: &Output{}, stopErr: refused, wantErr: refused,
		},
		{
			name: "process stays", transcript: question, rows: []string{asking, asking, asking}, stop: ok, wantErr: ErrStillHeld,
		},

		{
			name: "copied all the same", transcript: question, rows: []string{asking, stopped}, stop: ok, resume: copied, removes: true,
			wantErr: ErrCopied, wantText: "bbbb0001",
		},
		{
			name: "copied and the copy is left", transcript: question, rows: []string{asking, stopped}, stop: ok, resume: copied,
			removes: true, rmErr: refused, wantErr: ErrCopied, wantText: "remove it with claude rm bbbb0001",
		},
		{
			name: "refused", transcript: question, rows: []string{asking, stopped}, stop: ok, resume: &Output{}, resumeErr: refused,
			wantErr: refused, wantText: "failed to resume session aaaa0007",
		},
		{
			name: "refused, while the user attaches to the session", transcript: question, rows: []string{asking, stopped},
			stop: ok, resume: &Output{Stderr: []byte("woke session aaaa00071")}, resumeErr: refused, wantErr: refused,
		},
		{
			name: "failed after it woke the session", transcript: question, rows: []string{asking, stopped, working},
			stop: ok, resume: woke, resumeErr: refused,
		},
		{
			name: "not back in its worktree", transcript: question, stop: ok, resume: woke,
			rows: []string{asking, stopped, elsewhere, elsewhere, elsewhere}, wantErr: ErrNotWoken,
			wantText: "woke session",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			writeFile(t, tt.transcript, r.configDir, "projects", "p", "sid-7.jsonl")

			for _, row := range tt.rows {
				list := "[]"

				switch row {
				case "":
				case oops:
					list = oops
				default:
					list = fmt.Sprintf(`[{"id":"aaaa0007","sessionId":"sid-7","kind":"background",%s}]`, replaceDir(row, r.dir))
				}

				runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(list)}, nil).Once()
			}

			if tt.stop != nil {
				runner.EXPECT().Run(mock.Anything, r.dir, []string{"stop", "aaaa0007"}).Return(*tt.stop, tt.stopErr).Once()
			}

			if tt.resume != nil {
				runner.EXPECT().Run(mock.Anything, r.dir,
					[]string{"--bg", "--resume", "sid-7", "The user's answer to your question:\n\n--use /A"}).
					Return(*tt.resume, tt.resumeErr).Once()
			}

			if tt.removes {
				runner.EXPECT().Run(mock.Anything, r.dir, []string{"stop", "bbbb0001"}).Return(Output{}, nil).Once()
				runner.EXPECT().Run(mock.Anything, r.dir, []string{"rm", "bbbb0001"}).Return(Output{}, tt.rmErr).Once()
			}

			err := r.SendMessage(t.Context(), core.SendMessage{
				Issue: 7, ID: "aaaa0007", Worktree: "issue-7", Text: "--use /A", AskedAt: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC),
			})

			if tt.wantErr == nil {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, tt.wantErr)
			require.ErrorContains(t, err, tt.wantText)
			assert.Equal(t, tt.resume == nil, errors.Is(err, core.ErrNotSent))
		})
	}
}

// observeOne looks once at the worker w, whose row has fields, and returns what is seen.
func observeOne(t *testing.T, r *Runtime, runner *MockRunner, w *core.Worker, fields string) core.WorkerObserved {
	t.Helper()

	list := fmt.Sprintf(`[{"id":"aaaa0007","sessionId":"sid-7","kind":"background",%s}]`, fields)
	runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(list)}, nil).Once()

	w.Issue, w.ID = 7, "aaaa0007"

	obs, err := r.ObserveWorkers(t.Context(), []core.Worker{*w})
	require.NoError(t, err)
	require.Len(t, obs, 1)
	require.Nil(t, obs[0].Finished)

	return obs[0].Observed
}

// The main transcript does not change while a subagent asks one thing after the other, so only the job state tells its
// prompts apart.
func TestRuntime_ObserveWorkers_SubagentPrompts(t *testing.T) {
	const waits = `"state":"blocked","waitingFor":"permission prompt","pid":1`

	r, runner := newTestRuntime(t)
	writeFile(t, `{"type":"assistant","timestamp":"2026-12-17T10:00:00Z",`+
		`"message":{"content":[{"type":"tool_use","name":"Agent","input":{"prompt":"x"}}]}}`,
		r.configDir, "projects", "p", "sid-7.jsonl")

	w := core.Worker{Phase: core.PhaseWorking}

	unknown := observeOne(t, r, runner, &w, waits)
	assert.Empty(t, unknown.Ask, "the call of the subagent is not what is asked")

	writeFile(t, `{"needs":"approve Bash: ls"}`, r.jobDir("aaaa0007"), "state.json")

	first := observeOne(t, r, runner, &w, waits)
	assert.Equal(t, "approve Bash: ls", first.Ask)

	w.Phase, w.BlockedOn, w.AskedAt, w.Ask = core.PhaseBlocked, first.BlockedOn, first.AskedAt, first.Ask
	same := observeOne(t, r, runner, &w, waits)
	assert.False(t, w.Changed(&same))

	writeFile(t, `{"needs":"approve Bash: rm x"}`, r.jobDir("aaaa0007"), "state.json")

	second := observeOne(t, r, runner, &w, waits)
	assert.Equal(t, first.AskedAt, second.AskedAt)
	assert.True(t, w.Changed(&second), "the second prompt is another one")
}

// The job state can be there a moment before it says what is needed. Only a shell command is described in the meantime, as
// the words are the same then.
func TestRuntime_ObserveWorkers_NeedsLate(t *testing.T) {
	const write = `approve Write: {"file_path":"/x"}`

	tests := []struct {
		name  string
		tool  string
		state string
		want  string
	}{
		{name: "command", tool: `"name":"Bash","input":{"command":"ls"}`, state: `{}`, want: "approve Bash: ls"},
		{name: "other tool", tool: `"name":"Write","input":{"file_path":"/x"}`, state: `{"needs":""}`},
		{name: "other tool, no job state", tool: `"name":"Write","input":{"file_path":"/x"}`, want: write},
		{name: "other tool, broken job state", tool: `"name":"Write","input":{"file_path":"/x"}`, state: `{`, want: write},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			writeFile(t, `{"type":"assistant","timestamp":"2026-12-17T10:00:00Z","message":{"content":[{"type":"tool_use",`+tt.tool+`}]}}`,
				r.configDir, "projects", "p", "sid-7.jsonl")

			if tt.state != "" {
				writeFile(t, tt.state, r.jobDir("aaaa0007"), "state.json")
			}

			got := observeOne(t, r, runner, &core.Worker{}, `"state":"blocked","waitingFor":"permission prompt","pid":1`)
			assert.Equal(t, tt.want, got.Ask)
		})
	}
}

func TestRuntime_ObserveWorkers_Why(t *testing.T) {
	tests := []struct {
		notes map[string]string
		name  string
		want  string
	}{
		{name: "no notes"},
		{
			name: "end of the log", want: "PR: opening the pull request",
			notes: map[string]string{"log.md": "# Log\n- CI: x\n\n- **PR: opening the pull request**\n\n", "plan.md": "Plan"},
		},
		{
			name:  "plan while there is no log",
			notes: map[string]string{"plan.md": "# Plan\n\n## Size: small\n", "log.md": "\n"}, want: "Size: small",
		},
		{name: "long", notes: map[string]string{"log.md": strings.Repeat("é", 300)}, want: strings.Repeat("é", 199) + "…"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			for name, data := range tt.notes {
				writeFile(t, data, r.jobDir("aaaa0007"), "tmp", "implement-issue", "7", name)
			}

			got := observeOne(t, r, runner, &core.Worker{}, `"state":"blocked","waitingFor":"permission prompt","pid":1`)
			assert.Equal(t, tt.want, got.Why)
		})
	}
}

// claude stop comes before an answer is sent. When the rest fails the worker is not over: its question is still open.
func TestRuntime_ObserveWorkers_StoppedForAnswer(t *testing.T) {
	r, runner := newTestRuntime(t)
	writeFile(t, `{"type":"assistant","timestamp":"2026-12-17T10:00:00Z","message":{"content":[{"type":"text","text":"QUESTION: A or B?"}]}}`,
		r.configDir, "projects", "p", "sid-7.jsonl")

	stopped := `"state":"stopped"`
	answer := &core.Answer{Text: "A", Failure: "no"}

	got := observeOne(t, r, runner, &core.Worker{Answer: answer}, stopped)
	assert.Equal(t, core.WorkerBlocked, got.State)
	assert.Equal(t, "A or B?", got.Ask)

	// The stop went wrong and nothing was sent, so there is no answer, but the session may be stopped all the same.
	got = observeOne(t, r, runner, &core.Worker{NotSent: "claude stop timed out"}, stopped)
	assert.Equal(t, core.WorkerBlocked, got.State)

	// Its transcript cannot be read for a moment: that is no end.
	transcript := filepath.Join(r.configDir, "projects", "p", "sid-7.jsonl")
	require.NoError(t, os.Rename(transcript, transcript+".away"))
	require.NoError(t, os.Mkdir(transcript, 0o700))
	runner.EXPECT().Run(mock.Anything, r.dir, listArgs).
		Return(Output{Stdout: []byte(`[{"id":"aaaa0007","sessionId":"sid-7","kind":"background","state":"stopped"}]`)}, nil).Once()

	obs, err := r.ObserveWorkers(t.Context(), []core.Worker{{Issue: 7, ID: "aaaa0007", Answer: answer}})
	require.Error(t, err)
	assert.Empty(t, obs)
	require.NoError(t, os.Remove(transcript))
	require.NoError(t, os.Rename(transcript+".away", transcript))

	got = observeOne(t, r, runner, &core.Worker{}, stopped)
	assert.Equal(t, core.WorkerEnded, got.State, "stopped by the user")

	answer.DeliveredAt = time.Now()
	got = observeOne(t, r, runner, &core.Worker{Answer: answer}, stopped)
	assert.Equal(t, core.WorkerEnded, got.State, "stopped by the user after the answer")
}

func TestRuntime_ObserveWorkers_Unreadable(t *testing.T) {
	r, runner := newTestRuntime(t)
	runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte("oops")}, nil).Once()

	_, err := r.ObserveWorkers(t.Context(), []core.Worker{{Issue: 7, ID: "aaaa0007"}})
	require.ErrorIs(t, err, core.ErrWorkersUnreadable)
	require.ErrorIs(t, err, ErrAgentList)
}

func TestToolCall_describe(t *testing.T) {
	tests := []struct {
		name  string
		tool  string
		input string
		want  string
	}{
		{name: "none"},
		{name: "command", tool: "Bash", input: `{"command":"ls","description":"List"}`, want: "approve Bash: ls"},
		{name: "other tool", tool: "Write", input: `{ "file_path": "/x" }`, want: `approve Write: {"file_path":"/x"}`},
		{name: "no input", tool: "Write", want: "approve Write"},
		{name: "questions", tool: "AskUserQuestion", input: `{"questions":[{"question":"A or B?"},{"question":"C?"}]}`, want: "A or B?\nC?"},
		{name: "subagent", tool: "Task", input: `{"prompt":"x"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := toolCall{Name: tt.tool, Input: []byte(tt.input)}
			assert.Equal(t, tt.want, c.describe())
		})
	}
}
