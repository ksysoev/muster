package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// fixedClock returns times one hour apart, starting at 2026-12-17 10:00 UTC.
type fixedClock struct {
	next time.Time
}

func (c *fixedClock) Now() time.Time {
	if c.next.IsZero() {
		c.next = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	}

	now := c.next
	c.next = c.next.Add(time.Hour)

	return now
}

// statusCmd executes "muster status" with args and returns its output and error.
func statusCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()

	cmd := InitCommand(BuildInfo{Version: "dev", AppName: "app"})

	var out bytes.Buffer

	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"status", "--log-level=error"}, args...))

	err := cmd.Execute()

	return out.String(), err
}

// stateHome points XDG_STATE_HOME at a fresh directory and returns it.
func stateHome(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)

	return dir
}

// writeRun writes the events of a run of repo and milestone under home, one per payload in order.
func writeRun(t *testing.T, home, repo, milestone string, events ...core.EventType) {
	t.Helper()

	l, err := store.Open(store.RunDir(home, repo, milestone), &fixedClock{})
	require.NoError(t, err)

	defer func() { require.NoError(t, l.Close()) }()

	for _, typ := range events {
		var payload any = core.RunFinished{Reason: "done"}
		if typ == core.EventRunStarted {
			payload = core.RunStarted{Config: core.RunConfig{Repo: repo, Milestone: milestone, Parallel: 1}}
		}

		raw, err := json.Marshal(payload)
		require.NoError(t, err)

		_, err = l.Append(context.Background(), typ, raw)
		require.NoError(t, err)
	}
}

func TestStatus(t *testing.T) {
	tests := []struct {
		name      string
		milestone string
		want      string
		args      []string
		events    []core.EventType
	}{
		{
			name: "no log",
			args: []string{"ksysoev/muster"},
			want: "No run yet for ksysoev/muster.\n",
		},
		{
			name:      "no log with milestone",
			args:      []string{"ksysoev/muster", "--milestone", "v1"},
			milestone: "v1",
			want:      "No run yet for ksysoev/muster (milestone \"v1\").\n",
		},
		{
			name:   "left unfinished",
			args:   []string{"ksysoev/muster"},
			events: []core.EventType{core.EventRunStarted},
			want: "repo: ksysoev/muster\nscope: all open issues\nimplement_skill: (built-in)\nstarted: 2026-12-17T10:00:00Z\n" +
				"status: stopped without finishing, last event at 2026-12-17T10:00:00Z (muster run resumes it)\n" + emptyTable + "attention: none\n",
		},
		{
			name:      "finished with milestone",
			args:      []string{"https://github.com/ksysoev/muster", "--milestone", "Muster: 1 - Local orchestrator"},
			milestone: "Muster: 1 - Local orchestrator",
			events:    []core.EventType{core.EventRunStarted, core.EventRunFinished},
			want: "repo: ksysoev/muster\nscope: milestone \"Muster: 1 - Local orchestrator\"\n" +
				"implement_skill: (built-in)\n" +
				"started: 2026-12-17T10:00:00Z\nstatus: finished at 2026-12-17T11:00:00Z (done)\n" + emptyTable + "attention: none\n",
		},
		{
			name:   "other milestone has no run",
			args:   []string{"ksysoev/muster", "--milestone", "v2"},
			events: []core.EventType{core.EventRunStarted},
			want:   "No run yet for ksysoev/muster (milestone \"v2\").\n",
		},
		{
			name:   "repo case does not matter",
			args:   []string{"KSysoev/Muster"},
			events: []core.EventType{core.EventRunStarted},
			want: "repo: ksysoev/muster\nscope: all open issues\nimplement_skill: (built-in)\nstarted: 2026-12-17T10:00:00Z\n" +
				"status: stopped without finishing, last event at 2026-12-17T10:00:00Z (muster run resumes it)\n" + emptyTable + "attention: none\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := stateHome(t)

			if len(tt.events) > 0 {
				writeRun(t, home, "ksysoev/muster", tt.milestone, tt.events...)
			}

			// A name without a run is looked up as a renamed run, which finds none.
			fakeGH(t, renamedGH)

			out, err := statusCmd(t, tt.args...)

			require.NoError(t, err)
			assert.Equal(t, tt.want, out)
		})
	}
}

