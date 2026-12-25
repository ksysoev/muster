package kiro

import (
	"path/filepath"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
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

// Attach returns kiro-cli chat --resume-id with the id of the worker, run in its worktree, which is called worktree,
// since the tools of a resumed session work in the current directory. It is the command alone when the worker has no job
// directory, see hasJob. What it names is quoted for a POSIX shell.
func (h Hints) Attach(id, worktree string) string {
	resume := kiroCLI + " chat --resume-id " + shellWord(id)

	if h.hasJob(id, worktree) {
		return "cd " + shellWord(h.Worktree(worktree)) + " && " + resume
	}

	return resume
}

// Remove returns the commands that remove what muster removes of the worker whose worktree is called worktree: the
// worktree and the job directory, quoted for a POSIX shell. When the worker has no job directory, see hasJob, it names
// the directory that holds every job.
func (h Hints) Remove(id, worktree string) string {
	if !h.hasJob(id, worktree) {
		return "git worktree remove " + worktreesDir + "/<name> && rm -r " + shellWord(h.Jobs()) + "/<name>"
	}

	return "git worktree remove " + shellWord(h.Worktree(worktree)) + " && rm -r " + shellWord(h.Jobs()+"/"+worktree)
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

// hasJob reports whether there is a job directory of the worker with the session id, whose worktree is called worktree.
// One whose job names another session is not: another run may have started the issue again after the worker was removed,
// and the hints must not name its worktree. Nothing else of job.json counts, as the worker can write it, so a job that
// cannot be read or has no session is the worker's. A name that is not one path element has no job directory.
func (h Hints) hasJob(id, worktree string) bool {
	if h.gitDir == "" || !validName(worktree) {
		return false
	}

	dir := filepath.Join(jobsRoot(h.gitDir), worktree)
	if workfiles.IsGone(dir) {
		return false
	}

	// The job of an error is empty.
	j, _ := readJob(dir)
	fillSessionID(dir, &j)

	return j.SessionID == "" || j.SessionID == id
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
