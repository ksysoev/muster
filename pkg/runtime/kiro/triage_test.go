package kiro

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// verdictStream is the stream of a session that was denied a tool and gave a verdict all the same.
const verdictStream = `{"type":"runStarted","data":{"engine":"v3"}}
{"type":"sessionUpdate","data":{"sessionId":"sess_1","update":{"sessionUpdate":"tool_call_update","status":"failed"}}}
{"type":"runFinished","data":{"sessionId":"sess_1","status":"success","stopReason":"end_turn",` +
	`"finalText":"Judged.\n{\"verdicts\":[{\"issue\":7,\"verdict\":\"accept\",\"reason\":\"A bug.\"}]}"}}
`

// triageSkill writes a skill and returns it.
func triageSkill(t *testing.T) workfiles.Skill {
	t.Helper()

	file := filepath.Join(t.TempDir(), "triage-issues-abc", workfiles.SkillFile)
	writeFile(t, "Judge them.\n", file)

	return workfiles.Skill{File: file}
}

func TestAdvisor_Triage(t *testing.T) {
	repo, work := newTestRepo(t), filepath.Join(resolved(t, t.TempDir()), "triage")
	writeFile(t, "TOKEN=secret", repo.dir, ".env")
	writeFile(t, "left", work, "session", ".kiro", "steering", "old.md")

	session, home := filepath.Join(work, "session"), filepath.Join(work, "kiro")
	runner := NewMockSessionRunner(t)

	var args []string

	runner.EXPECT().RunSession(mock.Anything, session, mock.Anything, []string{"KIRO_HOME=" + home}).
		RunAndReturn(func(ctx context.Context, _ string, a, _ []string) (Output, error) {
			_, limited := ctx.Deadline()
			assert.True(t, limited, "the session has a time limit")
			assert.FileExists(t, filepath.Join(session, "facts", "triage.md"))
			assert.Equal(t, "Judge them.\n", readOr(filepath.Join(session, "skill", "SKILL.md")), "the skill is unchanged")
			assert.DirExists(t, filepath.Join(session, "repo"))
			assert.NoFileExists(t, filepath.Join(session, "repo", ".env"))
			assert.NoDirExists(t, filepath.Join(session, ".kiro"), "nothing is left of an earlier session")

			var agent map[string]any

			require.NoError(t, json.Unmarshal([]byte(readOr(filepath.Join(home, "agents", "muster-triage.json"))), &agent))
			assert.Equal(t, []any{"read_file", "list_directory", "file_search", "grep_search"}, agent["tools"])
			assert.Equal(t, false, agent["includeMcpJson"])
			assert.Equal(t, map[string]any{"rules": []any{
				map[string]any{"capability": "fs_read", "match": []any{"./**"}, "effect": "allow"},
				map[string]any{"capability": "skill", "match": []any{"*"}, "effect": "deny"},
			}}, agent["permissions"], "it can read its own directory only, and is not told the skills of the user")

			args = a

			return Output{Stdout: []byte(verdictStream)}, nil
		}).Once()

	verdicts, err := NewAdvisor(runner, repo.dir, triageSkill(t), work).
		Triage(t.Context(), core.RunTriage{Repo: "o/r", Tasks: []core.TriageTask{{Issue: 7}}}, &core.TriageFacts{})
	require.NoError(t, err)
	assert.Equal(t, []core.TriageVerdict{{Issue: 7, Decision: core.TriageAccept, Reason: "A bug."}}, verdicts)

	assert.NoDirExists(t, filepath.Join(session, "repo"), "it is only there for the session")
	assert.NoDirExists(t, home, "nothing of the session is left")

	last := len(args) - 1
	assert.Equal(t, []string{
		"chat", "--no-interactive", "--agent-engine=v3", "--output-format", "stream-json", "--agent", "muster-triage", "--trust-tools=",
	}, args[:last])
	assert.Equal(t, workfiles.TriagePrompt(filepath.Join(session, "skill", "SKILL.md"), filepath.Join(session, "facts"),
		filepath.Join(session, "repo")), args[last])
}