func TestStatus_EmptyLogIsNoRun(t *testing.T) {
	home := stateHome(t)
	writeRun(t, home, "o/r", "")

	out, err := statusCmd(t, "o/r")

	require.NoError(t, err)
	assert.Equal(t, "No run yet for o/r.\n", out)
}

func TestStatus_MilestoneFromEnvAndConfig(t *testing.T) {
	home := stateHome(t)
	writeRun(t, home, "o/r", "from-env", core.EventRunStarted)
	writeRun(t, home, "o/r", "from-file", core.EventRunStarted)
	writeRun(t, home, "o/r", "from-flag", core.EventRunStarted)

	file := writeConfig(t, "c.yaml", "milestone: from-file\nparallel: 3\n")

	out, err := statusCmd(t, "o/r", "--config", file)
	require.NoError(t, err)
	assert.Contains(t, out, "scope: milestone \"from-file\"\n")

	t.Setenv("MUSTER_MILESTONE", "from-env")

	out, err = statusCmd(t, "o/r", "--config", file)
	require.NoError(t, err)
	assert.Contains(t, out, "scope: milestone \"from-env\"\n")

	out, err = statusCmd(t, "o/r", "--config", file, "--milestone", "from-flag")
	require.NoError(t, err)
	assert.Contains(t, out, "scope: milestone \"from-flag\"\n")
}

