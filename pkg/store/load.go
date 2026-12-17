package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"

	"github.com/ksysoev/muster/pkg/core"
)

// Errors wrapped by LineError, saying what is wrong with a line of the log.
var (
	// ErrCorrupt means a line is not a valid event.
	ErrCorrupt = errors.New("corrupt event")
	// ErrVersion means a line has a schema version this build does not know.
	ErrVersion = errors.New("unknown schema version")
	// ErrSequence means a line's sequence number does not follow the previous line's.
	ErrSequence = errors.New("sequence gap")
)

// LineError is returned when a line of the log cannot be loaded. Loading stops at the first such line.
type LineError struct {
	// Err says what is wrong: ErrCorrupt, ErrVersion or ErrSequence, possibly wrapping a decoding error.
	Err error
	// Path is the log file.
	Path string
	// Line is the 1-based line number.
	Line int
}

// newLineError returns a *LineError for line (1-based) of the log file at path, with err saying what is wrong.
func newLineError(path string, line int, err error) *LineError {
	return &LineError{Err: err, Path: path, Line: line}
}

// Error returns the message, naming the file and the line.
func (e *LineError) Error() string {
	return fmt.Sprintf("%s line %d: %v", e.Path, e.Line, e.Err)
}

// Unwrap returns the underlying error.
func (e *LineError) Unwrap() error {
	return e.Err
}

// Load reads the event log at path without taking the lock, so it can be used while a writer holds it.
// A missing file is an empty log: Load returns no events and no error.
//
// A last line that has no trailing newline and is not valid JSON is a write cut short by a crash: it is dropped
// with a warning. Any other line that is not a valid event, has an unknown schema version or breaks the sequence
// 1, 2, 3... stops loading with a *LineError naming the line.
func Load(path string) ([]core.Event, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to open event log: %w", err)
	}

	defer func() { _ = f.Close() }()

	p, err := parse(f, path)
	if err != nil {
		return nil, err
	}

	return p.events, nil
}

// parsed is the result of reading a log file.
type parsed struct {
	events []core.Event
	// end is the offset just past the last kept line, its newline included when it has one.
	end int64
	// missingNewline is true when the last kept line has no trailing newline.
	missingNewline bool
	// dropped is true when a truncated last line was dropped.
	dropped bool
}

// parse reads events from r, the log file at path, line by line. Lines may be of any length.
func parse(r io.Reader, path string) (parsed, error) {
	var p parsed

	br := bufio.NewReader(r)

	for line := 1; ; line++ {
		b, err := br.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return parsed{}, fmt.Errorf("failed to read event log %s: %w", path, err)
		}

		if len(b) == 0 {
			return p, nil
		}

		complete := b[len(b)-1] == '\n'
		if !complete && !json.Valid(b) {
			slog.Warn("Dropping truncated last line of event log",
				slog.String("file", path), slog.Int("line", line), slog.Int("bytes", len(b)))

			p.dropped = true

			return p, nil
		}

		e, err := decodeLine(bytes.TrimSuffix(b, []byte("\n")), uint64(len(p.events))+1)
		if err != nil {
			return parsed{}, newLineError(path, line, err)
		}

		p.events = append(p.events, e)
		p.end += int64(len(b))

		if !complete {
			p.missingNewline = true

			return p, nil
		}
	}
}

// decodeLine decodes one line of the log and checks it is the event with sequence number wantSeq.
func decodeLine(b []byte, wantSeq uint64) (core.Event, error) {
	var head struct {
		Version int `json:"v"`
	}

	if err := json.Unmarshal(b, &head); err != nil {
		return core.Event{}, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}

	if head.Version != core.SchemaVersion {
		return core.Event{}, fmt.Errorf("%w %d (want %d)", ErrVersion, head.Version, core.SchemaVersion)
	}

	var e core.Event
	if err := json.Unmarshal(b, &e); err != nil {
		return core.Event{}, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}

	if e.Type == "" {
		return core.Event{}, fmt.Errorf("%w: missing type", ErrCorrupt)
	}

	if e.Time.IsZero() {
		return core.Event{}, fmt.Errorf("%w: missing time", ErrCorrupt)
	}

	if !isObject(e.Payload) {
		return core.Event{}, fmt.Errorf("%w: payload is missing or not a JSON object", ErrCorrupt)
	}

	if e.Seq != wantSeq {
		return core.Event{}, fmt.Errorf("%w: want seq %d, got %d", ErrSequence, wantSeq, e.Seq)
	}

	return e, nil
}

// isObject reports whether b, valid JSON, is a JSON object.
func isObject(b []byte) bool {
	b = bytes.TrimLeft(b, " \t\r\n")

	return len(b) > 0 && b[0] == '{'
}
