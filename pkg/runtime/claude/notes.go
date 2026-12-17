package claude

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// resultFile is the file in a worker's notes that says how it ended. A worker writes it as its very last step.
const resultFile = "result.md"

// skillNotes is the directory of the implement-issue skill's notes, with one directory per issue in it.
const skillNotes = "implement-issue"

// notesDir returns the directory of the notes of session id about issue, or "" when there are none yet. since is when the
// worker was asked for. It is the first
// of these that has files: the two places in the session's job directory a worker may write to, and the place in the
// git directory where KeepNotes puts them. The last one is looked at only once the job directory is gone, because until
// then what is there is from an earlier worker for the issue, and only when a file in it is not older than the worker,
// which would also make it an earlier worker's. Nothing else may build the path of a worker's notes.
func (r *Runtime) notesDir(issue int, id string, since time.Time) (string, error) {
	dirs, err := r.jobNotes(issue, id)
	if err != nil {
		return "", err
	}

	if len(dirs) > 0 {
		return dirs[0], nil
	}

	_, err = os.Lstat(r.jobDir(id))
	if err == nil {
		return "", nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("failed to look for the job directory of session %s: %w", id, err)
	}

	kept := r.keptNotes(issue)

	ok, err := hasFiles(kept, since.Add(-startSlack))
	if err != nil {
		return "", fmt.Errorf("failed to read the kept notes of issue #%d: %w", issue, err)
	}

	if !ok {
		return "", nil
	}

	return kept, nil
}

// jobNotes returns the places in the job directory of session id that have files, in the order notesDir prefers them.
func (r *Runtime) jobNotes(issue int, id string) ([]string, error) {
	tmp := filepath.Join(r.jobDir(id), "tmp")

	var dirs []string

	for _, dir := range []string{filepath.Join(tmp, skillNotes, strconv.Itoa(issue)), filepath.Join(tmp, "notes")} {
		ok, err := hasFiles(dir, time.Time{})
		if err != nil {
			return nil, fmt.Errorf("failed to read the notes of session %s: %w", id, err)
		}

		if ok {
			dirs = append(dirs, dir)
		}
	}

	return dirs, nil
}

// jobDir returns the directory Claude Code keeps for session id until the session is removed.
func (r *Runtime) jobDir(id string) string {
	return filepath.Join(r.configDir, "jobs", id)
}

// keptNotes returns the directory in the git directory that the notes about issue are kept in.
func (r *Runtime) keptNotes(issue int) string {
	return filepath.Join(r.gitDir, skillNotes, strconv.Itoa(issue))
}

// hasFiles reports whether dir has a file at any depth that was not written before since. A missing dir has none.
func hasFiles(dir string, since time.Time) (bool, error) {
	found := false

	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !d.Type().IsRegular() {
			return nil
		}

		info, err := d.Info()
		if err != nil || info.ModTime().Before(since) {
			return err
		}

		found = true

		return fs.SkipAll
	})
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	return found, err
}

// result returns the result that w reported, or nil when there is none yet. A result in the kept notes
// that was written before w was asked for is that of an earlier worker for the issue, whatever else is there, and one
// written before w was sent back to fix its pull request is the one that the fix is for.
func (r *Runtime) result(w *core.Worker) (*core.WorkerFinished, error) {
	dir, err := r.notesDir(w.Issue, w.ID, w.RequestedAt)
	if err != nil || dir == "" {
		return nil, err
	}

	path := filepath.Join(dir, resultFile)

	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to read the result of session %s: %w", w.ID, err)
	}

	if dir == r.keptNotes(w.Issue) && info.ModTime().Before(w.RequestedAt.Add(-startSlack)) {
		return nil, nil
	}

	if !w.Fix.StartedAt.IsZero() && info.ModTime().Before(w.Fix.StartedAt.Add(-startSlack)) {
		return nil, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read the result of session %s: %w", w.ID, err)
	}

	f, ok := parseResult(string(data))
	if !ok {
		return nil, nil
	}

	f.Issue, f.ID = w.Issue, w.ID

	return &f, nil
}
