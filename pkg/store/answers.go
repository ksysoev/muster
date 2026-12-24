package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// AnswersDir is the directory in a run directory with the answers that wait to be taken by the run.
const AnswersDir = "answers"

// requestSuffix is the end of the file name of a request. A file that is still being written has another one.
const requestSuffix = ".json"

var _ core.AnswerBox = (*AnswerBox)(nil)

// AnswerBox passes answers from "muster answer" to the process that has the run's log open for writing, as only that
// process may record events. Each request is a file, and whoever claims it owns the request, so that one is either
// taken or withdrawn and never both.
type AnswerBox struct {
	dir string
}

// NewAnswerBox returns the AnswerBox of the run directory runDir. It creates nothing.
func NewAnswerBox(runDir string) *AnswerBox {
	return &AnswerBox{dir: filepath.Join(runDir, AnswersDir)}
}

// NewRequestID returns an ID for a request made at now. IDs are unique and sort by time.
func NewRequestID(now time.Time) string {
	random := make([]byte, 8)
	_, _ = rand.Read(random) // it never returns an error

	return fmt.Sprintf("%020d-%s", now.UnixNano(), hex.EncodeToString(random))
}

// Put leaves r, whose ID must come from NewRequestID, for the run to take.
func (b *AnswerBox) Put(r core.AnswerRequest) error {
	data, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("failed to encode the answer: %w", err)
	}

	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return fmt.Errorf("failed to hand over the answer: %w", err)
	}

	path := b.path(r.ID)
	temp := path + ".tmp"

	err = os.WriteFile(temp, data, 0o600)
	if err == nil {
		err = os.Rename(temp, path)
	}

	if err != nil {
		_ = os.Remove(temp)

		return fmt.Errorf("failed to hand over the answer: %w", err)
	}

	return nil
}

// Withdraw takes back the request with id. It returns false when the run has taken it already.
func (b *AnswerBox) Withdraw(id string) (bool, error) {
	_, mine, err := b.claim(id)

	return mine, err
}

// claim removes the request with id and returns what its file holds. It returns false when there is none or when
// another process claims it at the same moment.
//
// Removing the file is not enough to tell who was first: on macOS two processes that remove a file at the same time can
// both succeed. Creating a file that must not exist yet works for one of them only. One that a crash leaves behind
// makes the request nobody's, so that it is never sent by surprise.
func (b *AnswerBox) claim(id string) (data []byte, mine bool, err error) {
	path := filepath.Join(b.dir, id+".claim")

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}

	if err != nil {
		return nil, false, fmt.Errorf("failed to claim an answer: %w", err)
	}

	defer func() { _ = os.Remove(path) }()

	_ = f.Close()

	// Whoever had the claim before has removed the request.
	data, err = os.ReadFile(b.path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}

	if err == nil {
		err = os.Remove(b.path(id))
	}

	if err != nil {
		return nil, false, fmt.Errorf("failed to claim an answer: %w", err)
	}

	return data, true, nil
}

// Take returns the requests that wait, oldest first, and removes them. A file that is no request is removed with a
// warning. When some cannot be taken, the others are returned next to the error.
func (b *AnswerBox) Take(ctx context.Context) ([]core.AnswerRequest, error) {
	// Sorted by name, and with that by time.
	entries, err := os.ReadDir(b.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to look for answers: %w", err)
	}

	var (
		requests []core.AnswerRequest
		failed   error
	)

	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), requestSuffix)
		if !ok || ctx.Err() != nil {
			continue
		}

		r, ok, err := b.take(id)
		if err != nil {
			failed = cmp.Or(failed, err)
		}

		if ok {
			requests = append(requests, r)
		}
	}

	return requests, failed //nolint:wrapcheck // cmp.Or picked one of the errors of take, which have context
}

// take returns the request with id and removes it. It returns false when the request was withdrawn or is none.
func (b *AnswerBox) take(id string) (core.AnswerRequest, bool, error) {
	data, mine, err := b.claim(id)
	if err != nil || !mine {
		return core.AnswerRequest{}, false, err
	}

	var r core.AnswerRequest
	if err := json.Unmarshal(data, &r); err != nil || r.ID != id {
		slog.Warn("Dropped a file that is no answer", slog.String("file", b.path(id)), slog.Any("error", err))

		return core.AnswerRequest{}, false, nil
	}

	return r, true, nil
}

// path returns the file of the request with id.
func (b *AnswerBox) path(id string) string { return filepath.Join(b.dir, id+requestSuffix) }
