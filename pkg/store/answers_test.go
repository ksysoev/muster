package store

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestAnswerBox(t *testing.T) {
	run := t.TempDir()
	b := NewAnswerBox(run)

	got, err := b.Take(t.Context())
	require.NoError(t, err)
	assert.Empty(t, got, "no directory yet")

	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	second := core.AnswerRequest{ID: NewRequestID(now.Add(time.Second)), Issue: 8, Text: "B"}
	first := core.AnswerRequest{ID: NewRequestID(now), Issue: 7, Item: 3, Text: "A\nand \"more\""}
	withdrawn := core.AnswerRequest{ID: NewRequestID(now), Issue: 9}

	for _, r := range []core.AnswerRequest{second, first, withdrawn} {
		require.NoError(t, b.Put(r))
	}

	// None of these is a request.
	for name, data := range map[string]string{"bad.json": "{", "other.json": `{"id":"x"}`, "half.json.tmp": `{"id":"half"}`} {
		require.NoError(t, os.WriteFile(filepath.Join(run, AnswersDir, name), []byte(data), 0o600))
	}

	mine, err := b.Withdraw(withdrawn.ID)
	require.NoError(t, err)
	assert.True(t, mine)

	got, err = b.Take(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []core.AnswerRequest{first, second}, got, "oldest first")

	got, err = b.Take(t.Context())
	require.NoError(t, err)
	assert.Empty(t, got, "each is taken once")

	mine, err = b.Withdraw(first.ID)
	require.NoError(t, err)
	assert.False(t, mine, "taken already")

	info, err := os.Stat(filepath.Join(run, AnswersDir))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestAnswerBox_Canceled(t *testing.T) {
	b := NewAnswerBox(t.TempDir())
	require.NoError(t, b.Put(core.AnswerRequest{ID: "r1"}))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	got, err := b.Take(ctx)
	require.NoError(t, err)
	assert.Empty(t, got)

	mine, err := b.Withdraw("r1")
	require.NoError(t, err)
	assert.True(t, mine, "it is still there")
}

func TestAnswerBox_Errors(t *testing.T) {
	run := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(run, AnswersDir), nil, 0o600))

	b := NewAnswerBox(run)
	require.Error(t, b.Put(core.AnswerRequest{ID: "r1"}))

	_, err := b.Take(t.Context())
	require.Error(t, err)
}

// A request is either taken or withdrawn, whoever comes first.
func TestAnswerBox_TakenOrWithdrawn(t *testing.T) {
	b := NewAnswerBox(t.TempDir())

	for range 200 {
		r := core.AnswerRequest{ID: NewRequestID(time.Now()), Issue: 7}
		require.NoError(t, b.Put(r))

		var (
			wg    sync.WaitGroup
			taken []core.AnswerRequest
			mine  bool
		)

		wg.Go(func() { taken, _ = b.Take(t.Context()) })
		wg.Go(func() { mine, _ = b.Withdraw(r.ID) })
		wg.Wait()

		assert.NotEqual(t, mine, slices.Contains(taken, r))
	}
}
