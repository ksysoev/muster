package claude

import (
	"bytes"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

func TestRuntime_Auth(t *testing.T) {
	runErr := errors.New("boom")

	tests := []struct {
		runErr  error
		name    string
		out     string
		wantErr string
		want    Auth
	}{
		{
			name: "logged in",
			out:  `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","loginExpiresAt":"2026-12-26T07:24:40.951Z","email":"x"}`,
			want: Auth{
				LoggedIn:       true,
				Method:         "claude.ai",
				Provider:       "firstParty",
				LoginExpiresAt: time.Date(2026, 12, 26, 7, 24, 40, 951_000_000, time.UTC),
			},
		},
		{
			name: "login kind", out: `{"loggedIn":true,"authMethod":"third_party","apiProvider":"bedrock"}`,
			want: Auth{LoggedIn: true, Method: "third_party", Provider: "bedrock"},
		},
		{name: "logged in, expiry not known", out: `{"loggedIn":true,"loginExpiresAt":null}`, want: Auth{LoggedIn: true}},
		{name: "logged out exits with an error", out: `{"loggedIn":false}`, runErr: runErr, want: Auth{}},
		{name: "claude fails", runErr: runErr, wantErr: "boom"},
		{name: "not JSON", out: "Logged in as x", wantErr: "unexpected output"},
		{name: "no answer in it", out: "{}", wantErr: "does not say"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			runner.EXPECT().Run(mock.Anything, r.dir, []string{"auth", "status"}).
				Return(Output{Stdout: []byte(tt.out)}, tt.runErr).Once()

			got, err := r.Auth(t.Context())

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRuntime_MeteredSources(t *testing.T) {
	const helper, env = `{"apiKeyHelper":"get-secret"}`, `{"env":{"ANTHROPIC_API_KEY":"sk-secret","OTHER":1}}`

	tests := []struct {
		files   map[string]string // relative to the test's directory
		name    string
		env     string
		token   string
		bedrock string
		auth    Auth
		want    []string // %DIR% is the test's directory
	}{
		{name: "none", files: map[string]string{"conf/settings.json": `{"env":{"X":"1"}}`}},
		{name: "environment", env: "sk-secret", want: []string{"ANTHROPIC_API_KEY in the environment"}},
		{name: "user helper", files: map[string]string{"conf/settings.json": helper}, want: []string{"apiKeyHelper in %DIR%/conf/settings.json"}},
		{name: "auth token", token: "tok-secret", want: []string{"ANTHROPIC_AUTH_TOKEN in the environment"}},
		{name: "bedrock switch", bedrock: "1", want: []string{"CLAUDE_CODE_USE_BEDROCK in the environment"}},
		{name: "bedrock switch off", bedrock: "0"},
		{
			name: "vertex and token in settings",
			files: map[string]string{
				"conf/settings.json": `{"env":{"CLAUDE_CODE_USE_VERTEX":"1","ANTHROPIC_AUTH_TOKEN":"tok-secret","CLAUDE_CODE_USE_BEDROCK":"false"}}`,
			},
			want: []string{"env.ANTHROPIC_AUTH_TOKEN in %DIR%/conf/settings.json", "env.CLAUDE_CODE_USE_VERTEX in %DIR%/conf/settings.json"},
		},
		{name: "metered login", auth: Auth{Method: "api_key"}, want: []string{"the login (authMethod api_key)"}},
		{name: "console helper login", auth: Auth{Method: "api_key_helper"}, want: []string{"the login (authMethod api_key_helper)"}},
		{name: "other provider", auth: Auth{Method: "claude.ai", Provider: "vertex"}, want: []string{"the login (apiProvider vertex)"}},
		{name: "subscription logins", auth: Auth{Method: "oauth_token", Provider: "firstParty"}},
		{
			name: "every file",
			files: map[string]string{
				"conf/settings.json": env, "repo/.claude/settings.json": helper, "repo/.claude/settings.local.json": env,
				"managed.json": helper,
			},
			want: []string{
				"env.ANTHROPIC_API_KEY in %DIR%/conf/settings.json",
				"apiKeyHelper in %DIR%/repo/.claude/settings.json",
				"env.ANTHROPIC_API_KEY in %DIR%/repo/.claude/settings.local.json",
				"apiKeyHelper in %DIR%/managed.json",
			},
		},
		{
			name:  "a broken file is skipped",
			files: map[string]string{"conf/settings.json": "{oops", "managed.json": helper},
			want:  []string{"apiKeyHelper in %DIR%/managed.json"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("ANTHROPIC_API_KEY", tt.env)
			t.Setenv("ANTHROPIC_AUTH_TOKEN", tt.token)
			t.Setenv("CLAUDE_CODE_USE_BEDROCK", tt.bedrock)
			t.Setenv("CLAUDE_CODE_USE_VERTEX", "")

			for name, data := range tt.files {
				writeFile(t, data, dir, filepath.FromSlash(name))
			}

			r := New(NewMockRunner(t), filepath.Join(dir, "repo"), filepath.Join(dir, "repo", ".git"), filepath.Join(dir, "conf"), workfiles.Skill{})
			r.managedSettings = filepath.Join(dir, "managed.json")

			var want []string
			for _, w := range tt.want {
				want = append(want, replaceDir(w, dir))
			}

			got := r.MeteredSources(tt.auth)

			assert.Equal(t, want, got)

			for _, s := range got {
				assert.NotContains(t, s, "secret")
			}
		})
	}
}

func TestRuntime_MeteredSources_WarnsAboutBrokenFile(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "")
	t.Setenv("CLAUDE_CODE_USE_VERTEX", "")

	var logs bytes.Buffer

	prev := slog.Default()

	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	r, _ := newTestRuntime(t)
	writeFile(t, "{oops", r.configDir, "settings.json")

	assert.Empty(t, r.MeteredSources(Auth{}))
	assert.Contains(t, logs.String(), "level=WARN")
	assert.Contains(t, logs.String(), "settings.json")
}

func TestRuntime_CheckSkill(t *testing.T) {
	const name = "my-skill"

	tests := []struct {
		where func(r *Runtime) []string
		name  string
		want  bool
	}{
		{name: "for the user", where: func(r *Runtime) []string { return []string{r.configDir, "skills", name, "SKILL.md"} }, want: true},
		{name: "in the checkout", where: func(r *Runtime) []string { return []string{r.dir, ".claude", "skills", name, "SKILL.md"} }, want: true},
		{name: "another one", where: func(r *Runtime) []string { return []string{r.configDir, "skills", "other", "SKILL.md"} }},
		{name: "in another case", where: func(r *Runtime) []string { return []string{r.configDir, "skills", "My-Skill", "SKILL.md"} }},
		{name: "no skill file", where: func(r *Runtime) []string { return []string{r.configDir, "skills", name, "README.md"} }},
		{name: "a directory", where: func(r *Runtime) []string { return []string{r.configDir, "skills", name, "SKILL.md", "x"} }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := newTestRuntime(t)
			writeFile(t, "x", tt.where(r)...)

			err := r.CheckSkill(t.Context(), name)

			if tt.want {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, ErrNoSkill)
			require.ErrorContains(t, err, filepath.Join(name, "SKILL.md"))
			require.ErrorContains(t, err, filepath.Join(r.configDir, "skills"))
			assert.ErrorContains(t, err, filepath.Join(r.dir, ".claude", "skills"))
		})
	}
}

func TestRuntime_CheckWorktrees(t *testing.T) {
	const hook = `{"hooks":{"WorktreeCreate":[{"hooks":[{"type":"command","command":"make-worktree"}]}]}}`

	tests := []struct {
		files   map[string]string // relative to the test's directory
		name    string
		wantErr []string // %DIR% is the test's directory
	}{
		{name: "no settings"},
		{name: "other hooks", files: map[string]string{"conf/settings.json": `{"hooks":{"PreToolUse":[{"matcher":"Bash"}]}}`}},
		{name: "empty hook", files: map[string]string{"conf/settings.json": `{"hooks":{"WorktreeCreate":[]}}`}},
		{name: "null hook", files: map[string]string{"conf/settings.json": `{"hooks":{"WorktreeCreate":null}}`}},
		{name: "user", files: map[string]string{"conf/settings.json": hook}, wantErr: []string{"%DIR%/conf/settings.json"}},
		{name: "project", files: map[string]string{"repo/.claude/settings.json": hook}, wantErr: []string{"%DIR%/repo/.claude/settings.json"}},
		{
			name: "local", files: map[string]string{"repo/.claude/settings.local.json": hook},
			wantErr: []string{"%DIR%/repo/.claude/settings.local.json"},
		},
		{name: "managed", files: map[string]string{"managed.json": hook}, wantErr: []string{"%DIR%/managed.json"}},
		{
			name:    "every file is named",
			files:   map[string]string{"conf/settings.json": hook, "repo/.claude/settings.local.json": hook},
			wantErr: []string{"%DIR%/conf/settings.json, %DIR%/repo/.claude/settings.local.json", "does not support this hook yet"},
		},
		{
			name:    "a broken file is skipped",
			files:   map[string]string{"conf/settings.json": "{oops", "managed.json": hook},
			wantErr: []string{"%DIR%/managed.json"},
		},
		{name: "only a broken file", files: map[string]string{"conf/settings.json": "{oops"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()

			for name, data := range tt.files {
				writeFile(t, data, dir, filepath.FromSlash(name))
			}

			r := New(NewMockRunner(t), filepath.Join(dir, "repo"), filepath.Join(dir, "repo", ".git"), filepath.Join(dir, "conf"), workfiles.Skill{})
			r.managedSettings = filepath.Join(dir, "managed.json")

			err := r.CheckWorktrees(t.Context())

			if len(tt.wantErr) == 0 {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, ErrWorktreeHook)
			assert.Contains(t, err.Error(), ".claude/worktrees/<name>")

			for _, want := range tt.wantErr {
				assert.Contains(t, err.Error(), replaceDir(want, dir))
			}
		})
	}
}
func TestRuntime_CheckWorktrees_WarnsAboutBrokenFile(t *testing.T) {
	var logs bytes.Buffer

	prev := slog.Default()

	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	r, _ := newTestRuntime(t)
	writeFile(t, "{oops", r.configDir, "settings.json")

	require.NoError(t, r.CheckWorktrees(t.Context()))
	assert.Contains(t, logs.String(), "level=WARN")
	assert.Contains(t, logs.String(), "settings.json")
}
