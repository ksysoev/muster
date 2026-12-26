package claude

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// committedRepo returns a repository with files that are committed and some that are not.
func committedRepo(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	run := func(args ...string) {
		args = append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)
		require.NoError(t, git(t.Context(), dir, args...))
	}

	writeFile(t, "package main", dir, "cmd", "main.go")
	writeFile(t, ".env", dir, ".gitignore")
	writeFile(t, strings.Repeat("x", maxExported+1), dir, "large.bin")
	require.NoError(t, os.Symlink("/etc/hosts", filepath.Join(dir, "link")))
	run("init", "--quiet")
	run("add", ".")
	run("commit", "--quiet", "-m", "first")
	writeFile(t, "TOKEN=secret", dir, ".env")
	writeFile(t, "draft", dir, "untracked.txt")

	return dir
}

func TestExportCommitted(t *testing.T) {
	dir, dest := committedRepo(t), filepath.Join(t.TempDir(), "repo")
	exported := func() []string {
		require.NoError(t, exportCommitted(t.Context(), dir, dest))

		var names []string

		require.NoError(t, filepath.WalkDir(dest, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				names = append(names, strings.TrimPrefix(path, dest+"/"))
			}

			return err
		}))

		return names
	}

	assert.Equal(t, []string{".gitignore", "cmd/main.go"}, exported(), "nothing that is not committed, no link, no large file")
	assert.NoFileExists(t, dest+".tar")

	// What is not on the default branch of origin is not known to others.
	require.NoError(t, git(t.Context(), dir, "update-ref", "refs/remotes/origin/main", "HEAD"))
	require.NoError(t, git(t.Context(), dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main"))
	writeFile(t, "package main", dir, "cmd", "new.go")
	require.NoError(t, git(t.Context(), dir, "add", "cmd"))
	require.NoError(t, git(t.Context(), dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
		"commit", "--quiet", "-m", "second"))
	assert.Equal(t, []string{".gitignore", "cmd/main.go"}, exported())

	require.Error(t, exportCommitted(t.Context(), t.TempDir(), dest), "no repository")
}

func TestAdvisor_Triage(t *testing.T) {
	repo, work := committedRepo(t), filepath.Join(t.TempDir(), "triage")
	facts, export := filepath.Join(work, "facts"), filepath.Join(work, "repo")
	runner := NewMockRunner(t)

	var args []string

	runner.EXPECT().Run(mock.Anything, export, mock.Anything).RunAndReturn(func(ctx context.Context, _ string, a ...string) (Output, error) {
		_, limited := ctx.Deadline()
		assert.True(t, limited, "the session has a time limit")
		assert.FileExists(t, filepath.Join(facts, "triage.md"))
		assert.FileExists(t, filepath.Join(export, "cmd", "main.go"))
		assert.NoFileExists(t, filepath.Join(export, ".env"))

		args = a

		return Output{Stdout: []byte(`{"type":"result","subtype":"success","is_error":false,
			"result":"{\"verdicts\":[{\"issue\":7,\"verdict\":\"accept\",\"reason\":\"A bug.\"}]}"}`)}, nil
	}).Once()

	verdicts, err := NewAdvisor(runner, repo, "/s/triage/SKILL.md", work).
		Triage(t.Context(), core.RunTriage{Repo: "o/r", Tasks: []core.TriageTask{{Issue: 7}}}, &core.TriageFacts{})
	require.NoError(t, err)
	assert.Equal(t, []core.TriageVerdict{{Issue: 7, Decision: core.TriageAccept, Reason: "A bug."}}, verdicts)

	assert.NoDirExists(t, export, "it is only there for the session")

	resolved, err := filepath.EvalSymlinks(facts)
	require.NoError(t, err)
	require.Equal(t, "-p", args[0])
	assert.Contains(t, args[1], "`/s/triage/SKILL.md`")
	assert.Equal(t, []string{
		"--output-format", "json", "--no-session-persistence", "--restricted", "--strict-mcp-config", "--permission-mode", "dontAsk",
		"--tools=Read,Grep,Glob", "--disallowedTools=mcp__*", "--add-dir=" + resolved, "--add-dir=/s/triage",
	}, args[2:], "it can only read")
}

func TestAdvisor_Triage_Fails(t *testing.T) {
	repo := committedRepo(t)
	exit := &CommandError{Args: []string{"-p"}, ExitCode: 1, Message: "boom"}

	tests := []struct {
		err    error
		wantIs error
		name   string
		out    string
		want   string
	}{
		{name: "the session says so", out: `{"is_error":true,"result":"Usage limit"}`, wantIs: errTriageSession, want: "Usage limit"},
		{
			name: "with an exit status", out: `{"is_error":true,"subtype":"error_max_turns"}`, err: exit,
			wantIs: errTriageSession, want: "error_max_turns",
		},
		{name: "without a reason", out: `{"is_error":true}`, wantIs: errTriageSession, want: "it gave no reason"},
		{name: "no output", err: exit, wantIs: exit, want: "boom"},
		{name: "not installed", err: ErrNotFound, wantIs: ErrNotFound},
		{name: "too slow", err: context.DeadlineExceeded, wantIs: context.DeadlineExceeded},
		{name: "not JSON", out: "hello", want: "unexpected output of claude -p"},
		{name: "no verdicts", out: `{"result":"I cannot."}`, wantIs: workfiles.ErrNoVerdicts},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := NewMockRunner(t)
			runner.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).Return(Output{Stdout: []byte(tt.out)}, tt.err).Once()

			_, err := NewAdvisor(runner, repo, "/s/SKILL.md", filepath.Join(t.TempDir(), "triage")).
				Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})
			require.ErrorContains(t, err, tt.want)

			if tt.wantIs != nil {
				require.ErrorIs(t, err, tt.wantIs)
			}
		})
	}
}

func TestAdvisor_Triage_NoFacts(t *testing.T) {
	_, err := NewAdvisor(NewMockRunner(t), "/src/r", "/s/SKILL.md", "/dev/null/"+strings.Repeat("x", 3)).
		Triage(t.Context(), core.RunTriage{}, &core.TriageFacts{})
	require.Error(t, err, "no session starts without the facts")

	_, err = NewAdvisor(NewMockRunner(t), t.TempDir(), "/s/SKILL.md", t.TempDir()).
		Triage(t.Context(), core.RunTriage{}, &core.TriageFacts{})
	require.ErrorContains(t, err, "failed to export the committed files", "and none without the files of the repository")
}
