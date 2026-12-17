//go:build !unix

package store

import (
	"errors"
	"os"
)

// acquireLock is not supported on this platform: muster's file lock uses flock.
func acquireLock(_ string) (*os.File, error) {
	return nil, errors.New("locking the event log is not supported on this platform")
}
