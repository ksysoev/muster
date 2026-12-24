package kiro

import (
	"path/filepath"

	"github.com/ksysoev/muster/pkg/core"
)

var _ core.Hints = Hints{}

// Hints are the commands of Kiro CLI, and of git, that muster tells the user to type, and where muster keeps a Kiro
// worker's worktree. Paths are relative to the main checkout, where the user runs muster, and always use "/".
type Hints struct {
	// dir is the main checkout.
	dir string
	// gitDir is the git directory of the checkout, where the job directories are.
	gitDir string
}

// NewHints returns the Hints of the workers of the main checkout dir, whose git common directory is gitDir.
func NewHints(dir, gitDir string) Hints {
	return Hints{dir: dir, gitDir: gitDir}
}

// Attach returns kiro-cli chat --resume-id with the id of the worker, run in its worktree, since the tools of a resumed
// session work in the current directory. It is the command alone when the worker's job is not found.
func (h Hints) Attach(id string) string {
	resume := kiroCLI + " chat --resume-id " + id

	if j, ok := h.job(id); ok && j.WorktreePath != "" {
		return "cd " + h.rel(j.WorktreePath) + " && " + resume
	}

	return resume
}

// Remove returns the commands that remove what muster removes of the worker: its worktree and its job directory. When
// the worker's job is not found, it names the directory that holds every job.
func (h Hints) Remove(id string) string {
	j, ok := h.job(id)
	if !ok {
		return "git worktree remove " + worktreesDir + "/<name> && rm -r " + h.Jobs() + "/<name>"
	}

	return "git worktree remove " + h.rel(j.WorktreePath) + " && rm -r " + h.rel(filepath.Join(jobsRoot(h.gitDir), j.Worktree))
}

// Sessions returns kiro-cli chat --list-sessions, which lists the sessions.
func (Hints) Sessions() string { return kiroCLI + " chat --list-sessions" }

// InspectSessions returns the command that shows the jobs of the workers, which muster reads.
func (h Hints) InspectSessions() string {
	return "cat " + h.Jobs() + "/*/" + jobFile
}

// Jobs returns the directory that holds the job directories of all workers.
func (h Hints) Jobs() string { return h.rel(jobsRoot(h.gitDir)) }

// Worktree returns where muster keeps the worktree of a Kiro worker named name, relative to the main checkout. It
// returns "" for a name that is not one path element, as a damaged log of a run may give.
func (Hints) Worktree(name string) string {
	if !validName(name) {
		return ""
	}

	return worktreesDir + "/" + name
}

// job returns the job of the worker with the session id, false when it is not found.
func (h Hints) job(id string) (job, bool) {
	if h.gitDir == "" {
		return job{}, false
	}

	_, j, found, err := locateJob(jobsRoot(h.gitDir), id, "")

	return j, found && err == nil
}

// rel returns path relative to the main checkout when it is in it, else path itself, with "/".
func (h Hints) rel(path string) string {
	if h.dir != "" {
		if rel, err := filepath.Rel(h.dir, path); err == nil && filepath.IsLocal(rel) {
			return filepath.ToSlash(rel)
		}
	}

	return filepath.ToSlash(path)
}
