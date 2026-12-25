package claude

import "github.com/ksysoev/muster/pkg/core"

var _ core.Hints = Hints{}

// Hints are the commands of Claude Code that muster tells the user to type, and where Claude Code keeps a worker's
// worktree. Its zero value is ready to use.
type Hints struct{}

// Attach returns claude attach with the id of the worker, which is all that Claude Code needs.
func (Hints) Attach(id, _ string) string { return "claude attach " + id }

// Remove returns claude rm with the id of the worker, which is all that Claude Code needs.
func (Hints) Remove(id, _ string) string { return "claude rm " + id }

// Sessions returns claude agents, which lists the sessions.
func (Hints) Sessions() string { return "claude agents" }

// InspectSessions returns claude agents --json, which shows the sessions as muster reads them.
func (Hints) InspectSessions() string { return "claude agents --json" }

// Worktree returns where Claude Code keeps the worktree named name, relative to the main checkout. It is display text,
// so it always uses "/".
func (Hints) Worktree(name string) string { return ".claude/worktrees/" + name }
