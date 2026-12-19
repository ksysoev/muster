package claude

import (
	"context"
	"encoding/json"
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

// replaceDir puts dir in place of %DIR%.
func replaceDir(s, dir string) string { return strings.ReplaceAll(s, "%DIR%", dir) }

// withRow returns the agents fixture with change applied to its only row.
func withRow(t *testing.T, fixture string, change func(row map[string]any)) string {
	t.Helper()

	var rows []map[string]any

	require.NoError(t, json.Unmarshal([]byte(fixture), &rows))
	require.Len(t, rows, 1)
	change(rows[0])

	out, err := json.Marshal(rows)
	require.NoError(t, err)

	return string(out)
}

// TestRuntime_ObserveWorkers_Fixtures checks every state on the output of a real claude (see docs/runtime-claude.md).
func TestRuntime_ObserveWorkers_Fixtures(t *testing.T) {
	permission := readFixture(t, "agents", "permission.json")
	questionText := readFixture(t, "transcript", "question-done.jsonl")
	permissionText := readFixture(t, "transcript", "permission.jsonl")
	plainText := `{"type":"assistant","timestamp":"2026-12-16T14:00:00Z","message":{"content":[{"type":"text","text":"All done."}]}}` + "\n"

	questionAt := lastTimestamp(t, questionText)
	permissionAt := lastTimestamp(t, permissionText)

	const command = "approve Bash: echo hi > perm2.txt"

	last, ok := lastMessageIn([]byte(questionText))
	require.True(t, ok)

	_, question, ok := strings.Cut(last.Text, "QUESTION: ")
	require.True(t, ok)
	require.True(t, strings.HasPrefix(question, "Should I use red or blue?\n"), question)

	tests := []struct {
		name       string
		list       string
		transcript string
		id         string
		want       core.WorkerObserved
	}{
		{
			name: "working", list: readFixture(t, "agents", "working.json"), id: "aaaa0001",
			transcript: questionText, // an old question does not matter while it works
			want:       core.WorkerObserved{State: core.WorkerWorking},
		},
		{
			name: "permission", list: permission, id: "aaaa0002", transcript: permissionText,
			want: core.WorkerObserved{State: core.WorkerBlocked, BlockedOn: core.BlockedOnPermission, AskedAt: permissionAt, Ask: command},
		},
		{
			// The spike never saw a dialog: this is the permission row with another waitingFor.
			name: "dialog", id: "aaaa0002", transcript: permissionText,
			list: withRow(t, permission, func(row map[string]any) { row["waitingFor"] = "question" }),
			want: core.WorkerObserved{State: core.WorkerBlocked, BlockedOn: core.BlockedOnDialog, AskedAt: permissionAt, Ask: command},
		},
		{
			name: "question, blocked", list: readFixture(t, "agents", "question-blocked.json"), id: "aaaa0005",
			transcript: questionText,
			want:       core.WorkerObserved{State: core.WorkerBlocked, BlockedOn: core.BlockedOnQuestion, AskedAt: questionAt, Ask: question},
		},
		{
			name: "question, done", list: readFixture(t, "agents", "question-done.json"), id: "aaaa0003",
			transcript: questionText,
			want:       core.WorkerObserved{State: core.WorkerBlocked, BlockedOn: core.BlockedOnQuestion, AskedAt: questionAt, Ask: question},
		},
		{
			name: "blocked without a question", list: readFixture(t, "agents", "question-blocked.json"), id: "aaaa0005",
			transcript: plainText, want: core.WorkerObserved{State: core.WorkerIdle},
		},
		{
			name: "done", list: readFixture(t, "agents", "done.json"), id: "aaaa0001", transcript: plainText,
			want: core.WorkerObserved{State: core.WorkerIdle},
		},
		{
			name: "done without a transcript", list: readFixture(t, "agents", "done.json"), id: "aaaa0001",
			want: core.WorkerObserved{State: core.WorkerIdle},
		},
		{
			name: "done and its process gone", id: "aaaa0001", transcript: plainText,
			list: withRow(t, readFixture(t, "agents", "done.json"), func(row map[string]any) { delete(row, "pid") }),
			want: core.WorkerObserved{State: core.WorkerEnded, EndState: core.EndStopped},
		},
		{
			name: "question and its process gone", id: "aaaa0003", transcript: questionText,
			list: withRow(t, readFixture(t, "agents", "question-done.json"), func(row map[string]any) { delete(row, "pid") }),
			want: core.WorkerObserved{State: core.WorkerBlocked, BlockedOn: core.BlockedOnQuestion, AskedAt: questionAt, Ask: question},
		},
		{
			name: "stopped", list: readFixture(t, "agents", "stopped.json"), id: "aaaa0004",
			want: core.WorkerObserved{State: core.WorkerEnded, EndState: core.EndStopped},
		},
		{
			name: "failed", id: "aaaa0004",
			list: withRow(t, readFixture(t, "agents", "stopped.json"), func(row map[string]any) { row["state"] = "failed" }),
			want: core.WorkerObserved{State: core.WorkerEnded, EndState: core.EndFailed},
		},
		{
			name: "gone", list: readFixture(t, "agents", "gone.json"), id: "aaaa0001",
			want: core.WorkerObserved{State: core.WorkerEnded, EndState: core.EndGone},
		},
		{
			name: "row without a state", id: "aaaa0001",
			list: withRow(t, readFixture(t, "agents", "working.json"), func(row map[string]any) { delete(row, "state") }),
			want: core.WorkerObserved{State: core.WorkerEnded, EndState: core.EndGone},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(tt.list)}, nil).Once()

			if tt.transcript != "" {
				writeFile(t, tt.transcript, r.configDir, "projects", "-work-repo", tt.id+"-0000-4000-8000-00000000000"+tt.id[7:]+".jsonl")
			}

			obs, err := r.ObserveWorkers(t.Context(), []core.Worker{{Issue: 7, ID: tt.id, Phase: core.PhaseWorking}})

			tt.want.Issue, tt.want.ID = 7, tt.id

			require.NoError(t, err)
			require.Len(t, obs, 1)

			// The time of the transcript is that of the test; progress_test.go covers it.
			if tt.transcript != "" && tt.want.State != core.WorkerEnded {
				assert.WithinDuration(t, time.Now(), obs[0].Observed.ActiveAt, time.Minute)
			}

			obs[0].Observed.ActiveAt = time.Time{}

			assert.Equal(t, []core.Observation{{Observed: tt.want}}, obs)
		})
	}
}

