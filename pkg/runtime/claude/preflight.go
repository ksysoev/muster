package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// apiKeyEnv is the variable that gives Claude Code an API key.
const apiKeyEnv = "ANTHROPIC_API_KEY" //nolint:gosec // G101: the name of a variable, not a key

// skillFile is the file of a skill, in the directory named after it.
const skillFile = "SKILL.md"

// Errors wrapped by the errors of the checks before a run.
var (
	// ErrWorktreeHook means a WorktreeCreate hook is defined, see CheckWorktrees.
	ErrWorktreeHook = errors.New("a WorktreeCreate hook is defined")
	// ErrNoSkill means Claude Code does not offer a skill to the workers, see CheckSkill.
	ErrNoSkill = errors.New("skill not found for Claude Code")
)

// Auth is how Claude Code is logged in.
type Auth struct {
	// LoginExpiresAt is when the login expires, zero when it is not known.
	LoginExpiresAt time.Time
	// Method is the authMethod of `claude auth status`, empty when it does not say.
	Method string
	// Provider is its apiProvider, empty when it does not say.
	Provider string
	// LoggedIn is true when there is a login.
	LoggedIn bool
}

// CheckAgents returns an error when the sessions cannot be listed: a run could not watch its workers then.
func (r *Runtime) CheckAgents(ctx context.Context) error {
	_, err := r.agents(ctx)

	return err
}

// CheckSkill returns an error wrapping ErrNoSkill, which names the places it looked in, unless the skill called name is
// installed for the user or in the checkout. A session in a worktree finds a skill that is in the checkout only, too.
// Skills of plugins are not looked for.
func (r *Runtime) CheckSkill(_ context.Context, name string) error {
	user := filepath.Join(r.configDir, "skills", name)
	project := filepath.Join(r.dir, ".claude", "skills", name)

	for _, dir := range []string{user, project} {
		if workfiles.IsFile(filepath.Join(dir, skillFile)) {
			return nil
		}
	}

	return fmt.Errorf("%w: there is no %s of %q in %s or %s", ErrNoSkill, skillFile, name, user, project)
}

// Auth returns how Claude Code is logged in. Being logged out is not an error.
func (r *Runtime) Auth(ctx context.Context) (Auth, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()

	out, runErr := r.runner.Run(ctx, r.dir, "auth", "status")

	var status struct {
		LoginExpiresAt time.Time `json:"loginExpiresAt"`
		LoggedIn       *bool     `json:"loggedIn"`
		Method         string    `json:"authMethod"`
		Provider       string    `json:"apiProvider"`
	}

	// claude exits with a non-zero status when logged out and still prints the status, so the output comes first.
	err := json.Unmarshal(out.Stdout, &status)
	if err == nil && status.LoggedIn != nil {
		return Auth{
			LoginExpiresAt: status.LoginExpiresAt, LoggedIn: *status.LoggedIn, Method: status.Method, Provider: status.Provider,
		}, nil
	}

	if runErr != nil {
		return Auth{}, fmt.Errorf("failed to read the Claude Code login: %w", runErr)
	}

	if err != nil {
		return Auth{}, fmt.Errorf("failed to read the Claude Code login: unexpected output of claude auth status: %w", err)
	}

	return Auth{}, errors.New("failed to read the Claude Code login: claude auth status does not say whether you are logged in")
}

// meteredVars are the variables that make Claude Code bill metered usage instead of the subscription, in the
// environment or in the env of a settings file. A switch counts when its value is not empty, 0 or false.
//
//nolint:gochecknoglobals // a constant list, only read
var meteredVars = []struct {
	name     string
	isSwitch bool
}{
	{name: apiKeyEnv},
	{name: "ANTHROPIC_AUTH_TOKEN"},
	{name: "CLAUDE_CODE_USE_BEDROCK", isSwitch: true},
	{name: "CLAUDE_CODE_USE_VERTEX", isSwitch: true},
}

// meteredMethod reports whether method, the authMethod of `claude auth status`, bills metered usage. The others, none,
// claude.ai and oauth_token (a long-lived token of a subscription), do not.
func meteredMethod(method string) bool {
	switch method {
	case "api_key", "api_key_helper", "third_party":
		return true
	default:
		return false
	}
}

// firstPartyProvider is the apiProvider of `claude auth status` for the Anthropic API.
const firstPartyProvider = "firstParty"

