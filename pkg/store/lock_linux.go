package store

import (
	"errors"
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// getLockCmd is the fcntl command that looks for a lock taken by tryLock without taking one.
const getLockCmd = unix.F_OFD_GETLK

// tryLock takes an exclusive lock on the whole file fd without waiting. It fails with EWOULDBLOCK when another open
// file holds it.
//
// The flock keeps other writers out, those of muster versions that take nothing else included. On Linux fcntl cannot
// see a flock, so an open file description lock, which belongs to the open file just the same, is taken on top for
// InUse to find. A kernel without such locks answers EINVAL; the flock is enough to write then, and InUse gets the same
// error, so it never takes the run for unused.
func tryLock(fd uintptr) error {
	if err := syscall.Flock(int(fd), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("failed to take the flock: %w", err)
	}

	err := syscall.FcntlFlock(fd, unix.F_OFD_SETLK, &syscall.Flock_t{Type: syscall.F_WRLCK})
	if errors.Is(err, syscall.EINVAL) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("failed to take the open file description lock: %w", err)
	}

	return nil
}
