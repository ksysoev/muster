package kiro

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/proc"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

const (
	// triageTimeout limits a triage session.
	triageTimeout = 20 * time.Minute
	// triageAgent is the name of the Kiro agent that a triage session runs as.
	triageAgent = "muster-triage"
	// homeEnv is the variable that tells kiro-cli where its settings, agents and sessions are, instead of ~/.kiro.
	homeEnv = "KIRO_HOME"
)

// errTriageSession is wrapped by the error for a triage session that Kiro itself says failed.
var errTriageSession = errors.New("the triage session failed")

var _ core.Advisor = (*Advisor)(nil)

// SessionRunner runs one session of kiro-cli to its end.
type SessionRunner interface {
	// RunSession runs kiro-cli with args in the directory dir, with the variables env, as NAME=value, in addition to those
	// of muster, and waits for it. The output is returned on error as well. It returns an error wrapping ErrNotFound when
	// kiro-cli is not installed, and a *CommandError when it exits with a non-zero status.
	RunSession(ctx context.Context, dir string, args, env []string) (Output, error)
}

// Advisor judges issues with a non-interactive session of Kiro CLI that can only read. It implements core.Advisor.
type Advisor struct {
	runner SessionRunner
	// dir is the main checkout of the repository.
	dir string
	// skill is what a triage follows.
	skill workfiles.Skill
	// work is the directory for the files of a triage.
	work string
}

// NewAdvisor returns an Advisor that runs kiro-cli through runner for the repository with the main checkout dir. A
// triage follows skill. The directory work is muster's own: everything that the session may read
// is written to session in it, and kiro has the settings of Kiro CLI while the session runs.
func NewAdvisor(runner SessionRunner, dir string, skill workfiles.Skill, work string) *Advisor {
	return &Advisor{runner: runner, dir: dir, skill: skill, work: work}
}

// Triage has one session judge the issues of cmd and returns its verdicts. It has no job directory and runs in no
// worktree, so it is never taken for a worker. It returns an error wrapping ErrNotFound when kiro-cli is not installed,
// ErrNoSkill when the installed skill is gone, context.DeadlineExceeded when the session takes longer than 20 minutes and
// workfiles.ErrNoVerdicts when its answer cannot be read.
//
// The session never sees the checkout itself. What it reads may tell it to publish what it finds, and a checkout has
// files that nobody may see, such as those that git ignores.
//
//nolint:gocritic // hugeParam: the signature is core.Advisor's
func (a *Advisor) Triage(ctx context.Context, cmd core.RunTriage, facts *core.TriageFacts) ([]core.TriageVerdict, error) {
	ctx, cancel := context.WithTimeout(ctx, triageTimeout)
	defer cancel()

	session, err := makeEmpty(filepath.Join(a.work, "session"))
	if err != nil {
		return nil, err
	}

	home, err := makeEmpty(filepath.Join(a.work, "kiro"))
	if err != nil {
		return nil, err
	}

	repo := filepath.Join(session, "repo")

	defer removeAll(repo, home)

	factsDir, err := workfiles.WriteFacts(filepath.Join(session, "facts"), &cmd, facts)
	if err != nil {
		return nil, err
	}

	commit, err := workfiles.ExportCommitted(ctx, git, a.dir, repo)
	if err != nil {
		return nil, err
	}

	skill, err := a.skillFor(session)
	if errors.Is(err, ErrNoSkill) {
		skill, err = a.committedSkill(ctx, repo, commit)
	}

	if err != nil {
		return nil, err
	}

	if err := writeTriageAgent(home); err != nil {
		return nil, err
	}

	out, runErr := a.runner.RunSession(ctx, session, triageArgs(workfiles.TriagePrompt(skill, factsDir, repo)), []string{homeEnv + "=" + home})

	answer, err := readAnswer(&out, runErr)
	if err != nil {
		return nil, err
	}

	return workfiles.ParseVerdicts(answer)
}