// MeteredSources names every place that makes the workers bill metered usage instead of the subscription: an API
// key or helper, an auth token, the Bedrock or Vertex switches and a login that is not a subscription's. The secrets
// themselves are never part of the result. Settings files that cannot be read are logged and skipped.
func (r *Runtime) MeteredSources(auth Auth) []string {
	var sources []string

	for _, v := range meteredVars {
		if meteredValue(v.isSwitch, os.Getenv(v.name)) {
			sources = append(sources, v.name+" in the environment")
		}
	}

	for _, path := range r.settingsFiles() {
		sources = append(sources, settingsMeteredSources(path)...)
	}

	switch {
	case meteredMethod(auth.Method):
		sources = append(sources, "the login (authMethod "+auth.Method+")")
	case auth.Provider != "" && auth.Provider != firstPartyProvider:
		sources = append(sources, "the login (apiProvider "+auth.Provider+")")
	}

	return sources
}

// settingsFiles returns the Claude Code settings files that apply to the workers: the user's, the project's, the
// local one of the checkout and the managed one. The last is empty when the platform's is not known.
func (r *Runtime) settingsFiles() []string {
	return []string{
		filepath.Join(r.configDir, "settings.json"),
		filepath.Join(r.dir, ".claude", "settings.json"),
		filepath.Join(r.dir, ".claude", "settings.local.json"),
		r.managedSettings,
	}
}

// CheckWorktrees returns an error wrapping ErrWorktreeHook that names every settings file defining a
// WorktreeCreate hook. Such a hook can put a worktree elsewhere than .claude/worktrees/<name>, where muster does not
// look for it. Hooks of plugins are not checked. Settings files that cannot be read are logged and skipped.
func (r *Runtime) CheckWorktrees(_ context.Context) error {
	var files []string

	for _, path := range r.settingsFiles() {
		if hasWorktreeHook(path) {
			files = append(files, path)
		}
	}

	if len(files) == 0 {
		return nil
	}

	return fmt.Errorf("%w in %s: muster needs worktrees at .claude/worktrees/<name> and does not support this hook yet",
		ErrWorktreeHook, strings.Join(files, ", "))
}

// hasWorktreeHook tells whether the settings file at path defines a WorktreeCreate hook, whatever its matcher.
func hasWorktreeHook(path string) bool {
	if path == "" {
		return false
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}

	var settings struct {
		Hooks map[string]any `json:"hooks"`
	}

	if err == nil {
		err = json.Unmarshal(data, &settings)
	}

	if err != nil {
		slog.Warn("Claude Code settings not checked for a WorktreeCreate hook", slog.String("file", path), slog.Any("error", err))

		return false
	}

	switch hook := settings.Hooks["WorktreeCreate"].(type) {
	case nil:
		return false
	case []any:
		return len(hook) > 0
	case map[string]any:
		return len(hook) > 0
	case string:
		return hook != ""
	default:
		return true
	}
}

// meteredValue tells whether the value of a variable turns metered billing on.
func meteredValue(isSwitch bool, value string) bool {
	if !isSwitch {
		return value != ""
	}

	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "0", "false":
		return false
	default:
		return true
	}
}

// settingsMeteredSources names the settings in the file at path that make the workers bill metered usage.
func settingsMeteredSources(path string) []string {
	if path == "" {
		return nil
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	var settings struct {
		Env          map[string]any `json:"env"`
		APIKeyHelper string         `json:"apiKeyHelper"`
	}

	if err == nil {
		err = json.Unmarshal(data, &settings)
	}

	if err != nil {
		slog.Warn("Claude Code settings not checked for metered billing", slog.String("file", path), slog.Any("error", err))

		return nil
	}

	var sources []string

	if settings.APIKeyHelper != "" {
		sources = append(sources, "apiKeyHelper in "+path)
	}

	for _, v := range meteredVars {
		value, ok := settings.Env[v.name]
		if !ok || value == nil {
			continue
		}

		if meteredValue(v.isSwitch, fmt.Sprint(value)) {
			sources = append(sources, "env."+v.name+" in "+path)
		}
	}

	return sources
}

// managedSettingsFile returns the settings file an administrator can install, or "" when the platform's is not known.
func managedSettingsFile() string {
	switch runtime.GOOS {
	case "darwin":
		return "/Library/Application Support/ClaudeCode/managed-settings.json"
	case "linux":
		return "/etc/claude-code/managed-settings.json"
	default:
		return ""
	}
}
