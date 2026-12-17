package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

var _ core.Runtime = (*Runtime)(nil)

// Runtime runs workers as background sessions of Claude Code, each in a git worktree of one checkout.
// It implements core.Runtime.
type Runtime struct {
	runner Runner
	now    func() time.Time
	// dir is the main checkout of the repository the workers work on.
	dir string
	// configDir is Claude Code's configuration directory.
	configDir string
	// managedSettings is the settings file of the machine's administrator.
	managedSettings string
	// worktreeWait is how long a recovered start waits for the session of a worktree that exists already, looking
	// every worktreePoll.
	worktreeWait, worktreePoll time.Duration
}

// New returns a Runtime that runs claude through runner for the main checkout dir. configDir is Claude Code's
// configuration directory, see ConfigDir.
func New(runner Runner, dir, configDir string) *Runtime {
	return &Runtime{
		runner: runner, now: time.Now, dir: dir, configDir: configDir, managedSettings: managedSettingsFile(),
		worktreeWait: 30 * time.Second, worktreePoll: 2 * time.Second,
	}
}

// ConfigDir returns Claude Code's configuration directory: $CLAUDE_CONFIG_DIR when it is set, otherwise ~/.claude.
// It returns an error if the home directory cannot be determined.
func ConfigDir() (string, error) {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to find Claude Code's configuration directory: %w", err)
	}

	return filepath.Join(home, ".claude"), nil
}

// worktreePath returns the directory claude uses for the worktree called name.
func (r *Runtime) worktreePath(name string) string {
	return filepath.Join(r.dir, ".claude", "worktrees", name)
}
