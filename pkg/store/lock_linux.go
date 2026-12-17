package store

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// getLockCmd is the fcntl command that looks for a lock taken by tryLock without taking one.
const getLockCmd = unix.F_OFD_GETLK

// tryLock takes an exclusive lock on the whole file fd without waiting. It fails with EWOULDBLOCK when another open
// file holds it.
//
// It is an open file description lock and not a flock, because on Linux fcntl cannot see a flock: the only way to
// find one is to try to take it.
func tryLock(fd uintptr) error {
	return syscall.FcntlFlock(fd, unix.F_OFD_SETLK, &syscall.Flock_t{Type: syscall.F_WRLCK})
}
