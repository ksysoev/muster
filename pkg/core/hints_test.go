package core

// testHints are the commands of Claude Code, as claude.Hints gives them, which core's tests cannot import.
type testHints struct{}

func (testHints) Attach(id string) string     { return "claude attach " + id }
func (testHints) Remove(id string) string     { return "claude rm " + id }
func (testHints) Sessions() string            { return "claude agents" }
func (testHints) InspectSessions() string     { return "claude agents --json" }
func (testHints) Worktree(name string) string { return ".claude/worktrees/" + name }
