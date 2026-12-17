//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package store

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// acquireLock opens the lock file at path, creating it if needed, and takes an exclusive flock on it without
// waiting. On success it writes this process's ID into the file and returns it open; closing it releases the lock.
// If another open file holds the lock it returns a *LockedError naming the owner's PID.
//
// flock locks belong to the open file, so a second Open in the same process conflicts too, and the kernel releases
// the lock when the process dies.
func acquireLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // path is inside the run directory
	if err != nil {
		return nil, fmt.Errorf("failed to open lock file: %w", err)
	}

	if err := flock(f); err != nil {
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

// flock takes an exclusive, non-blocking flock on f.
func flock(f *os.File) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return fmt.Errorf("failed to access lock file: %w", err)
	}

	var lockErr error

	err = conn.Control(func(fd uintptr) {
		lockErr = syscall.Flock(int(fd), syscall.LOCK_EX|syscall.LOCK_NB)
	})
	if err != nil {
		return fmt.Errorf("failed to access lock file: %w", err)
	}

	return lockErr
}
