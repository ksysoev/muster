package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/proc"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// triageTimeout limits a triage session.
const triageTimeout = 20 * time.Minute

// errTriageSession is wrapped by the error for a triage session that Claude Code itself says failed.
var errTriageSession = errors.New("the triage session failed")

var _ core.Advisor = (*Advisor)(nil)

// Advisor judges issues with a non-interactive session of Claude Code that can only read. It implements core.Advisor.
type Advisor struct {
	runner Runner
	// dir is the main checkout of the repository.
	dir string
	// skill is the path of the file of the skill that a triage follows.
	skill string
	// work is the directory for the files that a triage reads.
	work string
}

// NewAdvisor returns an Advisor that runs claude through runner for the repository with the main checkout dir. A triage
// follows the skill in the file skill. What it reads is written to the directory work, which is muster's own: the facts
// that muster knows to facts, and the committed files of the repository to repo while the session runs.
func NewAdvisor(runner Runner, dir, skill, work string) *Advisor {
	return &Advisor{runner: runner, dir: dir, skill: skill, work: work}
}

// Triage has one session judge the issues of cmd and returns its verdicts. It is no background session, so it is never
// listed among the workers. It returns an error wrapping ErrNotFound when claude is not installed,
// context.DeadlineExceeded when the session takes longer than 20 minutes and workfiles.ErrNoVerdicts when its answer
// cannot be read.
//
// The session never sees the checkout itself. What it reads may tell it to publish what it finds, and a checkout has
// files that nobody may see, such as those that git ignores.
//
//nolint:gocritic // hugeParam: the signature is core.Advisor's
func (a *Advisor) Triage(ctx context.Context, cmd core.RunTriage, facts *core.TriageFacts) ([]core.TriageVerdict, error) {
	dir, err := workfiles.WriteFacts(filepath.Join(a.work, "facts"), &cmd, facts)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, triageTimeout)
	defer cancel()

	repo := filepath.Join(a.work, "repo")

	defer func() {
		if err := os.RemoveAll(repo); err != nil {
			slog.Warn("Export of the repository not removed", slog.Any("error", err))
		}
	}()

	if err := workfiles.ExportCommitted(ctx, git, a.dir, repo); err != nil {
		return nil, err
	}

	out, runErr := a.runner.Run(ctx, repo, a.args(dir)...)

	answer, err := readAnswer(&out, runErr)
	if err != nil {
		return nil, err
	}

	return workfiles.ParseVerdicts(answer)
}

// args returns the arguments of a session that reads the facts in dir. It has the tools that read files and no others,
// and --restricted keeps them inside the current directory and those named here. It also ignores the settings of the
// user and the project, so that no hook runs and no rule allows more. What is not allowed is denied, as nobody can be
// asked.
func (a *Advisor) args(dir string) []string {
	return []string{
		"-p", workfiles.TriagePrompt(a.skill, dir, ""), "--output-format", "json", "--no-session-persistence",
		"--restricted", "--strict-mcp-config", "--permission-mode", "dontAsk", "--tools=Read,Grep,Glob", "--disallowedTools=mcp__*",
		"--add-dir=" + dir, "--add-dir=" + filepath.Dir(a.skill),
	}
}

// readAnswer returns the last message of a session that wrote out and ended with runErr. claude tells why a session
// failed in its output, whatever its exit status is.
func readAnswer(out *Output, runErr error) (string, error) {
	var cmdErr *CommandError
	if runErr != nil && !errors.As(runErr, &cmdErr) {
		return "", runErr
	}

	var result struct {
		Result  string `json:"result"`
		Subtype string `json:"subtype"`
		IsError bool   `json:"is_error"`
	}

	err := json.Unmarshal(out.Stdout, &result)

	switch {
	case err == nil && (result.IsError || runErr != nil):
		return "", fmt.Errorf("%w: %s", errTriageSession, cmp.Or(result.Result, result.Subtype, "it gave no reason"))
	case runErr != nil:
		return "", runErr
	case err != nil:
		return "", fmt.Errorf("unexpected output of claude -p: %w", err)
	default:
		return result.Result, nil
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