func TestAdvisor_Triage_Fails(t *testing.T) {
	repo := newTestRepo(t)
	exit := &CommandError{Name: kiroCLI, Args: []string{"chat"}, ExitCode: 1, Message: "boom"}

	tests := []struct {
		err    error
		wantIs error
		name   string
		out    string
		want   string
	}{
		{
			name: "the session cannot start", out: `{"type":"runError","data":{"sessionId":null,"message":"Mode not found"}}`, err: exit,
			wantIs: errTriageSession, want: "Mode not found",
		},
		{
			name: "the turn fails", out: `{"type":"runFinished","data":{"status":"error","stopReason":"refusal"}}`,
			wantIs: errTriageSession, want: "refusal",
		},
		{name: "without a reason", out: `{"type":"runError","data":{}}`, wantIs: errTriageSession, want: "it gave no reason"},
		{name: "cut short", out: `{"type":"runStarted","data":{}}`, wantIs: errTriageSession, want: "ended before it finished"},
		{name: "no output", err: exit, wantIs: exit, want: "boom"},
		{name: "exit status after an answer", out: verdictStream, err: exit, wantIs: exit, want: "boom"},
		{name: "not installed", err: ErrNotFound, wantIs: ErrNotFound},
		{name: "too slow", out: verdictStream, err: context.DeadlineExceeded, wantIs: context.DeadlineExceeded},
		{
			name: "no verdicts", out: `{"type":"runFinished","data":{"status":"success","finalText":"I was denied a tool."}}`,
			wantIs: workfiles.ErrNoVerdicts,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := NewMockSessionRunner(t)
			runner.EXPECT().RunSession(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return(Output{Stdout: []byte(tt.out)}, tt.err).Once()

			_, err := NewAdvisor(runner, repo.dir, triageSkill(t), filepath.Join(t.TempDir(), "triage")).
				Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})
			require.ErrorIs(t, err, tt.wantIs)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// Without everything that the session is to read, none is started.
func TestAdvisor_Triage_NotPrepared(t *testing.T) {
	repo := newTestRepo(t)

	for name, a := range map[string]*Advisor{
		"no directory":  NewAdvisor(NewMockSessionRunner(t), repo.dir, triageSkill(t), "/dev/null/x"),
		"no repository": NewAdvisor(NewMockSessionRunner(t), t.TempDir(), triageSkill(t), t.TempDir()),
		"no skill":      NewAdvisor(NewMockSessionRunner(t), repo.dir, workfiles.Skill{File: "/dev/null/SKILL.md"}, t.TempDir()),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := a.Triage(t.Context(), core.RunTriage{}, &core.TriageFacts{})
			require.Error(t, err)
		})
	}
}

