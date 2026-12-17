package cmd

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/tracker/github"
)

// originRepo makes a new git repository with the given origin remote the current directory.
func originRepo(t *testing.T, origin string) {
	t.Helper()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	dir := t.TempDir()
	git(t, dir, "init", "--quiet")
	git(t, dir, "remote", "add", "origin", origin)
	t.Chdir(dir)
}

// fakeGH puts a gh first in PATH that runs script, a shell script body, and returns the file that gets one line per
// call.
func fakeGH(t *testing.T, script string) string {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}

	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	body := "#!/bin/sh\necho call >> '" + calls + "'\n" + script + "\n"

	require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte(body), 0o700)) //nolint:gosec // G306: the fake gh must be executable
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return calls
}

// milestonesScript answers the milestones query with milestones 3, "v1.0", 4, "5", and 5, "Later": "5" is both a title
// and the number of another milestone.
const milestonesScript = `cat <<'EOF'
{"data":{"repository":{"nameWithOwner":"o/r","page":{"pageInfo":{"hasNextPage":false},"nodes":[
{"number":3,"title":"v1.0"},{"number":4,"title":"5"},{"number":5,"title":"Later"}]}}}}
EOF`

func TestRunAndStatus_SameRun(t *testing.T) {
	tests := []struct {
		name      string
		milestone string
		wantTitle string
		args      []string
		wantGH    bool
	}{
		{name: "repository given", args: []string{"o/r"}},
		{name: "repository from the origin remote"},
		{name: "milestone by title", args: []string{"o/r"}, milestone: "v1.0", wantTitle: "v1.0"},
		{name: "milestone by number", args: []string{"o/r"}, milestone: "3", wantTitle: "v1.0", wantGH: true},
		{name: "milestone by number with spaces", args: []string{"o/r"}, milestone: " 3 ", wantTitle: "v1.0", wantGH: true},
		{name: "title wins over number", args: []string{"o/r"}, milestone: "5", wantTitle: "5", wantGH: true},
		{name: "number and origin remote", milestone: "3", wantTitle: "v1.0", wantGH: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			originRepo(t, "https://github.com/o/r.git")

			calls := fakeGH(t, milestonesScript)
			home := stateHome(t)

			args := tt.args
			if tt.milestone != "" {
				args = append([]string{"--milestone", tt.milestone}, args...)
			}

			// The run as "muster run" is to write it: under the repository and milestone of its configuration.
			run := newRunCommand(&cmdFlags{})
			require.NoError(t, run.Flags().Parse(args))

			cfg, err := loadRunConfig(t.Context(), github.New(github.ExecRunner{}), "", run.Flags(), tt.args)
			require.NoError(t, err)
			assert.Equal(t, "o/r", cfg.Repo)
			assert.Equal(t, tt.wantTitle, cfg.Milestone)

			writeRun(t, home, cfg.Repo, cfg.Milestone, core.EventRunStarted)

			out, err := statusCmd(t, args...)
			require.NoError(t, err)
			assert.Contains(t, out, "repo: o/r\n")
			assert.Contains(t, out, "status: stopped without finishing")

			if tt.wantGH {
				assert.FileExists(t, calls)
			} else {
				assert.NoFileExists(t, calls, "gh is only needed for a milestone number")
			}
		})
	}
}

func TestRunAndStatus_KeyErrors(t *testing.T) {
	tests := []struct {
		name    string
		origin  string
		script  string
		wantErr string
		args    []string
	}{
		{
			name: "unknown milestone number", script: milestonesScript, args: []string{"o/r", "--milestone", "9"},
			wantErr: `failed to find the milestone: milestone not found: "9" in o/r`,
		},
		{
			name: "gh logged out", args: []string{"o/r", "--milestone", "3"},
			script:  "echo 'To get started with GitHub CLI, please run:  gh auth login' >&2; exit 4",
			wantErr: "gh is not logged in: run gh auth login",
		},
		{
			name: "origin is not on GitHub", origin: "https://gitlab.com/o/r.git",
			wantErr: "is not a GitHub repository URL (pass the repository as owner/repo)",
		},
	}

	commands := map[string]func(*testing.T, ...string) (string, error){"run": runCmd, "status": statusCmd}

	for _, tt := range tests {
		for name, command := range commands {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				stateHome(t)
				fakeGH(t, tt.script)

				if tt.origin != "" {
					originRepo(t, tt.origin)
				}

				_, err := command(t, tt.args...)

				require.ErrorContains(t, err, tt.wantErr)
			})
		}
	}
}

func TestStatus_NumericTitleWithoutGitHub(t *testing.T) {
	home := stateHome(t)
	writeRun(t, home, "o/r", "2026", core.EventRunStarted)
	fakeGH(t, "echo 'error connecting to api.github.com' >&2; exit 1")

	out, err := statusCmd(t, "o/r", "--milestone", "2026")
	require.NoError(t, err)
	assert.Contains(t, out, "scope: milestone \"2026\"\n")
	assert.Contains(t, out, "status: stopped without finishing")

	_, err = statusCmd(t, "o/r", "--milestone", "2027")
	require.ErrorContains(t, err, "error connecting to api.github.com")

	// setup() replaces the default logger, so call runStatus directly to see the warning.
	var logs bytes.Buffer

	prev := slog.Default()

	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	cmd := newStatusCommand(&cmdFlags{})
	require.NoError(t, cmd.Flags().Set("milestone", "2026"))
	require.NoError(t, runStatus(t.Context(), io.Discard, github.New(github.ExecRunner{}), "", cmd.Flags(), []string{"o/r"}))
	assert.Contains(t, logs.String(), "level=WARN")
	assert.Contains(t, logs.String(), "error connecting to api.github.com")
}

func TestRun_NoRepositoryFound(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	t.Chdir(dir)

	_, err := runCmd(t)

	require.ErrorContains(t, err, "no repository given and none found in the current directory")
}

func TestRun_SettingsCheckedBeforeGitHub(t *testing.T) {
	calls := fakeGH(t, milestonesScript)

	_, err := runCmd(t, "o/r", "--milestone", "3", "--parallel", "9")

	require.ErrorContains(t, err, "invalid parallel 9")
	assert.NoFileExists(t, calls)
}

func TestRun_CleansMilestoneTitle(t *testing.T) {
	fakeGH(t, `printf '%s' '{"data":{"repository":{"page":{"nodes":[{"number":3,"title":"v1\u001b[2J"}]}}}}'`)

	out, err := runConfigCmd(t, "o/r", "--milestone", "3")

	require.NoError(t, err)
	assert.Contains(t, out, "milestone: v1[2J\n")
}
