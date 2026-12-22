package kiro

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// Files of a job directory.
const (
	// jobFile describes the worker, see job.
	jobFile = "job.json"
	// streamFile is what kiro-cli writes to standard output: one JSON event per line.
	streamFile = "stream.jsonl"
	// stderrFile is what kiro-cli writes to standard error.
	stderrFile = "stderr.log"
)

// job is what muster records about a worker it started, in the jobFile of its job directory.
type job struct {
	// RequestedAt is when the worker was asked for.
	RequestedAt time.Time `json:"requestedAt"`
	// StartedAt is when kiro-cli was started, zero before.
	StartedAt time.Time `json:"startedAt,omitzero"`
	// Worktree is the name of the worker's worktree.
	Worktree string `json:"worktree"`
	// WorktreePath is the absolute path of the worker's worktree.
	WorktreePath string `json:"worktreePath"`
	// SessionID is the id of the Kiro session, empty until it is read from the stream.
	SessionID string `json:"sessionId,omitempty"`
	// TrustFlag is the flag of kiro-cli chat that trusts the worker's tools, see Options.trustFlag, so that a run
	// resumed where the settings are not known trusts what the worker was started with (Options.TrustFromJob). It is
	// empty for a job of an older muster.
	TrustFlag string `json:"trustFlag,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// PID is the process id of kiro-cli, 0 before it was started.
	PID int `json:"pid,omitempty"`
}

// readJob returns the job of the job directory dir. The error wraps fs.ErrNotExist when there is no such job.
func readJob(dir string) (job, error) {
	data, err := os.ReadFile(filepath.Join(dir, jobFile))
	if err != nil {
		return job{}, fmt.Errorf("failed to read the job of %s: %w", dir, err)
	}

	var j job
	if err := json.Unmarshal(data, &j); err != nil {
		return job{}, fmt.Errorf("failed to read the job of %s: %w", dir, err)
	}

	return j, nil
}

// writeJob writes j to the job directory dir through a file next to it, so that the job is never half written.
func writeJob(dir string, j *job) (err error) {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to write the job of %s: %w", dir, err)
	}

	f, err := os.CreateTemp(dir, "."+jobFile+"-")
	if err != nil {
		return fmt.Errorf("failed to write the job of %s: %w", dir, err)
	}

	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()

	if _, err := f.Write(append(data, '\n')); err != nil {
		return errors.Join(fmt.Errorf("failed to write the job of %s: %w", dir, err), f.Close())
	}

	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("failed to write the job of %s: %w", dir, err)
	}

	if err := os.Rename(f.Name(), filepath.Join(dir, jobFile)); err != nil {
		return fmt.Errorf("failed to write the job of %s: %w", dir, err)
	}

	return nil
}

// locate returns the job directory and the job of the worker with the session id, whose worktree is called worktree
// when that is not empty. It returns false when there is none.
func (r *Runtime) locate(id, worktree string) (dir string, j job, found bool, err error) {
	return locateJob(r.jobsRoot(), id, worktree)
}

// locateWorker is locate for the notes and the removal of a worker, which must agree on the job directory: what
// RemoveWorker deletes is what KeepNotes kept the notes of. A job directory of the worktree that does not name the
// worker's session, as when its job.json is missing or lacks the id and the stream does not give one, is the worker's
// all the same, also when its job names another session. The job of a directory without a job.json is empty: kiro-cli
// is still found running by the directory. A job.json that is there and cannot be read is an error, as for locate.
func (r *Runtime) locateWorker(id, worktree string) (dir string, j job, found bool, err error) {
	dir, j, found, err = r.locate(id, worktree)
	if err != nil || found || worktree == "" || workfiles.IsGone(r.jobDir(worktree)) {
		return dir, j, found, err
	}

	dir = r.jobDir(worktree)
	j, _ = readJob(dir)

	return dir, j, true, nil
}

// locateJob is locate for the job directories in root.
func locateJob(root, id, worktree string) (dir string, j job, found bool, err error) {
	if worktree != "" {
		dir := filepath.Join(root, worktree)

		j, err := readJob(dir)
		if err == nil {
			fillSessionID(dir, &j)
		}

		switch {
		case err == nil && (id == "" || j.SessionID == id):
			return dir, j, true, nil
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return "", job{}, false, err
		}
	}

	if id == "" {
		return "", job{}, false, nil
	}

	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return "", job{}, false, nil
	}

	if err != nil {
		return "", job{}, false, fmt.Errorf("failed to list the jobs in %s: %w", root, err)
	}

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}

		dir := filepath.Join(root, e.Name())

		// A job that cannot be read is another worker's problem.
		j, err := readJob(dir)
		if err != nil {
			continue
		}

		fillSessionID(dir, &j)

		if j.SessionID == id {
			return dir, j, true, nil
		}
	}

	return "", job{}, false, nil
}

// fillSessionID sets the session id of the job j of the job directory dir from its stream when the job has none: the
// job may not have been written after the id was read. A stream that cannot be read leaves j as it is.
func fillSessionID(dir string, j *job) {
	if j.SessionID != "" {
		return
	}

	if id, err := readSessionID(filepath.Join(dir, streamFile)); err == nil {
		j.SessionID = id
	}
}
