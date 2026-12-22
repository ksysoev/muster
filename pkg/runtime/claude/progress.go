package claude

import (
	"io/fs"
	"path/filepath"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// addProgress sets where w is in its work and when it last did something on o, the observation of w, as far as its
// notes and its transcript tell. What cannot be read is left out: it says nothing about the worker.
func (r *Runtime) addProgress(o *core.WorkerObserved, w *core.Worker, agents []agent) {
	if o.State == core.WorkerEnded {
		return
	}

	var sessionID string

	for i := range agents {
		if agents[i].ID == w.ID {
			sessionID = agents[i].SessionID
		}
	}

	// A notes directory that cannot be read is as good as none.
	dir, _ := r.notesDir(w.Issue, w.ID, w.RequestedAt)

	o.Step = workfiles.Step(dir)
	o.ActiveAt = r.activity(sessionID, dir)
}

// activity returns the time of the newest file among the transcript of the session sessionID, those of its subagents
// and the notes in dir, or the zero time when there is none.
func (r *Runtime) activity(sessionID, dir string) time.Time {
	var roots []string

	if sessionID != "" {
		for _, pattern := range []string{sessionID + ".jsonl", sessionID} {
			found, _ := filepath.Glob(filepath.Join(r.configDir, "projects", "*", pattern))
			roots = append(roots, found...)
		}
	}

	if dir != "" {
		roots = append(roots, dir)
	}

	var newest time.Time

	for _, root := range roots {
		_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil //nolint:nilerr // what cannot be read says nothing
			}

			if info, err := d.Info(); err == nil && info.ModTime().After(newest) {
				newest = info.ModTime()
			}

			return nil
		})
	}

	return newest
}
