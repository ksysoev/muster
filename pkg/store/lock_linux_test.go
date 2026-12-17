package store

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOpen_LockedByFlock checks that a writer holding only a flock, as earlier versions of muster do, keeps Open out.
func TestOpen_LockedByFlock(t *testing.T) {
	dir := t.TempDir()

	f, err := os.Create(filepath.Join(dir, LockFile))
	require.NoError(t, err)

	t.Cleanup(func() { _ = f.Close() })

	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))

	_, err = Open(dir, newFakeClock())

	var locked *LockedError

	assert.ErrorAs(t, err, &locked)
}