// A session that takes too long is stopped, and the variables reach kiro-cli.
func TestExecRunner_RunSession(t *testing.T) {
	script := filepath.Join(t.TempDir(), kiroCLI)
	writeFile(t, "#!/bin/sh\necho \"$KIRO_HOME $HOME $1\"\nif [ \"$1\" = slow ]; then exec sleep 30; fi\n", script)
	require.NoError(t, os.Chmod(script, 0o700))
	t.Setenv("KIRO_HOME", "/of/the/user")
	t.Setenv("HOME", "/home/user")

	r := ExecRunner{Path: script}

	out, err := r.RunSession(t.Context(), "", []string{"chat"}, []string{"KIRO_HOME=/k"})
	require.NoError(t, err)
	assert.Equal(t, "/k /home/user chat\n", string(out.Stdout))

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	_, err = r.RunSession(ctx, "", []string{"slow"}, nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// A triage session that runs is not the kiro-cli of a worker, also not for the cleanup.
func TestProcesses_TriageIsNoWorker(t *testing.T) {
	const git, state = "/r/.git/muster/kiro/issue-7", "/state/runs/r/triage/session"

	prompt := workfiles.TriagePrompt(state+"/skill/SKILL.md", state+"/facts", state+"/repo")
	procs := processes{listed: true, list: []process{{pid: 1, cwd: state, command: "/bin/kiro-cli chat --agent muster-triage " + prompt}}}

	_, running := procs.kiro(git, "/r/.muster/worktrees/issue-7", &job{SessionID: "sess_1"})
	assert.False(t, running)

	_, unknown := procs.unknownCwd()
	assert.False(t, unknown)
}

// The session gets the skill that the user chose in its own directory, with the limits that it has for muster's own.
func TestAdvisor_Triage_ChosenSkill(t *testing.T) {
	repo, home, files := newTestRepo(t), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	writeFile(t, "The user's.", home, ".agents", "skills", "mine", workfiles.SkillFile)
	writeFile(t, "A guide.", home, ".agents", "skills", "mine", "guide.md")
	writeFile(t, "The team's.", repo.dir, ".kiro", "skills", "team", workfiles.SkillFile)
	writeFile(t, "Linked.", repo.dir, "shared", "linked", workfiles.SkillFile)
	linkFile(t, repo.dir, ".kiro/skills/linked", "../../shared/linked")
	writeFile(t, "A prompt.", repo.dir, "prompts", "triage.md")
	writeFile(t, "Its guide.", repo.dir, "shared", "prompt", "guide.md")
	linkFile(t, repo.dir, "shared/prompt/SKILL.md", "../../prompts/triage.md")
	linkFile(t, repo.dir, ".kiro/skills/prompt", "../../shared/prompt")
	linkFile(t, repo.dir, ".kiro/skills/broken", "../../shared/gone")
	gitIn(t, repo.dir, "add", ".")
	gitIn(t, repo.dir, "commit", "-q", "-m", "skill")
	gitIn(t, repo.dir, "push", "-q", "origin", "main")
	writeFile(t, "Local.", repo.dir, ".kiro", "skills", "local", workfiles.SkillFile)
	writeFile(t, "Alone.", files, "prompt.md")
	writeFile(t, "secret", files, "private.md")

	tests := []struct {
		name  string
		skill workfiles.Skill
		file  string // in the directory of the session
		want  string
	}{
		{name: "installed for the user", skill: workfiles.Skill{Name: "mine"}, file: "skill/SKILL.md", want: "The user's."},
		{name: "in the repository", skill: workfiles.Skill{Name: "team"}, file: "repo/.kiro/skills/team/SKILL.md", want: "The team's."},
		{name: "linked in the repository", skill: workfiles.Skill{Name: "linked"}, file: "repo/shared/linked/SKILL.md", want: "Linked."},
		{name: "linked file", skill: workfiles.Skill{Name: "prompt"}, file: "repo/shared/prompt/SKILL.md", want: "A prompt."},
		{name: "file", skill: workfiles.Skill{File: filepath.Join(files, "prompt.md")}, file: "skill/prompt.md", want: "Alone."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			work := resolved(t, t.TempDir())
			session := filepath.Join(work, "session")
			runner := NewMockSessionRunner(t)

			runner.EXPECT().RunSession(mock.Anything, session, mock.Anything, mock.Anything).
				RunAndReturn(func(_ context.Context, _ string, args, _ []string) (Output, error) {
					file := filepath.Join(session, filepath.FromSlash(tt.file))
					assert.Equal(t, triageArgs(workfiles.TriagePrompt(file, filepath.Join(session, "facts"), filepath.Join(session, "repo"))), args)
					assert.Equal(t, tt.want, readOr(file))
					assert.NoFileExists(t, filepath.Join(session, "skill", "private.md"))

					if tt.skill.Name == "mine" || tt.skill.Name == "prompt" {
						assert.FileExists(t, filepath.Join(filepath.Dir(file), "guide.md"))
					}

					return Output{Stdout: []byte(verdictStream)}, nil
				}).Once()

			a := NewAdvisor(runner, repo.dir, tt.skill, work)
			require.NoError(t, a.CheckSkill())

			_, err := a.Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})
			require.NoError(t, err)
		})
	}

	a := NewAdvisor(NewMockSessionRunner(t), repo.dir, workfiles.Skill{Name: "local"}, t.TempDir())
	require.NoError(t, a.CheckSkill(), "the check of the runtime finds it")

	_, err := a.Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})
	require.ErrorIs(t, err, ErrNoSkill, "it is not on the default branch")

	_, err = NewAdvisor(NewMockSessionRunner(t), repo.dir, workfiles.Skill{Name: "broken"}, t.TempDir()).
		Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})
	require.ErrorIs(t, err, ErrNoSkill)
	require.ErrorContains(t, err, `the link ".kiro/skills/broken" leads to "../../shared/gone"`)

	// The skill is looked up in the commit that was exported, also when origin had to be asked which one that is.
	gitIn(t, repo.dir, "remote", "set-head", "origin", "--delete")

	runner := NewMockSessionRunner(t)
	runner.EXPECT().RunSession(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(Output{Stdout: []byte(verdictStream)}, nil).Once()

	_, err = NewAdvisor(runner, repo.dir, workfiles.Skill{Name: "linked"}, t.TempDir()).
		Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})
	require.NoError(t, err)

	writeFile(t, "x", repo.dir, workfiles.SkillFile)
	require.Error(t, NewAdvisor(nil, repo.dir, workfiles.Skill{File: filepath.Join(repo.dir, workfiles.SkillFile)}, t.TempDir()).CheckSkill(),
		"the session would see the checkout")
}
