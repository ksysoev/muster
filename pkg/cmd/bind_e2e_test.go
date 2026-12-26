package cmd

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// checkoutOf returns the checkout that the run of o/repo recorded.
func (w *world) checkoutOf(t *testing.T) string {
	t.Helper()

	events, err := store.Load(filepath.Join(store.RunDir(w.home, "o/repo", ""), store.LogFile))
	require.NoError(t, err)

	state, err := replay(events)
	require.NoError(t, err)

	return state.Run.Config.Checkout
}

// logBytes returns the event log of the run of o/repo.
func (w *world) logBytes(t *testing.T) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(store.RunDir(w.home, "o/repo", ""), store.LogFile))
	require.NoError(t, err)

	return data
}

func (w *world) failedWorkers(t *testing.T) {
	t.Helper()

	w.write(t, "status: failed no network", w.bin, "result-7")
	w.write(t, "status: failed no network", w.bin, "result-8")
}

// A run belongs to the checkout it was started in: another clone is refused before anything is written, a linked
// worktree of the same clone is not, and status works from anywhere.
func TestRun_BoundToCheckout(t *testing.T) {
	w := newWorld(t)
	w.failedWorkers(t)

	git(t, w.repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "x")

	require.NoError(t, w.muster(t.Context(), io.Discard))
	assert.True(t, samePath(w.repo, w.checkoutOf(t)), w.checkoutOf(t))

	before := w.logBytes(t)

	t.Run("another clone", func(t *testing.T) {
		originRepo(t, "git@github.com:o/repo.git")

		err := w.muster(t.Context(), io.Discard)

		require.ErrorContains(t, err, "belongs to the checkout "+w.checkoutOf(t))
		assert.Equal(t, before, w.logBytes(t), "the log is unchanged")

		_, err = answerCmd(t.Context(), "", "7", "text")

		require.ErrorContains(t, err, "belongs to the checkout "+w.checkoutOf(t))
		assert.Equal(t, before, w.logBytes(t))

		out, err := statusCmd(t)

		require.NoError(t, err)
		assert.Contains(t, out, "checkout: "+w.checkoutOf(t))
		assert.Contains(t, out, "repo: o/repo")
	})

	t.Run("another clone while the log is locked", func(t *testing.T) {
		originRepo(t, "git@github.com:o/repo.git")

		log, err := store.Open(store.RunDir(w.home, "o/repo", ""), systemClock{})
		require.NoError(t, err)

		defer func() { require.NoError(t, log.Close()) }()

		err = w.muster(t.Context(), io.Discard)

		require.ErrorContains(t, err, "belongs to the checkout "+w.checkoutOf(t))
	})

	t.Run("linked worktree", func(t *testing.T) {
		linked := filepath.Join(t.TempDir(), "linked")
		git(t, w.repo, "worktree", "add", "--quiet", linked)
		t.Chdir(linked)

		require.NoError(t, w.muster(t.Context(), io.Discard))
		assert.True(t, samePath(w.repo, w.checkoutOf(t)))
	})
}

// A checkout that is gone hands the run to the current one, which is then the one that counts.
func TestRun_BoundCheckoutGone(t *testing.T) {
	w := newWorld(t)
	w.failedWorkers(t)

	require.NoError(t, w.muster(t.Context(), io.Discard))

	first := w.checkoutOf(t)

	originRepo(t, "git@github.com:o/repo.git")

	second, err := os.Getwd()
	require.NoError(t, err)

	require.NoError(t, os.RemoveAll(first))

	var out output

	require.NoError(t, w.muster(t.Context(), &out))
	assert.Contains(t, out.String(), "The run moved from "+first)
	assert.True(t, samePath(second, w.checkoutOf(t)))

	// The old directory comes back as a clone: the run is no longer its.
	require.NoError(t, os.MkdirAll(first, 0o750))
	git(t, first, "init", "--quiet")
	git(t, first, "remote", "add", "origin", "git@github.com:o/repo.git")
	t.Chdir(first)

	err = w.muster(t.Context(), io.Discard)

	require.ErrorContains(t, err, "belongs to the checkout "+w.checkoutOf(t))
}

// A bound checkout that is a clone of another repository now is gone as far as the run is concerned.
func TestRun_BoundCheckoutOtherRepository(t *testing.T) {
	w := newWorld(t)
	w.failedWorkers(t)

	require.NoError(t, w.muster(t.Context(), io.Discard))

	first := w.checkoutOf(t)
	git(t, first, "remote", "set-url", "origin", "git@github.com:o/other.git")

	originRepo(t, "git@github.com:o/repo.git")

	var out output

	require.NoError(t, w.muster(t.Context(), &out))
	assert.Contains(t, out.String(), "The run moved from "+first)
}

// A log from before the checkout was recorded is adopted by the clone that resumes it.
func TestRun_LogWithoutCheckout(t *testing.T) {
	w := newWorld(t)
	w.failedWorkers(t)
	writeRun(t, w.home, "o/repo", "", core.EventRunStarted)

	assert.Empty(t, w.checkoutOf(t))

	var out output

	require.NoError(t, w.muster(t.Context(), &out))
	assert.NotContains(t, out.String(), "moved")
	assert.True(t, samePath(w.repo, w.checkoutOf(t)))
}

// An answer from a clone whose run is bound to a checkout that is gone is not refused for that reason.
func TestAnswer_BoundCheckoutGone(t *testing.T) {
	w := newWorld(t)
	w.failedWorkers(t)

	require.NoError(t, w.muster(t.Context(), io.Discard))

	first := w.checkoutOf(t)

	originRepo(t, "git@github.com:o/repo.git")
	require.NoError(t, os.RemoveAll(first))

	_, err := answerCmd(t.Context(), "", "7", "text")

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "belongs to the checkout")
}

// A run whose workers follow a file of the checkout goes on with that file of the checkout it moved to.
func TestRun_BoundCheckoutGoneWithSkillFile(t *testing.T) {
	w := newWorld(t)
	w.failedWorkers(t)
	w.write(t, "x", w.repo, "prompts", "x.md")

	require.NoError(t, w.muster(t.Context(), io.Discard, "--implement-skill", "prompts/x.md"))

	first := w.checkoutOf(t)
	require.NoError(t, os.RemoveAll(first))

	originRepo(t, "git@github.com:o/repo.git")

	second, err := os.Getwd()
	require.NoError(t, err)
	w.write(t, "x", second, "prompts", "x.md")

	var out output

	require.NoError(t, w.muster(t.Context(), &out))
	assert.Contains(t, out.String(), "The run moved from "+first)
	assert.NotContains(t, out.String(), "implement_skill changes")
	assert.Equal(t, []string{
		filepath.Join(first, "prompts", "x.md"), filepath.Join(w.checkoutOf(t), "prompts", "x.md"),
	}, w.recordedSkills(t))
}
