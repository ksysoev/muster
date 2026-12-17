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
	"time"
)

// apiKeyEnv is the variable that makes Claude Code bill an API key instead of the subscription.
const apiKeyEnv = "ANTHROPIC_API_KEY" //nolint:gosec // G101: the name of a variable, not a key

// skillName is the skill every worker runs.
const skillName = "implement-issue"

// ErrNoSkill is wrapped by the error of CheckSkill.
var ErrNoSkill = errors.New("skill " + skillName + " not found")

// Auth is how Claude Code is logged in.
type Auth struct {
	// LoginExpiresAt is when the login expires, zero when it is not known.
	LoginExpiresAt time.Time
	// LoggedIn is true when there is a login.
	LoggedIn bool
}

// CheckAgents returns an error when the sessions cannot be listed: a run could not watch its workers then.
func (r *Runtime) CheckAgents(ctx context.Context) error {
	_, err := r.agents(ctx)

	return err
}

// CheckSkill returns an error wrapping ErrNoSkill unless the implement-issue skill is installed for the user or in
// the checkout.
func (r *Runtime) CheckSkill() error {
	user := filepath.Join(r.configDir, "skills", skillName)
	project := filepath.Join(r.dir, ".claude", "skills", skillName)

	for _, dir := range []string{user, project} {
		if info, err := os.Stat(filepath.Join(dir, "SKILL.md")); err == nil && info.Mode().IsRegular() {
			return nil
		}
	}

	return fmt.Errorf("%w: install it in %s or %s", ErrNoSkill, user, project)
}

// Auth returns how Claude Code is logged in. Being logged out is not an error.
func (r *Runtime) Auth(ctx context.Context) (Auth, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()

	out, runErr := r.runner.Run(ctx, r.dir, "auth", "status")

	var status struct {
		LoginExpiresAt time.Time `json:"loginExpiresAt"`
		LoggedIn       *bool     `json:"loggedIn"`
	}

	// claude exits with a non-zero status when logged out and still prints the status, so the output comes first.
	err := json.Unmarshal(out.Stdout, &status)
	if err == nil && status.LoggedIn != nil {
		return Auth{LoginExpiresAt: status.LoginExpiresAt, LoggedIn: *status.LoggedIn}, nil
	}

	if runErr != nil {
		return Auth{}, fmt.Errorf("failed to read the Claude Code login: %w", runErr)
	}

	if err != nil {
		return Auth{}, fmt.Errorf("failed to read the Claude Code login: unexpected output of claude auth status: %w", err)
	}

	return Auth{}, errors.New("failed to read the Claude Code login: claude auth status does not say whether you are logged in")
}

// APIKeySources names every place that gives Claude Code an API key, which the workers would bill instead of the
// subscription. The key itself is never part of the result. Settings files that cannot be read are logged and skipped.
func (r *Runtime) APIKeySources() []string {
	var sources []string

	if os.Getenv(apiKeyEnv) != "" {
		sources = append(sources, apiKeyEnv+" in the environment")
	}

	for _, path := range []string{
		filepath.Join(r.configDir, "settings.json"),
		filepath.Join(r.dir, ".claude", "settings.json"),
		filepath.Join(r.dir, ".claude", "settings.local.json"),
		r.managedSettings,
	} {
		sources = append(sources, settingsKeySources(path)...)
	}

	return sources
}

// settingsKeySources names the settings in the file at path that give an API key.
func settingsKeySources(path string) []string {
	if path == "" {
		return nil
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	var settings struct {
		Env struct {
			APIKey string `json:"ANTHROPIC_API_KEY"`
		} `json:"env"`
		APIKeyHelper string `json:"apiKeyHelper"`
	}

	if err == nil {
		err = json.Unmarshal(data, &settings)
	}

	if err != nil {
		slog.Warn("Claude Code settings not checked for an API key", slog.String("file", path), slog.Any("error", err))

		return nil
	}

	var sources []string

	if settings.APIKeyHelper != "" {
		sources = append(sources, "apiKeyHelper in "+path)
	}

	if settings.Env.APIKey != "" {
		sources = append(sources, "env."+apiKeyEnv+" in "+path)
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