// A prompt is in the session list, so it is reported without the transcript. A question is only in the transcript.
func TestRuntime_ObserveWorkers_TranscriptUnreadable(t *testing.T) {
	blocked := func(on core.BlockedOn) []core.Observation {
		return []core.Observation{{Observed: core.WorkerObserved{Issue: 7, ID: "aaaa0002", State: core.WorkerBlocked, BlockedOn: on}}}
	}
	permission := readFixture(t, "agents", "permission.json")

	tests := []struct {
		waitingFor any
		name       string
		want       []core.Observation
		wantErr    bool
	}{
		{name: "permission", waitingFor: "permission prompt", want: blocked(core.BlockedOnPermission)},
		{name: "dialog", waitingFor: "question", want: blocked(core.BlockedOnDialog)},
		{name: "question or idle", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			list := withRow(t, permission, func(row map[string]any) { row["waitingFor"] = tt.waitingFor })
			runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(list)}, nil).Once()

			// A directory in place of the transcript cannot be read.
			require.NoError(t, os.MkdirAll(filepath.Join(r.configDir, "projects", "p", "aaaa0002-0000-4000-8000-000000000002.jsonl"), 0o750))

			obs, err := r.ObserveWorkers(t.Context(), []core.Worker{{Issue: 7, ID: "aaaa0002", Phase: core.PhaseWorking}})

			assert.Equal(t, tt.wantErr, err != nil)
			assert.Equal(t, tt.want, obs)
		})
	}
}

// lastTimestamp returns the timestamp of the last assistant line of a transcript that has no subagents.
func lastTimestamp(t *testing.T, transcript string) time.Time {
	t.Helper()

	var last time.Time

	for line := range strings.Lines(transcript) {
		var entry struct {
			Timestamp time.Time `json:"timestamp"`
			Type      string    `json:"type"`
		}

		require.NoError(t, json.Unmarshal([]byte(line), &entry))

		if entry.Type == "assistant" {
			last = entry.Timestamp
		}
	}

	require.False(t, last.IsZero())

	return last
}

func TestRuntime_ObserveWorkers_Result(t *testing.T) {
	workers := []core.Worker{
		{Issue: 7, ID: "aaaa0001", Phase: core.PhaseWorking}, {Issue: 8, ID: "aaaa0008", Phase: core.PhaseWorking},
	}
	finished := core.Observation{Finished: &core.WorkerFinished{
		Issue: 7, ID: "aaaa0001", Status: core.ResultPROpen, PRURL: "https://github.com/o/r/pull/9", CI: "green",
	}}

	tests := []struct {
		name    string
		list    string
		want    []core.Observation
		wantErr bool
	}{
		{
			name: "wins over the session's state", list: readFixture(t, "agents", "gone.json"),
			want: []core.Observation{finished, {Observed: core.WorkerObserved{
				Issue: 8, ID: "aaaa0008", State: core.WorkerEnded, EndState: core.EndGone,
			}}},
		},
		{name: "found without the session list", list: "oops", wantErr: true, want: []core.Observation{finished}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)

			// The result is written while the sessions are listed, just before the session ends.
			runner.EXPECT().Run(mock.Anything, r.dir, listArgs).RunAndReturn(func(context.Context, string, ...string) (Output, error) {
				writeFile(t, "status: pr-open https://github.com/o/r/pull/9 ci=green\nfollow-ups: -\n",
					r.configDir, "jobs", "aaaa0001", "tmp", "implement-issue", "7", "result.md")

				return Output{Stdout: []byte(tt.list)}, nil
			}).Once()

			obs, err := r.ObserveWorkers(t.Context(), workers)

			assert.Equal(t, tt.wantErr, err != nil)
			assert.Equal(t, tt.want, obs)
		})
	}
}

