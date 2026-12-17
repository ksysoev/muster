//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// acquireLock opens the lock file at path, creating it if needed, and takes an exclusive lock on it without
// waiting. On success it writes this process's ID into the file and returns it open; closing it releases the lock.
// If another open file holds the lock it returns a *LockedError naming the owner's PID.
//
// The lock belongs to the open file, so a second Open in the same process conflicts too, and the kernel releases
// the lock when the process dies.
func acquireLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // path is inside the run directory
	if err != nil {
		return nil, fmt.Errorf("failed to open lock file: %w", err)
	}

	if err := withFD(f, tryLock); err != nil {
		pid := readPID(f)
		_ = f.Close()

		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, newLockedError(path, pid)
		}

		return nil, fmt.Errorf("failed to lock %s: %w", path, err)
	}

	if err := writePID(f); err != nil {
		_ = f.Close()

		return nil, err
	}

	return f, nil
}

// InUse reports whether a writer, in this or another process, holds the lock of the run directory dir. A directory
// without a lock file is not in use.
//
// It asks the kernel who holds the lock and never takes the lock itself, so it cannot make an Open fail. The answer
// may be out of date by the time InUse returns.
func InUse(dir string) (bool, error) {
	path := filepath.Join(dir, LockFile)

	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("failed to open lock file: %w", err)
	}

	defer func() { _ = f.Close() }()

	// The query names the lock a writer would want; the kernel answers with a lock in its way, or with F_UNLCK.
	query := syscall.Flock_t{Type: syscall.F_WRLCK}

	err = withFD(f, func(fd uintptr) error { return syscall.FcntlFlock(fd, getLockCmd, &query) })
	if err != nil {
		return false, fmt.Errorf("failed to check the lock %s: %w", path, err)
	}

	return query.Type != syscall.F_UNLCK, nil
}

// withFD calls fn with the file descriptor of f and returns its error.
func withFD(f *os.File, fn func(fd uintptr) error) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return fmt.Errorf("failed to access lock file: %w", err)
	}

	var fnErr error

	if err := conn.Control(func(fd uintptr) { fnErr = fn(fd) }); err != nil {
		return fmt.Errorf("failed to access lock file: %w", err)
	}

	return fnErr
}
