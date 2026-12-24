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
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// resultFile is the file in a worker's notes that says how it ended. A worker writes it as its very last step.
const resultFile = workfiles.ResultFile

// skillNotes is the directory of the implement-issue skill's notes, with one directory per issue in it.
const skillNotes = workfiles.SkillNotes

// notesDir returns the directory of the notes of w, or "" when there are none yet: the first of the two places in the
// session's job directory that has files, or else what workfiles.NotesDir makes of the kept notes. Nothing else may
// build the path of a worker's notes.
func (r *Runtime) notesDir(w *core.Worker) (string, error) {
	job, err := r.notesJob(w.Issue, w.ID)
	if err != nil {
		return "", err
	}

	return workfiles.NotesDir(r.gitDir, w, job)
}

// notesJob says where the notes of session id about issue are: the first of the two places in the session's job
// directory a worker may write to that has files. The job directory is looked at only when neither has.
func (r *Runtime) notesJob(issue int, id string) (workfiles.Job, error) {
	dirs, err := r.jobNotes(issue, id)
	if err != nil {
		return workfiles.Job{}, err
	}

	if len(dirs) > 0 {
		return workfiles.Job{Notes: dirs[0]}, nil
	}

	_, err = os.Lstat(r.jobDir(id))
	if err == nil {
		return workfiles.Job{}, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return workfiles.Job{}, fmt.Errorf("failed to look for the job directory of session %s: %w", id, err)
	}

	return workfiles.Job{Gone: true}, nil
}

// jobNotes returns the places in the job directory of session id that have files, in the order notesJob prefers them.
func (r *Runtime) jobNotes(issue int, id string) ([]string, error) {
	var dirs []string

	for _, dir := range []string{r.JobNotes(id, issue), filepath.Join(r.jobTmp(id), "notes")} {
		ok, err := workfiles.HasFiles(dir, time.Time{})
		if err != nil {
			return nil, fmt.Errorf("failed to read the notes of session %s: %w", id, err)
		}

		if ok {
			dirs = append(dirs, dir)
		}
	}

	return dirs, nil
}

// JobNotes returns where the implement-issue skill of session id keeps its notes about issue while the session's job
// directory exists. It reads nothing from disk: the directory may not exist.
func (r *Runtime) JobNotes(id string, issue int) string {
	return filepath.Join(r.jobTmp(id), skillNotes, strconv.Itoa(issue))
}

// jobTmp returns the directory in the job directory of session id that a worker may write to.
func (r *Runtime) jobTmp(id string) string {
	return filepath.Join(r.jobDir(id), "tmp")
}

// jobDir returns the directory Claude Code keeps for session id until the session is removed.
func (r *Runtime) jobDir(id string) string {
	return filepath.Join(r.configDir, "jobs", id)
}

// keptNotes returns the directory in the git directory that the notes about issue are kept in.
//
//nolint:unparam // only the tests ask for it since workfiles keeps the notes, and they have one issue
func (r *Runtime) keptNotes(issue int) string {
	return workfiles.KeptNotes(r.gitDir, issue)
}

// result returns the result that w reported, and false when there is none yet. Which result counts is for
// workfiles.Result to say.
func (r *Runtime) result(w *core.Worker) (result core.WorkerFinished, found bool, err error) {
	job, err := r.notesJob(w.Issue, w.ID)
	if err != nil {
		return core.WorkerFinished{}, false, err
	}

	return workfiles.Result(r.gitDir, w, job)
}
