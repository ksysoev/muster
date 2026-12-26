package claude

import (
	"context"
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

// runGit runs git with args in dir, as an author of its own.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()

	identity := []string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}
	_, err := git(t.Context(), dir, nil, append(identity, args...)...)
	require.NoError(t, err)
}

// committedRepo returns a clone with a file that is on origin's default branch and one that is not.
func committedRepo(t *testing.T) string {
	t.Helper()

	origin, dir := t.TempDir(), t.TempDir()

	runGit(t, origin, "init", "--quiet", "--initial-branch=trunk")
	writeFile(t, "package main\n", origin, "cmd", "main.go")
	runGit(t, origin, "add", ".")
	runGit(t, origin, "commit", "--quiet", "-m", "first")
	runGit(t, dir, "clone", "--quiet", origin, ".")
	writeFile(t, "TOKEN=secret", dir, ".env")

	return dir
}

// triageSkill writes a skill and returns it.
func triageSkill(t *testing.T) workfiles.Skill {
	t.Helper()

	dir := resolvePath(t.TempDir())
	writeFile(t, "Judge them.", dir, workfiles.SkillFile)

	return workfiles.Skill{File: filepath.Join(dir, workfiles.SkillFile)}
}

func TestAdvisor_Triage(t *testing.T) {
	skill := triageSkill(t)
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

	verdicts, err := NewAdvisor(runner, repo, "/config", skill, work).
		Triage(t.Context(), core.RunTriage{Repo: "o/r", Tasks: []core.TriageTask{{Issue: 7}}}, &core.TriageFacts{})
	require.NoError(t, err)
	assert.Equal(t, []core.TriageVerdict{{Issue: 7, Decision: core.TriageAccept, Reason: "A bug."}}, verdicts)

	assert.NoDirExists(t, export, "it is only there for the session")

	resolved, err := filepath.EvalSymlinks(facts)
	require.NoError(t, err)
	require.Equal(t, "-p", args[0])
	assert.Contains(t, args[1], "`"+skill.File+"`")
	assert.Equal(t, []string{
		"--output-format", "stream-json", "--verbose", "--no-session-persistence", "--restricted", "--strict-mcp-config",
		"--permission-mode", "dontAsk", "--tools=Read,Grep,Glob", "--disallowedTools=mcp__*",
		"--add-dir=" + resolved, "--add-dir=" + filepath.Dir(skill.File),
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
		{
			name: "a stream without a result", out: `{"type":"system","subtype":"init"}`, err: exit,
			wantIs: errTriageSession, want: "exit status 1 and no result",
		},
		{name: "a stream cut short", out: `{"type":"system","subtype":"init"}` + "\n", want: "unexpected output of claude -p: it has no result"},
		{name: "no verdicts", out: `{"result":"I cannot."}`, wantIs: workfiles.ErrNoVerdicts},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := NewMockRunner(t)
			runner.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).Return(Output{Stdout: []byte(tt.out)}, tt.err).Once()

			_, err := NewAdvisor(runner, repo, "/config", triageSkill(t), filepath.Join(t.TempDir(), "triage")).
				Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})
			require.ErrorContains(t, err, tt.want)

			if tt.wantIs != nil {
				require.ErrorIs(t, err, tt.wantIs)
			}
		})
	}
}

func TestAdvisor_Triage_NoFacts(t *testing.T) {
	_, err := NewAdvisor(NewMockRunner(t), "/src/r", "/config", triageSkill(t), "/dev/null/"+strings.Repeat("x", 3)).
		Triage(t.Context(), core.RunTriage{}, &core.TriageFacts{})
	require.Error(t, err, "no session starts without the facts")

	_, err = NewAdvisor(NewMockRunner(t), t.TempDir(), "/config", triageSkill(t), t.TempDir()).
		Triage(t.Context(), core.RunTriage{}, &core.TriageFacts{})
	require.ErrorContains(t, err, "failed to find the default branch of origin", "and none without the files of the repository")
}

// The session reads a skill of the user with the same limits as muster's own, and nothing that is next to a lone file.
func TestAdvisor_Triage_ChosenSkill(t *testing.T) {
	repo := committedRepo(t)

	config, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	writeFile(t, "Installed.", config, "skills", "mine", "SKILL.md")
	writeFile(t, "Alone.", config, "notes", "prompt.md")
	writeFile(t, "secret", config, "notes", "private.md")

	tests := []struct {
		name  string
		skill workfiles.Skill
		dir   string // of the file that the session reads, the copy when it is empty
		file  string
		want  string
	}{
		{
			name: "installed", skill: workfiles.Skill{Name: "mine"}, dir: filepath.Join(config, "skills", "mine"), file: "SKILL.md",
			want: "Installed.",
		},
		{name: "file", skill: workfiles.Skill{File: filepath.Join(config, "notes", "prompt.md")}, file: "prompt.md", want: "Alone."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			work, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)

			dir := tt.dir
			if dir == "" {
				dir = filepath.Join(work, "skill")
			}

			runner := NewMockRunner(t)
			runner.EXPECT().Run(mock.Anything, filepath.Join(work, "repo"), mock.Anything).
				RunAndReturn(func(_ context.Context, _ string, args ...string) (Output, error) {
					assert.Contains(t, args[1], "Read the file `"+filepath.Join(dir, tt.file)+"` and follow it")
					assert.Contains(t, args[1], "There are no other verdicts")
					assert.Equal(t, []string{
						"--output-format", "stream-json", "--verbose", "--no-session-persistence", "--restricted", "--strict-mcp-config",
						"--permission-mode", "dontAsk", "--tools=Read,Grep,Glob", "--disallowedTools=mcp__*",
						"--add-dir=" + filepath.Join(work, "facts"), "--add-dir=" + dir,
					}, args[2:])
					data, err := os.ReadFile(filepath.Join(dir, tt.file))
					require.NoError(t, err)
					assert.Equal(t, tt.want, string(data))
					assert.NoFileExists(t, filepath.Join(dir, "private.md"))

					return Output{Stdout: []byte(`{"result":"{\"verdicts\":[]}"}`)}, nil
				}).Once()

			_, err = NewAdvisor(runner, repo, config, tt.skill, work).
				Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})
			require.NoError(t, err)
			assert.NoDirExists(t, filepath.Join(work, "skill"), "a copy is only there for the session")
		})
	}

	_, err = NewAdvisor(NewMockRunner(t), repo, config, workfiles.Skill{Name: "gone"}, t.TempDir()).
		Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})
	require.ErrorIs(t, err, ErrNoSkill, "removed after the run began")

	_, err = NewAdvisor(NewMockRunner(t), repo, config, workfiles.Skill{File: filepath.Join(config, "gone.md")}, t.TempDir()).
		Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})
	require.ErrorIs(t, err, os.ErrNotExist)
}

// CLAUDE_CONFIG_DIR may be a relative path, and the session does not run in the directory that it is meant from.
func TestAdvisor_skillFor_RelativeConfigDir(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	t.Chdir(dir)
	writeFile(t, "x", dir, "config", "skills", "mine", "SKILL.md")

	a := NewAdvisor(NewMockRunner(t), t.TempDir(), "config", workfiles.Skill{Name: "mine"}, t.TempDir())
	got, err := a.skillFor(filepath.Join(a.work, "skill"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "config", "skills", "mine", "SKILL.md"), got)
}