// triageArgs returns the arguments of a session that does what prompt says as the agent of writeTriageAgent. No tool is
// trusted: one that is trusted may be used on any path, and what the agent may read needs no trust. The engine is named
// because kiro-cli chooses another one for a chat like this, which does not know the permissions of the agent.
func triageArgs(prompt string) []string {
	return []string{
		chatCommand, noInteractive, "--agent-engine=v3", outputFormat, streamJSON, "--agent", triageAgent, "--trust-tools=", prompt,
	}
}

// permissionRule is a rule of a Kiro agent.
type permissionRule struct {
	Capability string   `json:"capability"`
	Effect     string   `json:"effect"`
	Match      []string `json:"match"`
}

// agentPermissions are the rules of a Kiro agent.
type agentPermissions struct {
	Rules []permissionRule `json:"rules"`
}

// agentConfig is the file of a Kiro agent.
type agentConfig struct {
	Name           string           `json:"name"`
	Description    string           `json:"description"`
	Tools          []string         `json:"tools"`
	Permissions    agentPermissions `json:"permissions"`
	IncludeMCPJSON bool             `json:"includeMcpJson"`
}

// writeTriageAgent writes the agent of a triage session to home, the directory for the settings of Kiro CLI. It has the
// tools that read files and no others, no shell, no web and no other agents, and it may read what is in the current
// directory. Anything else would have to be approved, and is denied, as nobody can be asked. The skills of the user are
// denied by a rule, as Kiro tells a session the names of those that it could ask for, and what it writes is published.
func writeTriageAgent(home string) error {
	data, err := json.Marshal(agentConfig{
		Name:        triageAgent,
		Description: "Judges new issues for muster. It can only read.",
		Tools:       []string{"read_file", "list_directory", "file_search", "grep_search"},
		Permissions: agentPermissions{Rules: []permissionRule{
			{Capability: "fs_read", Match: []string{"./**"}, Effect: "allow"},
			{Capability: "skill", Match: []string{"*"}, Effect: "deny"},
		}},
	})
	if err != nil {
		return fmt.Errorf("failed to encode the agent of the triage: %w", err)
	}

	dir := filepath.Join(home, "agents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("failed to make the directory for the agent of the triage: %w", err)
	}

	if err := os.WriteFile(filepath.Join(dir, triageAgent+".json"), data, 0o600); err != nil {
		return fmt.Errorf("failed to write the agent of the triage: %w", err)
	}

	return nil
}

// skillFor returns the path of the skill file for a session in the directory session, which can read nothing outside of it
// and knows no installed skills. A file, and an installed skill of the user, is copied there. It returns an error wrapping
// ErrNoSkill when an installed skill is not the user's, see committedSkill.
func (a *Advisor) skillFor(session string) (string, error) {
	file := a.skill.File

	if a.skill.Name != "" {
		roots, err := userSkillRoots()
		if err != nil {
			return "", err
		}

		if file = findSkill(roots, a.skill.Name); file == "" {
			return "", fmt.Errorf("%w: %s is not the user's", ErrNoSkill, a.skill.Name)
		}
	}

	return workfiles.CopySkill(file, a.dir, filepath.Join(session, "skill"))
}

// committedSkill returns the path of the file of the installed skill in repo, which has the files of commit, that of the
// default branch of origin. They are there without links, so the path is that of what the links lead to, see
// exportedSkill. It returns an error wrapping ErrNoSkill when the skill is not there.
func (a *Advisor) committedSkill(ctx context.Context, repo, commit string) (string, error) {
	call := func(ctx context.Context, args ...string) (string, error) {
		out, err := git(ctx, a.dir, nil, args...)

		return string(out), err
	}

	errs := []error{fmt.Errorf("%w: %s is neither the user's nor on the default branch of origin", ErrNoSkill, a.skill.Name)}

	for _, root := range repoSkillRoots() {
		found, err := committedFile(ctx, call, commit, root+"/"+a.skill.Name+"/"+workfiles.SkillFile)
		if err != nil {
			if !errors.Is(err, errNotCommitted) {
				errs = append(errs, err)
			}

			continue
		}

		file, err := exportedSkill(repo, found)
		if err != nil {
			errs = append(errs, err)

			continue
		}

		return file, nil
	}

	return "", errors.Join(errs...)
}

