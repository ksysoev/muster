package claude

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/ksysoev/muster/pkg/core"
)

// resultFile is the file in a worker's notes that says how it ended. A worker writes it as its very last step.
const resultFile = "result.md"

// notesDir returns the directory of the notes of session id about issue: the first of the places a worker may use
// that has files, or "" when there are none yet.
func (r *Runtime) notesDir(issue int, id string) (string, error) {
	tmp := filepath.Join(r.configDir, "jobs", id, "tmp")

	for _, dir := range []string{filepath.Join(tmp, "implement-issue", strconv.Itoa(issue)), filepath.Join(tmp, "notes")} {
		ok, err := hasFiles(dir)
		if err != nil {
			return "", fmt.Errorf("failed to read the notes of session %s: %w", id, err)
		}

		if ok {
			return dir, nil
		}
	}

	return "", nil
}

// hasFiles reports whether dir has a file at any depth. A missing dir has none.
func hasFiles(dir string) (bool, error) {
	found := false

	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.Type().IsRegular() {
			found = true

			return fs.SkipAll
		}

		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	return found, err
}

// result returns the result that session id reported for issue, or nil when there is none yet.
func (r *Runtime) result(issue int, id string) (*core.WorkerFinished, error) {
	dir, err := r.notesDir(issue, id)
	if err != nil || dir == "" {
		return nil, err
	}

	data, err := os.ReadFile(filepath.Join(dir, resultFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to read the result of session %s: %w", id, err)
	}

	f, ok := parseResult(string(data))
	if !ok {
		return nil, nil
	}

	f.Issue, f.ID = issue, id

	return &f, nil
}