func TestStatus_Errors(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
		args    []string
	}{
		{
			name:    "corrupt log",
			content: "{broken\n" + `{"v":1,"seq":1,"time":"2026-12-17T10:00:00Z","type":"run_started","payload":{}}` + "\n",
			args:    []string{"o/r"},
			wantErr: "events.jsonl line 1: corrupt event",
		},
		{
			name:    "rejected event",
			content: `{"v":1,"seq":1,"time":"2026-12-17T10:00:00Z","type":"run_finished","payload":{}}` + "\n",
			args:    []string{"o/r"},
			wantErr: "run_finished (seq 1): run not started",
		},
		{name: "bad repo", args: []string{"nonsense"}, wantErr: "must be owner/repo or a GitHub URL"},
		{name: "two repos", args: []string{"a/b", "c/d"}, wantErr: "accepts at most 1 arg"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := stateHome(t)

			if tt.content != "" {
				dir := store.RunDir(home, "o/r", "")
				require.NoError(t, os.MkdirAll(dir, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(dir, store.LogFile), []byte(tt.content), 0o600))
			}

			_, err := statusCmd(t, tt.args...)

			require.Error(t, err)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestStatus_ReadsWhileRunIsLocked(t *testing.T) {
	home := stateHome(t)

	l, err := store.Open(store.RunDir(home, "o/r", ""), &fixedClock{})
	require.NoError(t, err)

	t.Cleanup(func() { _ = l.Close() })

	raw, err := json.Marshal(core.RunStarted{Config: core.RunConfig{Repo: "o/r"}})
	require.NoError(t, err)

	_, err = l.Append(context.Background(), core.EventRunStarted, raw)
	require.NoError(t, err)

	out, err := statusCmd(t, "o/r")

	require.NoError(t, err)
	assert.Contains(t, out, "status: running\n")

	// The writer is gone without a run_finished event, like a killed process.
	require.NoError(t, l.Close())

	out, err = statusCmd(t, "o/r")

	require.NoError(t, err)
	assert.Contains(t, out, "status: stopped without finishing, last event at 2026-12-17T10:00:00Z (muster run resumes it)\n")
}

func TestReadRun(t *testing.T) {
	checkErr := errors.New("no locks here")

	tests := []struct {
		// inUse answers the nth check, counted from 1, of the run directory dir.
		inUse      func(t *testing.T, dir string, n int) (bool, error)
		name       string
		wantStatus string
		events     []core.EventType
		wantChecks int
	}{
		{
			name:       "writer alive",
			events:     []core.EventType{core.EventRunStarted},
			inUse:      func(*testing.T, string, int) (bool, error) { return true, nil },
			wantStatus: "running",
			wantChecks: 1,
		},
		{
			name:       "writer gone",
			events:     []core.EventType{core.EventRunStarted},
			inUse:      func(*testing.T, string, int) (bool, error) { return false, nil },
			wantStatus: "stopped without finishing, last event at 2026-12-17T10:00:00Z (muster run resumes it)",
			wantChecks: 2,
		},
		{
			name:   "finishes during the check",
			events: []core.EventType{core.EventRunStarted},
			inUse: func(t *testing.T, dir string, _ int) (bool, error) {
				t.Helper()
				appendRunFinished(t, dir)

				return false, nil
			},
			wantStatus: "finished at 2026-12-17T10:00:00Z (done)",
			wantChecks: 1,
		},
		{
			name:       "resumed after the first check",
			events:     []core.EventType{core.EventRunStarted},
			inUse:      func(_ *testing.T, _ string, n int) (bool, error) { return n > 1, nil },
			wantStatus: "running",
			wantChecks: 2,
		},
		{
			name:       "lock cannot be checked",
			events:     []core.EventType{core.EventRunStarted},
			inUse:      func(*testing.T, string, int) (bool, error) { return false, checkErr },
			wantStatus: "unknown, not finished but its lock cannot be checked, last event at 2026-12-17T10:00:00Z",
			wantChecks: 1,
		},
		{
			name:       "finished run needs no check",
			events:     []core.EventType{core.EventRunStarted, core.EventRunFinished},
			wantStatus: "finished at 2026-12-17T11:00:00Z (done)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			writeRun(t, home, "o/r", "", tt.events...)

			checks := 0

			view, err := readRun(store.RunDir(home, "o/r", ""), func(dir string) (bool, error) {
				checks++

				return tt.inUse(t, dir, checks)
			})

			require.NoError(t, err)
			assert.Equal(t, tt.wantStatus, statusText(&view))
			assert.Equal(t, tt.wantChecks, checks)
		})
	}
}

// appendRunFinished ends the run in the run directory dir.
func appendRunFinished(t *testing.T, dir string) {
	t.Helper()

	l, err := store.Open(dir, &fixedClock{})
	require.NoError(t, err)

	_, err = l.Append(t.Context(), core.EventRunFinished, json.RawMessage(`{"reason":"done"}`))
	require.NoError(t, err)
	require.NoError(t, l.Close())
}

func TestStatus_RepoFromGitRemote(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	stateHome(t)

	t.Run("origin remote", func(t *testing.T) {
		fakeGH(t, renamedGH)

		dir := t.TempDir()
		git(t, dir, "init", "--quiet")
		git(t, dir, "remote", "add", "origin", "git@github.com:Owner/Repo.git")
		t.Chdir(dir)

		out, err := statusCmd(t)

		require.NoError(t, err)
		assert.Equal(t, "No run yet for Owner/Repo.\n", out)
	})

	t.Run("no origin remote", func(t *testing.T) {
		dir := t.TempDir()
		git(t, dir, "init", "--quiet")
		t.Chdir(dir)

		_, err := statusCmd(t)

		require.ErrorContains(t, err, "no repository given and none found in the current directory")
		assert.ErrorContains(t, err, "No such remote 'origin'")
	})

	t.Run("not a git repository", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
		t.Chdir(dir)

		_, err := statusCmd(t)

		require.ErrorContains(t, err, "no repository given and none found in the current directory")
		assert.ErrorContains(t, err, "not a git repository")
	})
}

