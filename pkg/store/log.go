// Package store keeps a run's events in an append-only JSONL file, one event per line, guarded by a file lock so
// that only one process writes it.
//
// A run lives in its own directory (see RunDir) holding the log (LogFile) and the lock (LockFile). Open takes the
// lock and returns a Log for writing; Load reads a log without the lock, for status and tests. Memory is an event
// log that lives only in memory, for commands such as plan that record observations without a run.
package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/ksysoev/muster/pkg/core"
)

// ErrClosed is returned by a Log that has been closed.
var ErrClosed = errors.New("event log is closed")

// ErrBroken is wrapped by the error every Append returns once a failed write could not be undone. The file may end
// in a partial line then, so writing more would make the log unloadable; reopening the log repairs it.
var ErrBroken = errors.New("event log is broken")

var _ core.Store = (*Log)(nil)

// Log is the event log of one run, open for writing. It holds the run's lock until Close.
// It implements core.Store and is safe for use by several goroutines.
type Log struct {
	clock core.Clock
	// broken is set when a failed write could not be undone; Append returns it from then on.
	broken error
	file   *os.File
	lock   *os.File
	path   string
	events []core.Event
	size   int64
	mu     sync.Mutex
}

// Open takes the lock of the run directory dir, creating the directory if needed, and opens its event log for
// appending, creating the log if needed. Event times are read from clock.
//
// It fails at once with a *LockedError if another process holds the lock. It loads the existing events like Load
// does; an incomplete last line, one that is not valid JSON, is cut off the file with a warning, and a last line
// that lacks only its newline gets one, so the next event starts on a line of its own and continues the sequence.
func Open(dir string, clock core.Clock) (*Log, error) {
	if err := createDir(dir); err != nil {
		return nil, err
	}

	lock, err := acquireLock(filepath.Join(dir, LockFile))
	if err != nil {
		return nil, err
	}

	l, err := openLog(dir, clock, lock)
	if err != nil {
		_ = lock.Close()

		return nil, err
	}

	return l, nil
}

// createDir creates dir and any missing parents, then syncs the parent of every directory it created, so that the
// new entries survive a crash.
func createDir(dir string) error {
	missing := missingDirs(dir)

	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // G703: dir is the run directory muster chose (RunDir), not untrusted input
		return fmt.Errorf("failed to create run directory: %w", err)
	}

	for _, d := range missing {
		if err := syncDir(filepath.Dir(d)); err != nil {
			return err
		}
	}

	return nil
}

// missingDirs returns dir and those of its parents that do not exist, from dir upwards.
func missingDirs(dir string) []string {
	var missing []string

	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		//nolint:gosec // G703: d is the run directory muster chose (RunDir) or a parent of it
		if _, err := os.Lstat(d); !errors.Is(err, fs.ErrNotExist) {
			return missing
		}

		missing = append(missing, d)

		if filepath.Dir(d) == d {
			return missing
		}
	}
}

// openLog opens and repairs the log in dir once the lock is held.
func openLog(dir string, clock core.Clock, lock *os.File) (*Log, error) {
	path := filepath.Join(dir, LogFile)

	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600) //nolint:gosec // path is inside the run directory
	if err != nil {
		return nil, fmt.Errorf("failed to open event log: %w", err)
	}

	l := &Log{clock: clock, file: f, lock: lock, path: path}

	if err := l.load(dir); err != nil {
		_ = f.Close()

		return nil, err
	}

	return l, nil
}

// load reads the existing events and repairs the end of the file. When the log is empty, as it is when Open has
// just created it, the directory is synced so that the new entry survives a crash.
func (l *Log) load(dir string) error {
	p, err := parse(l.file, l.path)
	if err != nil {
		return err
	}

	if p.end == 0 {
		if err := syncDir(dir); err != nil {
			return err
		}
	}

	l.events = p.events
	l.size = p.end

	if p.dropped {
		slog.Warn("Cutting incomplete last line off event log",
			slog.String("file", l.path), slog.Int("line", p.droppedLine), slog.Int("bytes", p.droppedBytes))

		if err := l.file.Truncate(p.end); err != nil {
			return fmt.Errorf("failed to cut truncated line off event log: %w", err)
		}
	}

	if p.missingNewline {
		if _, err := l.file.WriteString("\n"); err != nil {
			return fmt.Errorf("failed to end last line of event log: %w", err)
		}

		l.size++
	}

	if p.dropped || p.missingNewline {
		if err := l.file.Sync(); err != nil {
			return fmt.Errorf("failed to sync event log: %w", err)
		}
	}

	return nil
}

