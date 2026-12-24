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
// session work in the current directory. It is the command alone when the worker's job is not found. What it names is
// quoted for a POSIX shell.
func (h Hints) Attach(id string) string {
	resume := kiroCLI + " chat --resume-id " + shellWord(id)

	if name, ok := h.worktreeName(id); ok {
		return "cd " + shellWord(h.Worktree(name)) + " && " + resume
	}

	return resume
}

// Remove returns the commands that remove what muster removes of the worker: its worktree and its job directory, quoted
// for a POSIX shell. When the worker's job is not found, it names the directory that holds every job.
func (h Hints) Remove(id string) string {
	name, ok := h.worktreeName(id)
	if !ok {
		return "git worktree remove " + worktreesDir + "/<name> && rm -r " + shellWord(h.Jobs()) + "/<name>"
	}

	return "git worktree remove " + shellWord(h.Worktree(name)) + " && rm -r " + shellWord(h.Jobs()+"/"+name)
}

// Sessions returns kiro-cli chat --list-sessions, which lists the sessions.
func (Hints) Sessions() string { return kiroCLI + " chat --list-sessions" }

// InspectSessions returns the command that shows the jobs of the workers, which muster reads. The path is quoted
// for a POSIX shell, but not the pattern, which the shell expands.
func (h Hints) InspectSessions() string {
	return "cat " + shellWord(h.Jobs()) + "/*/" + jobFile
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

// worktreeName returns the name of the worktree of the worker with the session id, false when its job is not found. It
// is the name of the job directory: the worker can write job.json, so the worktree that it names is not trusted.
func (h Hints) worktreeName(id string) (string, bool) {
	if h.gitDir == "" {
		return "", false
	}

	dir, _, found, err := locateJob(jobsRoot(h.gitDir), id, "")
	if err != nil || !found {
		return "", false
	}

	name := filepath.Base(dir)

	return name, validName(name)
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
