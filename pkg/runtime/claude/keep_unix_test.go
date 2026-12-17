//go:build unix

package claude

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// What cannot be copied is not left out in silence.
func TestRuntime_KeepNotes_NotAFile(t *testing.T) {
	r, runner := newTestRuntime(t)
	lists(r, runner, doneList)

	notes := filepath.Join(r.jobDir("aaaa0001"), "tmp", "notes")

	writeFile(t, "log", notes, "log.md")
	require.NoError(t, syscall.Mkfifo(filepath.Join(notes, "pipe"), 0o600))

	_, err := r.KeepNotes(t.Context(), core.KeepNotes{Issue: 7, ID: "aaaa0001"})

	require.ErrorContains(t, err, "pipe is not a file, directory or symbolic link")
	assert.NoDirExists(t, r.keptNotes(7))
}
