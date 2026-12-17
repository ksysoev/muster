//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package store

import "syscall"

// getLockCmd is the fcntl command that looks for a lock taken by tryLock without taking one. On these systems it
// sees flock locks too.
const getLockCmd = syscall.F_GETLK

// tryLock takes an exclusive flock on the file fd without waiting. It fails with EWOULDBLOCK when another open file
// holds it.
func tryLock(fd uintptr) error {
	return syscall.Flock(int(fd), syscall.LOCK_EX|syscall.LOCK_NB)
}