// ReadResults reads the notes alone: it never lists the sessions, so it works while claude agents does not.
func TestRuntime_ReadResults(t *testing.T) {
	workers := []core.Worker{
		{Issue: 7, ID: "aaaa0001", Phase: core.PhaseWorking}, {Issue: 8, ID: "aaaa0008", Phase: core.PhaseWorking},
	}

	r, _ := newTestRuntime(t)
	writeFile(t, "status: pr-open https://github.com/o/r/pull/9 ci=green\nfollow-ups: -\n",
		r.configDir, "jobs", "aaaa0001", "tmp", "implement-issue", "7", "result.md")

	results, err := r.ReadResults(t.Context(), workers)

	require.NoError(t, err)
	assert.Equal(t, []core.WorkerFinished{
		{Issue: 7, ID: "aaaa0001", Status: core.ResultPROpen, PRURL: "https://github.com/o/r/pull/9", CI: "green"},
	}, results)
}

func TestRuntime_result(t *testing.T) {
	tests := []struct {
		files map[string]string
		name  string
		want  string // the reason, empty for no result
	}{
		{name: "no notes"},
		{name: "notes without a result", files: map[string]string{"implement-issue/7/log.md": "x"}},
		{name: "empty result", files: map[string]string{"implement-issue/7/result.md": "\n"}},
		{name: "in the issue's notes", files: map[string]string{"implement-issue/7/result.md": "status: failed a"}, want: "a"},
		{name: "in the other place", files: map[string]string{"notes/result.md": "status: failed b"}, want: "b"},
		{
			name: "first place with files wins",
			files: map[string]string{
				"implement-issue/7/sub/brief.md": "x", "notes/result.md": "status: failed b",
			},
		},
		{name: "another issue's", files: map[string]string{"implement-issue/8/result.md": "status: failed c"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := newTestRuntime(t)

			for name, data := range tt.files {
				writeFile(t, data, r.configDir, "jobs", "aaaa0001", "tmp", filepath.FromSlash(name))
			}

			got, err := r.result(&core.Worker{Issue: 7, ID: "aaaa0001"})

			require.NoError(t, err)

			if tt.want == "" {
				assert.Nil(t, got)

				return
			}

			require.NotNil(t, got)
			assert.Equal(t, core.WorkerFinished{Issue: 7, ID: "aaaa0001", Status: core.ResultFailed, Reason: tt.want}, *got)
		})
	}
}

// The kept notes count only once the job directory is gone, and a result in them only when this worker can have written
// it.
func TestRuntime_result_KeptNotes(t *testing.T) {
	r, _ := newTestRuntime(t)
	asked := time.Now()
	w := &core.Worker{Issue: 7, ID: "aaaa0001", RequestedAt: asked}
	kept := filepath.Join(r.keptNotes(7), resultFile)

	// The worker's own result counts whatever the clock says.
	own := filepath.Join(r.jobDir("aaaa0001"), "tmp", "notes", resultFile)
	writeFile(t, "status: failed own", own)
	require.NoError(t, os.Chtimes(own, asked, asked.Add(-time.Hour)))

	got, err := r.result(w)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "own", got.Reason)
	require.NoError(t, os.Remove(own))

	writeFile(t, "status: failed kept", kept)
	require.NoError(t, os.MkdirAll(r.jobDir("aaaa0001"), 0o750))

	got, err = r.result(w)
	require.NoError(t, err)
	assert.Nil(t, got, "the job directory is still there")

	require.NoError(t, os.RemoveAll(r.jobDir("aaaa0001")))

	got, err = r.result(w)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "kept", got.Reason)

	require.NoError(t, os.Chtimes(kept, asked, asked.Add(-time.Minute)))

	got, err = r.result(w)
	require.NoError(t, err)
	assert.Nil(t, got, "an earlier worker wrote it")

	writeFile(t, "x", r.keptNotes(7), "brief.md")

	got, err = r.result(w)
	require.NoError(t, err)
	assert.Nil(t, got, "a newer file next to it changes nothing")
}

