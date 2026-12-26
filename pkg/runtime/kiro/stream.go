package kiro

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"unicode"
)

// Event types of the stream of kiro-cli chat --output-format stream-json. Any other type is ignored.
const (
	// eventRunStarted is the first event of a run. It names the engine.
	eventRunStarted = "runStarted"
	// eventRunFinished is the last event of a run: the turn ended.
	eventRunFinished = "runFinished"
	// statusSuccess is the status of a run that ended its turn normally.
	statusSuccess = "success"
	// eventRunError is an event of a run that failed, such as one that resumes a session that is not there.
	eventRunError = "runError"
	// kindMessageTaken is the kind of the sessionUpdate event that gives the message of the user an id: the session took
	// it.
	kindMessageTaken = "user_message_id_assigned"
)

const (
	// tailSize is how much of a stream is read first, from its end, to find how the run finished. Streams can be large
	// and are read at every poll.
	tailSize = 1 << 20
	// headSize is how much of a stream is read to find its engine and its session id. They are in the first few events.
	headSize = 1 << 20
	// maxAsk is the most characters of what a worker asks that are kept.
	maxAsk = 2000
	// maxWhy is the most characters of a line of kiro-cli's standard error that are quoted.
	maxWhy = 300
)

// questionPattern matches the line a worker's question starts with, also as a heading or in bold.
var questionPattern = regexp.MustCompile(`(?m)^[ \t#*_]*QUESTION:[ \t*_]*`)

// event is one line of the stream, with the fields muster reads.
type event struct {
	Type string `json:"type"`
	Data struct {
		SessionID  string `json:"sessionId"`
		Status     string `json:"status"`
		StopReason string `json:"stopReason"`
		FinalText  string `json:"finalText"`
		Message    string `json:"message"`
		Engine     string `json:"engine"`
		Update     struct {
			Meta struct {
				Kiro struct {
					Kind string `json:"kind"`
				} `json:"kiro"`
			} `json:"_meta"`
		} `json:"update"`
	} `json:"data"`
}

// finish is how a run finished, from its runFinished event.
type finish struct {
	// Status is "success" for a turn that ended normally.
	Status string
	// StopReason is why the turn ended, such as "end_turn".
	StopReason string
	// FinalText is the last message of the worker.
	FinalText string
}

// isQuestion reports whether the last message asks the user something: a line of it starts with QUESTION:.
func (f *finish) isQuestion() bool {
	return questionPattern.MatchString(f.FinalText)
}

// question returns what the last message asks: everything after the marker, cut to maxAsk characters, as the Claude
// runtime has it.
func (f *finish) question() string {
	at := questionPattern.FindStringIndex(f.FinalText)
	if at == nil {
		return ""
	}

	return shorten(strings.TrimSpace(f.FinalText[at[1]:]), maxAsk)
}

// readSessionID returns the session id of the first event in the stream at path that has one, or "" when there is none
// yet. A missing stream has none.
func readSessionID(path string) (string, error) {
	e, err := firstEvent(path, func(e *event) bool { return e.Data.SessionID != "" })
	if err != nil {
		return "", fmt.Errorf("failed to look for the session id: %w", err)
	}

	return e.Data.SessionID, nil
}

// readEngine returns the engine that the first run in the stream at path ran on, such as engineV3, or "" when the stream
// does not say. The session stays with that engine. A missing stream says nothing.
func readEngine(path string) (string, error) {
	e, err := firstEvent(path, func(e *event) bool { return e.Type == eventRunStarted })
	if err != nil {
		return "", fmt.Errorf("failed to look for the engine: %w", err)
	}

	return e.Data.Engine, nil
}

// firstEvent returns the first event for which match is true in the first headSize bytes of the stream at path, the
// zero event when there is none. A missing stream has none.
func firstEvent(path string, match func(e *event) bool) (event, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return event{}, nil
	}

	if err != nil {
		return event{}, fmt.Errorf("failed to open the stream: %w", err)
	}

	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(io.LimitReader(f, headSize))
	sc.Buffer(make([]byte, 0, 64*1024), headSize)

	for sc.Scan() {
		var e event

		// A line that is not JSON, such as the last one while it is written, is skipped.
		if json.Unmarshal(sc.Bytes(), &e) == nil && match(&e) {
			return e, nil
		}
	}

	// A line longer than headSize is not one of the first events that muster looks for.
	if err := sc.Err(); err != nil && !errors.Is(err, bufio.ErrTooLong) {
		return event{}, fmt.Errorf("failed to read the stream: %w", err)
	}

	return event{}, nil
}

