package kiro

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadSessionID(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "missing"},
		{name: "empty", data: ""},
		{name: "none yet", data: `{"type":"runStarted","data":{"engine":"v3"}}` + "\n"},
		{
			name: "first one",
			data: `{"type":"runStarted","data":{}}` + "\n" + `{"type":"x","data":{"sessionId":"sess_1"}}` + "\n" + `{"data":{"sessionId":"sess_2"}}`,
			want: "sess_1",
		},
		{name: "line being written", data: `{"type":"runStarted","data":{}}` + "\n" + `{"type":"x","data":{"sessi`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), streamFile)
			if tt.name != "missing" {
				writeFile(t, tt.data, path)
			}

			got, err := readSessionID(path)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	for _, name := range []string{"done", "question", "working", "died", "permission-denied"} {
		t.Run("fixture "+name, func(t *testing.T) {
			got, err := readSessionID(fixture(t, name))

			require.NoError(t, err)
			assert.True(t, strings.HasPrefix(got, "sess_aaaa000"), got)
		})
	}
}

func TestReadFinish(t *testing.T) {
	finished := `{"type":"runFinished","data":{"sessionId":"s","status":"success","stopReason":"end_turn","finalText":"` +
		strings.Repeat("y", 500) + `"}}` + "\n"
	update := `{"type":"sessionUpdate","data":{"sessionId":"s"}}` + "\n"

	tests := []struct {
		want finish
		name string
		data string
	}{
		{name: "empty"},
		{name: "not finished", data: update + update},
		{name: "finished", data: update + finished, want: finish{Status: "success", StopReason: "end_turn", FinalText: strings.Repeat("y", 500)}},
		{
			name: "longer than the window", data: finished,
			want: finish{Status: "success", StopReason: "end_turn", FinalText: strings.Repeat("y", 500)},
		},
		{
			name: "line being written after it", data: finished + `{"type":"sess`,
			want: finish{Status: "success", StopReason: "end_turn", FinalText: strings.Repeat("y", 500)},
		},
		{name: "finished before more events", data: finished + update},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), streamFile)
			writeFile(t, tt.data, path)

			got, ended, err := readFinish(path, 100)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.want != finish{}, ended)
		})
	}

	_, ended, err := readFinish(filepath.Join(t.TempDir(), "missing"), 100)
	require.NoError(t, err)
	assert.False(t, ended)
}

func TestFinish_question(t *testing.T) {
	tests := []struct {
		text string
		want string
	}{
		{text: "I looked.\n\nQUESTION: red or blue?", want: "red or blue?"},
		{text: "  ## **QUESTION:** which one?\nA or B", want: "which one?\nA or B"},
		{text: "There is one QUESTION: left"},
		{text: "Question: red?"},
		{text: ""},
	}

	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			f := &finish{FinalText: tt.text}

			assert.Equal(t, tt.want != "", f.isQuestion())
			assert.Equal(t, tt.want, f.question())
		})
	}
}

func TestReadResumed(t *testing.T) {
	const id = "sess_aaaa0002-0000-4000-8000-000000000002"

	before := `{"type":"runFinished","data":{"sessionId":"` + id + `","status":"success","finalText":"QUESTION: A or B?"}}` + "\n"

	tests := []struct {
		name  string
		after string
		want  resumed
	}{
		{name: "nothing yet", want: resumed{}},
		{name: "the resumed fixture", after: "resumed", want: resumed{taken: true, sessions: true}},
		{name: "the failed fixture", after: "resume-failed", want: resumed{runError: "Session '" + id + "' not found"}},
		{
			name:  "loaded the session only",
			after: `{"type":"sandboxStatus","data":{"sessionId":"` + id + `"}}` + "\n" + `{"type":"sessionUpd`,
			want:  resumed{sessions: true},
		},
		{
			name: "another session took a message",
			after: `{"type":"sessionUpdate","data":{"sessionId":"sess_other","update":{"_meta":{"kiro":{"kind":"user_message_id_assigned"}}}}}` +
				"\n",
			want: resumed{sessions: true},
		},
		{
			name:  "a turn that failed first took nothing",
			after: `{"type":"runFinished","data":{"sessionId":"` + id + `","status":"error"}}` + "\n",
			want:  resumed{failed: "error", sessions: true},
		},
		{
			name: "a turn that failed after the message got its id took it",
			after: `{"type":"sessionUpdate","data":{"sessionId":"` + id +
				`","update":{"_meta":{"kiro":{"kind":"user_message_id_assigned"}}}}}` + "\n" +
				`{"type":"runFinished","data":{"sessionId":"` + id + `","status":"error"}}` + "\n",
			want: resumed{taken: true, sessions: true},
		},
		{
			name:  "a run that finished took it",
			after: `{"type":"runFinished","data":{"sessionId":"` + id + `","status":"success"}}` + "\n",
			want:  resumed{taken: true, sessions: true},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), streamFile)

			if tt.after == "resumed" || tt.after == "resume-failed" {
				appendFixture(t, path, before, tt.after)
			} else {
				writeFile(t, before+tt.after, path)
			}

			got, err := readResumed(path, int64(len(before)), id)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	got, err := readResumed(filepath.Join(t.TempDir(), "missing"), 0, id)
	require.NoError(t, err)
	assert.Equal(t, resumed{}, got, "a missing stream has nothing")
}

// appendFixture writes head to the file at path, then the recorded stream called name.
func appendFixture(t *testing.T, path, head, name string) {
	t.Helper()

	src, err := os.Open(fixture(t, name))
	require.NoError(t, err)

	defer func() { _ = src.Close() }()

	writeFile(t, head, path)

	dest, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	require.NoError(t, err)

	_, err = io.Copy(dest, src)
	require.NoError(t, errors.Join(err, dest.Close()))
}

// A stream that cannot be read is an error that keeps its cause, unlike a missing one.
func TestStream_Unreadable(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		call func() error
		name string
		want string
	}{
		{name: "session id", want: "failed to look for the session id: ", call: func() error {
			_, err := readSessionID(dir)

			return err
		}},
		{name: "resumed", want: "failed to read what the run wrote: ", call: func() error {
			_, err := readResumed(dir, 0, "s")

			return err
		}},
		{name: "finish", want: "failed to read the end of the stream: ", call: func() error {
			_, _, err := readFinish(dir, tailSize)

			return err
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()

			var pathErr *fs.PathError

			require.ErrorAs(t, err, &pathErr)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}