// exportedSkill returns the path of the skill file that is at found in repo. One that is a link to another directory is
// written where the link is, as the skill may have more files there. The links themselves are not in repo.
func exportedSkill(repo string, found committedPath) (string, error) {
	root, err := os.OpenRoot(repo)
	if err != nil {
		return "", fmt.Errorf("failed to open the export of the repository: %w", err)
	}

	defer func() { _ = root.Close() }()

	file, dir := filepath.FromSlash(found.file), filepath.FromSlash(found.dir)

	data, err := root.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("the skill was not exported: %w", err)
	}

	if path.Dir(found.file) == found.dir {
		return filepath.Join(repo, file), nil
	}

	if err := root.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("failed to make the directory of the skill: %w", err)
	}

	file = filepath.Join(dir, workfiles.SkillFile)
	if err := root.WriteFile(file, data, 0o600); err != nil {
		return "", fmt.Errorf("failed to write the skill: %w", err)
	}

	return filepath.Join(repo, file), nil
}

// CheckSkill returns an error when no session could be given the skill, although it is there: when it is too large, or when
// the session would see the checkout with it. An installed skill that is not the user's is no error, see Runtime.CheckSkill.
func (a *Advisor) CheckSkill() error {
	session := filepath.Join(a.work, "session")

	_, err := a.skillFor(session)
	if errors.Is(err, ErrNoSkill) {
		err = nil
	}

	return errors.Join(err, os.RemoveAll(filepath.Join(session, "skill")))
}

// makeEmpty makes the directory dir anew and returns its path without symbolic links, as Kiro compares paths with their
// links resolved.
func makeEmpty(dir string) (string, error) {
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("failed to remove the files of an earlier triage: %w", err)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("failed to make a directory for the triage: %w", err)
	}

	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("failed to resolve a directory for the triage: %w", err)
	}

	return resolved, nil
}

// removeAll removes the directories dirs of a triage that is over.
func removeAll(dirs ...string) {
	for _, dir := range dirs {
		if err := os.RemoveAll(dir); err != nil {
			slog.Warn("Files of the triage not removed", slog.String("directory", dir), slog.Any("error", err))
		}
	}
}

// readAnswer returns the last message of a session that wrote out and ended with runErr. Kiro tells why a session failed
// in the last event of its stream, whatever its exit status is.
func readAnswer(out *Output, runErr error) (string, error) {
	var cmdErr *CommandError
	if runErr != nil && !errors.As(runErr, &cmdErr) {
		return "", runErr
	}

	end, _ := lastEvent(out.Stdout)
	finished := end.Type == eventRunFinished

	switch {
	case finished && end.Data.Status == statusSuccess && runErr == nil:
		return end.Data.FinalText, nil
	case finished && end.Data.Status != statusSuccess, end.Type == eventRunError:
		why := cmp.Or(end.Data.Message, end.Data.FinalText, end.Data.StopReason, end.Data.Status, "it gave no reason")

		return "", fmt.Errorf("%w: %s", errTriageSession, shorten(strings.TrimSpace(why), maxWhy))
	case runErr != nil:
		return "", runErr
	default:
		return "", fmt.Errorf("%w: its stream ended before it finished", errTriageSession)
	}
}

// git runs git with args in the directory dir and returns its standard output. stdin is what it reads. A call takes at most
// two minutes, also when ctx has more time.
func git(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, defaultCallTimeout)
	defer cancel()

	out, f := proc.Run(ctx, proc.Command{Path: "git", Dir: dir, Args: args, Stdin: stdin, Group: proc.GroupOwn})
	if f == nil {
		return out.Stdout, nil
	}

	return nil, fmt.Errorf("git %s: %w: %s", args[0], cmp.Or(f.CtxErr, f.Err), strings.TrimSpace(string(out.Stderr)))
}
