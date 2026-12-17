//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package store

import (
	"errors"
	"os"
)

// errLockUnsupported is returned on systems where muster cannot lock a run.
var errLockUnsupported = errors.New("locking the event log is not supported on this platform")

// acquireLock is not supported on this platform.
func acquireLock(_ string) (*os.File, error) {
	return nil, errLockUnsupported
}

// InUse is not supported on this platform: it always returns an error.
func InUse(_ string) (bool, error) {
	return false, errLockUnsupported
}