// git runs git with args in dir and fails the test if it fails.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir

	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func TestParseRemoteURL(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "https://github.com/ksysoev/muster.git", want: "ksysoev/muster"},
		{in: "https://github.com/ksysoev/muster", want: "ksysoev/muster"},
		{in: "git@github.com:ksysoev/muster.git", want: "ksysoev/muster"},
		{in: "git@github.com:ksysoev/muster", want: "ksysoev/muster"},
		{in: "ssh://git@github.com/ksysoev/muster.git", want: "ksysoev/muster"},
		{in: "ssh://git@github.com:22/ksysoev/muster.git", want: "ksysoev/muster"},
		{in: "git@gitlab.com:ksysoev/muster.git", wantErr: true},
		{in: "ssh://git@gitlab.com/ksysoev/muster.git", wantErr: true},
		{in: "https://gitlab.com/ksysoev/muster.git", wantErr: true},
		{in: "git@github.com:ksysoev", wantErr: true},
		{in: "ksysoev/muster", wantErr: true},
		{in: "/srv/git/muster.git", wantErr: true},
		{in: "", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := parseRemoteURL(tt.in)

			if tt.wantErr {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseRemoteURL_Errors(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		secrets []string
	}{
		{name: "ssh host alias", in: "gh-work:ksysoev/muster.git"},
		{name: "token in https URL", in: "https://ghp_secret123@gitlab.com/ksysoev/muster.git", secrets: []string{"ghp_secret123"}},
		//nolint:gosec // G101: fake credentials, the test checks they are removed
		{name: "user and password", in: "https://user:hunter2@github.com/ksysoev", secrets: []string{"user", "hunter2"}},
		//nolint:gosec // G101: fake credentials, the test checks they are removed
		{name: "ssh with password", in: "ssh://git:hunter2@gitlab.com/ksysoev/muster.git", secrets: []string{"hunter2"}},
		{name: "bad URL with token", in: "https://tok%zz@github.com/x", secrets: []string{"tok%zz"}},
		{name: "token with slash", in: "https://user:to/ken@gitlab.com/o/r.git", secrets: []string{"user", "to/ken", "ken"}},
		{name: "token with question mark", in: "https://to?ken@gitlab.com/o/r.git", secrets: []string{"to?ken", "ken"}},
		{name: "token with hash", in: "https://to#ken@gitlab.com/o/r.git", secrets: []string{"to#ken", "ken"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseRemoteURL(tt.in)
			require.Error(t, err)

			assert.Contains(t, err.Error(), "pass the repository as owner/repo")

			for _, secret := range tt.secrets {
				assert.NotContains(t, err.Error(), secret)
			}
		})
	}
}

func TestStripUserinfo(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "https://github.com/o/r.git", want: "https://github.com/o/r.git"},
		{in: "https://tok@github.com/o/r.git", want: "https://github.com/o/r.git"},
		{in: "https://u:p@ss@github.com/o/r", want: "https://github.com/o/r"},
		{in: "ssh://git@github.com:22/o/r.git", want: "ssh://github.com:22/o/r.git"},
		{in: "https://github.com/o/r@v1", want: "https://v1"},
		{in: "https://u:p/ss@github.com/o/r", want: "https://github.com/o/r"},
		{in: "https://tok?en@github.com/o/r", want: "https://github.com/o/r"},
		{in: "https://tok#en@github.com/o/r", want: "https://github.com/o/r"},
		{in: "https://u:p@github.com", want: "https://github.com"}, //nolint:gosec // G101: fake credentials, the test checks they are removed
		{in: "git@github.com:o/r.git", want: "git@github.com:o/r.git"},
	}

	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, stripUserinfo(tt.in))
		})
	}
}

func TestStatus_HelpDocumentsOptions(t *testing.T) {
	out, err := statusCmd(t, "--help")

	require.NoError(t, err)

	for _, want := range []string{"--milestone", "owner/repo", "MUSTER_MILESTONE", "origin remote"} {
		assert.Contains(t, out, want)
	}
}