// resumed is what a run that resumes a session wrote to the stream.
type resumed struct {
	// runError is the message of its runError event, "" when there is none.
	runError string
	// failed is the status of a runFinished of the session that is not a success, before the message got an id: the
	// turn ended before it took the message. "" when there is none.
	failed string
	// taken is true when the session took the message: an event gave it an id, or the turn finished with success.
	taken bool
	// sessions is true when an event names a session: the run has loaded one, so it may have the message.
	sessions bool
}

// readResumed returns what a run that resumes the session id wrote to the stream at path after the first offset bytes.
// A missing stream has nothing.
func readResumed(path string, offset int64, id string) (resumed, error) {
	var res resumed

	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return res, nil
	}

	if err != nil {
		return res, fmt.Errorf("failed to open the stream: %w", err)
	}

	defer func() { _ = f.Close() }()

	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return res, fmt.Errorf("failed to skip what was read before: %w", err)
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), tailSize)

	for sc.Scan() {
		var e event

		// A line that is not JSON, such as the last one while it is written, is skipped.
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}

		if e.Data.SessionID != "" {
			res.sessions = true
		}

		switch {
		case e.Type == eventRunError && res.runError == "":
			res.runError = e.Data.Message
		case e.Data.SessionID == id && e.Type == eventRunFinished && e.Data.Status != statusSuccess && res.failed == "":
			res.failed = cmp.Or(e.Data.Status, "unknown")
		case e.Data.SessionID == id && (e.Type == eventRunFinished || e.Data.Update.Meta.Kiro.Kind == kindMessageTaken):
			res.taken = true

			return res, nil
		}
	}

	// A line longer than tailSize, such as a large tool result, ends the reading. Only a run that loaded the session writes
	// one, so it may have the message.
	if err := sc.Err(); errors.Is(err, bufio.ErrTooLong) {
		res.sessions = true
	} else if err != nil {
		return res, fmt.Errorf("failed to read what the run wrote: %w", err)
	}

	return res, nil
}

// readFinish returns how the run of the stream at path finished, and false when it has not: its last complete event
// is not runFinished. It looks at the last window bytes first and at ever more of the file until it finds a complete
// event or reaches the start. A missing stream has not finished.
func readFinish(path string, window int64) (end finish, finished bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return finish{}, false, nil
	}

	if err != nil {
		return finish{}, false, fmt.Errorf("failed to open the stream: %w", err)
	}

	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return finish{}, false, fmt.Errorf("failed to read the size of the stream: %w", err)
	}

	for size := info.Size(); ; window *= 4 {
		start := max(0, size-window)

		tail, err := io.ReadAll(io.NewSectionReader(f, start, size-start))
		if err != nil {
			return finish{}, false, fmt.Errorf("failed to read the end of the stream: %w", err)
		}

		if e, ok := lastEvent(tail); ok || start == 0 {
			if !ok || e.Type != eventRunFinished {
				return finish{}, false, nil
			}

			return finish{Status: e.Data.Status, StopReason: e.Data.StopReason, FinalText: e.Data.FinalText}, true, nil
		}
	}
}

// lastEvent returns the last event in the lines of data. Lines that are not JSON, such as a first line that was cut or
// a last one still being written, are skipped.
func lastEvent(data []byte) (event, bool) {
	for len(data) > 0 {
		var line []byte

		if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
			data, line = data[:i], data[i+1:]
		} else {
			data, line = nil, data
		}

		var e event
		if len(bytes.TrimSpace(line)) > 0 && json.Unmarshal(line, &e) == nil && e.Type != "" {
			return e, true
		}
	}

	return event{}, false
}

// lastLine returns the last line of the file at path that is not blank, cleaned of control characters and cut to
// maxWhy characters, or "" when there is none or the file cannot be read: it only adds to a message.
func lastLine(path string) string {
	data, err := readTail(path, 64*1024)
	if err != nil {
		return ""
	}

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")

	return clean(lines[len(lines)-1])
}

// clean returns line without control characters and surrounding space, cut to maxWhy characters, to be quoted.
func clean(line string) string {
	line = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}

		return r
	}, line)

	return shorten(strings.TrimSpace(line), maxWhy)
}

// readTail returns the last size bytes of the file at path, or all of it when it is smaller.
func readTail(path string, size int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open the file: %w", err)
	}

	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("failed to read the size of the file: %w", err)
	}

	start := max(0, info.Size()-size)

	data, err := io.ReadAll(io.NewSectionReader(f, start, info.Size()-start))
	if err != nil {
		return nil, fmt.Errorf("failed to read the end of the file: %w", err)
	}

	return data, nil
}

// shorten returns s, cut to limit characters when it is longer.
func shorten(s string, limit int) string {
	if runes := []rune(s); len(runes) > limit {
		return string(runes[:limit]) + "..."
	}

	return s
}
