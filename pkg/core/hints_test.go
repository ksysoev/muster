package core

// testHints are the commands of Claude Code, as claude.Hints gives them, which core's tests cannot import.
type testHints struct{}

func (testHints) Attach(id, _ string) string  { return "claude attach " + id }
func (testHints) Remove(id, _ string) string  { return "claude rm " + id }
func (testHints) Sessions() string            { return "claude agents" }
func (testHints) InspectSessions() string     { return "claude agents --json" }
func (testHints) Worktree(name string) string { return ".claude/worktrees/" + name }

// worktreeHints are testHints whose commands also name the worktree they are given, as those of Kiro CLI do.
type worktreeHints struct{ testHints }

func (worktreeHints) Attach(id, worktree string) string { return "attach " + id + " in " + worktree }
func (worktreeHints) Remove(id, worktree string) string { return "remove " + id + " in " + worktree }