func TestParseResult(t *testing.T) {
	failed := func(line string) core.WorkerFinished {
		return core.WorkerFinished{Status: core.ResultFailed, Reason: "cannot read the first line of result.md: " + line}
	}

	tests := []struct {
		name  string
		data  string
		want  core.WorkerFinished
		blank bool
	}{
		{
			name: "pr-open", data: "status: pr-open https://github.com/o/r/pull/9 ci=pending\nfollow-ups: #1\n",
			want: core.WorkerFinished{Status: core.ResultPROpen, PRURL: "https://github.com/o/r/pull/9", CI: "pending"},
		},
		{
			name: "pr-open without ci", data: "status: pr-open http://github.com/o/r/pull/9",
			want: core.WorkerFinished{Status: core.ResultPROpen, PRURL: "http://github.com/o/r/pull/9"},
		},
		{
			name: "stopped", data: "status: stopped needs a decision: a or b\r\nmore",
			want: core.WorkerFinished{Status: core.ResultStopped, Reason: "needs a decision: a or b"},
		},
		{
			name: "failed", data: "status: failed no network",
			want: core.WorkerFinished{Status: core.ResultFailed, Reason: "no network"},
		},
		{name: "blank", data: " \n\n", blank: true},
		{name: "pr-open without a URL", data: "status: pr-open", want: failed(`"status: pr-open"`)},
		{name: "pr-open with a bad URL", data: "status: pr-open javascript:x", want: failed(`"status: pr-open javascript:x"`)},
		{
			name: "pr-open with more text", data: "status: pr-open https://x/1 (draft), ci=pending, ci=later: slow",
			want: core.WorkerFinished{Status: core.ResultPROpen, PRURL: "https://x/1", CI: "pending"},
		},
		{
			name: "pr-open with other text only", data: "status: pr-open https://x/1 - fancy=1",
			want: core.WorkerFinished{Status: core.ResultPROpen, PRURL: "https://x/1"},
		},
		{
			name: "pr-open with punctuation", data: "**status: pr-open: <https://x/1>, ci=green**",
			want: core.WorkerFinished{Status: core.ResultPROpen, PRURL: "https://x/1", CI: "green"},
		},
		{
			name: "stopped with punctuation", data: "status: stopped: too big",
			want: core.WorkerFinished{Status: core.ResultStopped, Reason: "too big"},
		},
		{
			name: "stopped without a reason", data: "status: stopped\nmore",
			want: core.WorkerFinished{Status: core.ResultStopped, Reason: "no reason given"},
		},
		{
			name: "failed without a reason", data: "status: failed ",
			want: core.WorkerFinished{Status: core.ResultFailed, Reason: "no reason given"},
		},
		{name: "another word", data: "status: stoppedish", want: failed(`"status: stoppedish"`)},
		{name: "something else", data: "# Report", want: failed(`"# Report"`)},
		{name: "a long line", data: strings.Repeat("é", 300), want: failed(`"` + strings.Repeat("é", 200) + `..."`)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseResult(tt.data)

			assert.Equal(t, !tt.blank, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestReadLastMessage(t *testing.T) {
	line := func(text, extra string) string {
		return `{"type":"assistant","timestamp":"2026-12-16T14:00:00Z"` + extra + `,"message":{"content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
	}
	noise := strings.Repeat(`{"type":"progress","note":"`+strings.Repeat("x", 80)+`"}`+"\n", 50)

	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "empty"},
		{name: "last of two", data: line("one", "") + line("two", ""), want: "two"},
		{name: "subagents ignored", data: line("main", "") + line("sub", `,"isSidechain":true`), want: "main"},
		{name: "other lines ignored", data: line("one", "") + `{"type":"user","message":{"content":"say \"assistant\""}}` + "\n", want: "one"},
		{name: "line being written", data: line("one", "") + `{"type":"assistant","mess`, want: "one"},
		{name: "outside the first window", data: line("early", "") + noise, want: "early"},
		{name: "longer than the window", data: line(strings.Repeat("y", 900), ""), want: strings.Repeat("y", 900)},
		{name: "no message", data: noise},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.jsonl")
			writeFile(t, tt.data, path)

			got, err := readLastMessage(path, 100)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Text)
		})
	}

	got, err := readLastMessage(filepath.Join(t.TempDir(), "missing"), 100)
	require.NoError(t, err)
	assert.Equal(t, message{}, got)
}

func TestMessage_isQuestion(t *testing.T) {
	tests := []struct {
		text string
		want bool
	}{
		{text: "QUESTION: red or blue?", want: true},
		{text: "I looked at it.\n\n  ## **QUESTION:** which one?", want: true},
		{text: "There is one QUESTION: left"},
		{text: "Question: red?"},
		{text: ""},
	}

	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			assert.Equal(t, tt.want, (&message{Text: tt.text}).isQuestion())
		})
	}
}
