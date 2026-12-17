package store

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
)

// LockedError is returned by Open when another process holds the run's lock.
type LockedError struct {
	// Path is the lock file.
	Path string
	// PID is the process ID of the owner as written in the lock file, or 0 if it could not be read.
	PID int
}

// newLockedError returns a *LockedError for the lock file at path held by the process pid (0 if unknown).
func newLockedError(path string, pid int) *LockedError {
	return &LockedError{Path: path, PID: pid}
}

// Error returns the message, naming the owner process and the lock file.
func (e *LockedError) Error() string {
	owner := "unknown"
	if e.PID > 0 {
		owner = strconv.Itoa(e.PID)
	}

	return fmt.Sprintf("run is in use by another muster process (pid %s, lock %s)", owner, e.Path)
}

// readPID returns the process ID written in the lock file f, or 0 if there is none.
func readPID(f *os.File) int {
	b := make([]byte, 32)

	n, _ := f.ReadAt(b, 0)

	pid, err := strconv.Atoi(string(bytes.TrimSpace(b[:n])))
	if err != nil {
		return 0
	}

	return pid
}

// writePID replaces the content of the lock file f with the process ID of this process. It overwrites the old
// content and then cuts what is left of it, so a process reading the file never finds it empty.
func writePID(f *os.File) error {
	pid := []byte(strconv.Itoa(os.Getpid()) + "\n")

	if _, err := f.WriteAt(pid, 0); err != nil {
		return fmt.Errorf("failed to write lock file: %w", err)
	}

	if err := f.Truncate(int64(len(pid))); err != nil {
		return fmt.Errorf("failed to write lock file: %w", err)
	}

	if err := f.Sync(); err != nil {
		return fmt.Errorf("failed to sync lock file: %w", err)
	}

	return nil
}
