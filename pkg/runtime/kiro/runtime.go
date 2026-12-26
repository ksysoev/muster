package kiro

import (
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

var _ core.Runtime = (*Runtime)(nil)

// Options are the settings of the workers.
type Options struct {
	// Skill is the absolute path of the skill file that new workers follow. It may be empty for a Runtime that starts none.
	Skill string
	// TrustTools are the tools a worker may use without asking, nil to trust them all. An empty list trusts none: a
	// tool that is not trusted is denied, since a worker cannot ask.
	TrustTools []string
	// TrustFromJob makes a resumed worker trust the tools that its job recorded when it was started, and not TrustTools.
	// It is for where the settings of the run are not known, as in muster answer.
	TrustFromJob bool
}

// trustFlag returns the flag of kiro-cli chat that trusts the tools of o. It is a single argument, so that it never
// takes the prompt that follows it as its value.
func (o *Options) trustFlag() string {
	if o.TrustTools == nil {
		return "--trust-all-tools"
	}

	return "--trust-tools=" + strings.Join(o.TrustTools, ",")
}

// Runtime runs workers as kiro-cli chats in non-interactive mode, each in a git worktree of one checkout.
// It implements core.Runtime.
type Runtime struct {
	runner Runner
	now    func() time.Time
	// dir is the main checkout of the repository the workers work on.
	dir string
	// gitDir is the git directory the checkout shares with the worktrees. Job directories and kept notes are in it.
	gitDir string
	opts   Options
	// poll is the time between two looks at a worker that is starting or ending.
	poll time.Duration
	// startWait is how long StartWorker waits for the session id of a worker it started.
	startWait time.Duration
	// endWait is how long KeepNotes and PrepareFix wait for a worker to end its turn.
	endWait time.Duration
	// acceptWait is how long SendMessage and SendFix wait for a resumed session to take the message.
	acceptWait time.Duration
}

// New returns a Runtime that runs kiro-cli and git through runner for the main checkout dir, whose git common directory
// is gitDir, with the settings opts.
func New(runner Runner, dir, gitDir string, opts Options) *Runtime {
	return &Runtime{
		runner: runner, now: time.Now, dir: dir, gitDir: gitDir, opts: opts,
		poll: 200 * time.Millisecond, startWait: startWait, endWait: endWait, acceptWait: acceptWait,
	}
}

// worktreePath returns the directory of the worktree called name.
func (r *Runtime) worktreePath(name string) string {
	return filepath.Join(r.dir, filepath.FromSlash(worktreesDir), name)
}

// jobsRoot returns the directory that holds the job directories of all workers.
func (r *Runtime) jobsRoot() string {
	return jobsRoot(r.gitDir)
}

// jobDir returns the job directory of the worker whose worktree is called name.
func (r *Runtime) jobDir(name string) string {
	return filepath.Join(r.jobsRoot(), name)
}

// JobNotes returns where the worker whose worktree is called worktree keeps its notes about issue while its job
// directory exists. It returns "" for a worktree name that is not one path element, as a damaged log of a run may give.
func (r *Runtime) JobNotes(worktree string, issue int) string {
	if !validName(worktree) {
		return ""
	}

	return jobNotes(r.jobDir(worktree), issue)
}

// jobsRoot returns the directory in the git directory gitDir that holds the job directories of all workers.
func jobsRoot(gitDir string) string {
	return filepath.Join(gitDir, "muster", "kiro")
}

// jobNotes returns the notes about issue in the job directory dir.
func jobNotes(dir string, issue int) string {
	return filepath.Join(dir, workfiles.SkillNotes, strconv.Itoa(issue))
}