// Append records an event of type typ with payload, stamped with the next sequence number, SchemaVersion and the
// clock's time in UTC. An empty payload is stored as {}; any other payload must be a JSON object and is stored
// compacted. It writes the event as one line and syncs the file to disk before returning.
// On error the file is cut back to its previous length and the sequence number is not used. If that cut fails too,
// the Log is broken: this and every later Append return an error wrapping ErrBroken.
func (l *Log) Append(ctx context.Context, typ core.EventType, payload json.RawMessage) (core.Event, error) {
	if err := ctx.Err(); err != nil {
		return core.Event{}, fmt.Errorf("failed to append event: %w", err)
	}

	if typ == "" {
		return core.Event{}, errors.New("failed to append event: empty type")
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file == nil {
		return core.Event{}, ErrClosed
	}

	if l.broken != nil {
		return core.Event{}, fmt.Errorf("failed to append event: %w", l.broken)
	}

	if len(payload) == 0 {
		payload = json.RawMessage("{}")
	}

	// The payload is compacted so that the event stays on one line and equals what Load returns.
	var compact bytes.Buffer
	if err := json.Compact(&compact, payload); err != nil {
		return core.Event{}, fmt.Errorf("failed to append event: invalid payload: %w", err)
	}

	if !isObject(compact.Bytes()) {
		return core.Event{}, errors.New("failed to append event: invalid payload: not a JSON object")
	}

	e := core.Event{
		Version: core.SchemaVersion,
		Seq:     uint64(len(l.events)) + 1,
		Time:    l.clock.Now().UTC(),
		Type:    typ,
		Payload: compact.Bytes(),
	}

	// The encoder ends the line with a newline. HTML escaping is off so the payload is written as given.
	var line bytes.Buffer

	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(e); err != nil {
		return core.Event{}, fmt.Errorf("failed to encode event: %w", err)
	}

	if err := l.write(line.Bytes()); err != nil {
		return core.Event{}, err
	}

	l.events = append(l.events, e)
	l.size += int64(line.Len())
	e.Payload = slices.Clone(e.Payload)

	return e, nil
}

// write appends line to the file and syncs it. On error it cuts the file back to its previous size; if that fails
// too, it marks the Log broken.
func (l *Log) write(line []byte) error {
	_, err := l.file.Write(line)
	if err == nil {
		err = l.file.Sync()
	}

	if err != nil {
		if terr := l.file.Truncate(l.size); terr != nil {
			l.broken = fmt.Errorf("%w: failed to undo a failed write: %w", ErrBroken, terr)

			return fmt.Errorf("failed to write event: %w (%w)", err, l.broken)
		}

		return fmt.Errorf("failed to write event: %w", err)
	}

	return nil
}

// ReadFrom returns, in order, a copy of every event with a sequence number of at least seq.
func (l *Log) ReadFrom(ctx context.Context, seq uint64) ([]core.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("failed to read events: %w", err)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file == nil {
		return nil, ErrClosed
	}

	var events []core.Event

	for _, e := range l.events {
		if e.Seq >= seq {
			e.Payload = slices.Clone(e.Payload)
			events = append(events, e)
		}
	}

	return events, nil
}

// Close closes the log and releases the lock. The lock file stays in place. Closing twice is a no-op.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file == nil {
		return nil
	}

	err := l.file.Close()
	lerr := l.lock.Close()
	l.file, l.lock = nil, nil

	if err = errors.Join(err, lerr); err != nil {
		return fmt.Errorf("failed to close event log: %w", err)
	}

	return nil
}

// syncDir syncs the directory dir, making a newly created entry in it durable.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // dir is the run directory or one of its parents
	if err != nil {
		return fmt.Errorf("failed to open directory %s: %w", dir, err)
	}

	err = d.Sync()
	cerr := d.Close()

	if err = errors.Join(err, cerr); err != nil {
		return fmt.Errorf("failed to sync directory %s: %w", dir, err)
	}

	return nil
}
