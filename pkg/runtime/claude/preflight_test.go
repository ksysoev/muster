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
)

func TestRuntime_CheckSkill(t *testing.T) {
	t.Run("for the user", func(t *testing.T) {
		r, _ := newTestRuntime(t)
		writeFile(t, "x", r.configDir, "skills", "implement-issue", "SKILL.md")
		require.NoError(t, r.CheckSkill())
	})

	t.Run("in the project", func(t *testing.T) {
		r, _ := newTestRuntime(t)
		writeFile(t, "x", r.dir, ".claude", "skills", "implement-issue", "SKILL.md")
		require.NoError(t, r.CheckSkill())
	})

	t.Run("missing", func(t *testing.T) {
		r, _ := newTestRuntime(t)
		writeFile(t, "x", r.configDir, "skills", "other", "SKILL.md")

		err := r.CheckSkill()

		require.ErrorIs(t, err, ErrNoSkill)
		require.ErrorContains(t, err, filepath.Join(r.configDir, "skills", "implement-issue"))
		assert.ErrorContains(t, err, filepath.Join(r.dir, ".claude", "skills", "implement-issue"))
	})
}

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
			out:  `{"loggedIn":true,"authMethod":"claude.ai","loginExpiresAt":"2026-12-26T07:24:40.951Z","email":"x"}`,
			want: Auth{
				LoggedIn:       true,
				LoginExpiresAt: time.Date(2026, 12, 26, 7, 24, 40, 951_000_000, time.UTC),
			},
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

func TestRuntime_APIKeySources(t *testing.T) {
	const helper, env = `{"apiKeyHelper":"get-secret"}`, `{"env":{"ANTHROPIC_API_KEY":"sk-secret","OTHER":1}}`

	tests := []struct {
		files map[string]string // relative to the test's directory
		name  string
		env   string
		want  []string // %DIR% is the test's directory
	}{
		{name: "none", files: map[string]string{"conf/settings.json": `{"env":{"X":"1"}}`}},
		{name: "environment", env: "sk-secret", want: []string{"ANTHROPIC_API_KEY in the environment"}},
		{name: "user helper", files: map[string]string{"conf/settings.json": helper}, want: []string{"apiKeyHelper in %DIR%/conf/settings.json"}},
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

			for name, data := range tt.files {
				writeFile(t, data, dir, filepath.FromSlash(name))
			}

			r := New(NewMockRunner(t), filepath.Join(dir, "repo"), filepath.Join(dir, "repo", ".git"), filepath.Join(dir, "conf"))
			r.managedSettings = filepath.Join(dir, "managed.json")

			var want []string
			for _, w := range tt.want {
				want = append(want, replaceDir(w, dir))
			}

			got := r.APIKeySources()

			assert.Equal(t, want, got)

			for _, s := range got {
				assert.NotContains(t, s, "secret")
			}
		})
	}
}

func TestRuntime_APIKeySources_WarnsAboutBrokenFile(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")

	var logs bytes.Buffer

	prev := slog.Default()

	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	r, _ := newTestRuntime(t)
	writeFile(t, "{oops", r.configDir, "settings.json")

	assert.Empty(t, r.APIKeySources())
	assert.Contains(t, logs.String(), "level=WARN")
	assert.Contains(t, logs.String(), "settings.json")
}
