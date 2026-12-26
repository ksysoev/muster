package cmd

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/runtime/kiro"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// The names of the programs that can run the workers, the values of --agent.
const (
	agentClaude  = "claude"
	agentKiro    = "kiro"
	defaultAgent = agentClaude
)

// agentNames are the values accepted by --agent.
var agentNames = []string{agentClaude, agentKiro} //nolint:gochecknoglobals // a constant list, only read

// workerRuntime is what muster needs of the program that runs the workers: starting and watching them, and the
// checks before a run.
type workerRuntime interface {
	core.Runtime
	preflightChecker
	billingSource
}

var (
	_ workerRuntime = (*claude.Runtime)(nil)
	_ workerRuntime = (*kiro.Runtime)(nil)
)

// workerAgent is the program that runs the workers, as muster uses it.
type workerAgent struct {
	// runtime starts, watches and checks the workers.
	runtime workerRuntime
	// hints are the commands of the program that the user is told to type.
	hints core.Hints
	// jobNotes returns where the notes of a worker are while it is not removed, for the final report. It returns "" when
	// the worktree name of the worker is invalid.
	jobNotes func(w *core.Worker) string
	// jobsDir is the directory that holds the job directories of all workers, for a worker that jobNotes returns "" for.
	// It is empty for an agent whose jobNotes never does.
	jobsDir string
}

// newAgent returns the agent named name, which runs workers in the checkout dir whose git directory is gitDir. New
// workers follow skill, which is the zero value where none is started, and Kiro workers have the
// settings kiroOpts. An empty name means claude. It returns an error when the name is not one
// of agentNames.
func newAgent(name, dir, gitDir string, skill workfiles.Skill, kiroOpts kiro.Options) (*workerAgent, error) {
	switch recordedAgent(name) {
	case agentClaude:
		configDir, err := claude.ConfigDir()
		if err != nil {
			return nil, err
		}

		rt := claude.New(claude.ExecRunner{}, dir, gitDir, configDir, skill)

		return &workerAgent{
			runtime: rt, hints: claude.Hints{},
			jobNotes: func(w *core.Worker) string { return rt.JobNotes(w.ID, w.Issue) },
		}, nil
	case agentKiro:
		kiroOpts.Skill = skill
		rt := kiro.New(kiro.ExecRunner{}, dir, gitDir, kiroOpts)
		hints := kiro.NewHints(dir, gitDir)

		return &workerAgent{
			runtime: rt, hints: hints, jobsDir: hints.Jobs(),
			jobNotes: func(w *core.Worker) string { return rt.JobNotes(w.Worktree, w.Issue) },
		}, nil
	default:
		return nil, invalidAgentError(name)
	}
}

// triageAdvisor judges issues, and checks its skill before a run.
type triageAdvisor interface {
	core.Advisor
	// CheckSkill returns an error when no session could be given the skill of the triage. An installed skill that is not
	// there is for preflightChecker to find.
	CheckSkill() error
}

// newAdvisor returns the advisor that judges issues with the agent named name, for the checkout dir. It follows skill and
// keeps its files in the directory work. An empty name means claude. It returns an error when the name is not one of
// agentNames.
func newAdvisor(name, dir string, skill workfiles.Skill, work string) (triageAdvisor, error) {
	switch recordedAgent(name) {
	case agentClaude:
		configDir, err := claude.ConfigDir()
		if err != nil {
			return nil, err
		}

		return claude.NewAdvisor(claude.ExecRunner{}, dir, configDir, skill, work), nil
	case agentKiro:
		return kiro.NewAdvisor(kiro.ExecRunner{}, dir, skill, work), nil
	default:
		return nil, invalidAgentError(name)
	}
}

// agentHints returns the commands of the agent named name that the user is told to type, for the workers of the main
// checkout dir, without starting anything. An empty name means claude. The hints of Kiro look up the git directory of
// dir, and do without it when it cannot be found. It returns an error when the name is not one of agentNames.
func agentHints(ctx context.Context, name, dir string) (core.Hints, error) {
	switch recordedAgent(name) {
	case agentClaude:
		return claude.Hints{}, nil
	case agentKiro:
		gitDir := ""

		if dir != "" {
			found, err := gitCommonDir(ctx, dir)
			if err != nil {
				slog.Debug("Kiro hints without the jobs of the workers", slog.Any("error", err))
			}

			gitDir = found
		}

		return kiro.NewHints(dir, gitDir), nil
	default:
		return nil, invalidAgentError(name)
	}
}

// validateAgent returns name without surrounding spaces, or an error when it is not one of agentNames.
func validateAgent(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !slices.Contains(agentNames, name) {
		return "", invalidAgentError(name)
	}

	return name, nil
}

// invalidAgentError returns the error for an agent name that is not one of agentNames.
func invalidAgentError(name string) error {
	return fmt.Errorf("invalid agent %q: must be one of %s", name, strings.Join(agentNames, ", "))
}

// recordedAgent returns the agent that a run's log records as name: logs written before the agent was recorded have
// none, which means claude.
func recordedAgent(name string) string {
	if name == "" {
		return agentClaude
	}

	return name
}

// resumedAgent returns the agent that the run goes on with, given the run as its log has it. A new run uses
// cfg.Agent. A started run keeps the agent it was started with, and says so on w when that is not the default and
// was not asked for; it returns an error when another agent was asked for.
func resumedAgent(w io.Writer, cfg *runConfig, run *core.Run) (string, error) {
	if !run.Started {
		return cfg.Agent, nil
	}

	recorded := recordedAgent(run.Config.Agent)

	switch {
	case cfg.AgentSet && cfg.Agent != recorded:
		return "", fmt.Errorf("the run was started with agent %s, not %s: pass --agent %s or leave the agent unset",
			cleanText(recorded), cfg.Agent, cleanText(recorded))
	case !cfg.AgentSet && recorded != defaultAgent:
		_, _ = fmt.Fprintf(w, "The run goes on with agent %s, which it was started with.\n", cleanText(recorded))
	}

	return recorded, nil
}

// recordedTrust returns the tools that a run's log records for its Kiro workers as tools: nil to trust them all,
// which is also what logs written before the setting was recorded mean, and a list that is not nil otherwise, empty
// to trust none.
func recordedTrust(tools *[]string) []string {
	if tools == nil {
		return nil
	}

	return append([]string{}, *tools...)
}

// sameTrust reports whether a and b trust the same tools. Trusting them all (nil) differs from trusting none.
func sameTrust(a, b []string) bool {
	return (a == nil) == (b == nil) && slices.Equal(a, b)
}

// resumedTrust returns the tools that the run's Kiro workers may use from now on, given the run as its log has it.
// A new run uses cfg.KiroTrustTools. A started run keeps the tools that its log records, unless the setting is given
// now by a flag, the environment or the config file: then the given tools replace the recorded ones. Nothing is
// refused and nothing is printed. change is the line that says so, for the caller to print once the run goes on: it
// is empty unless this is a Kiro run, whose agent cfg.Agent already names, and the given tools differ from the
// recorded ones.
func resumedTrust(cfg *runConfig, run *core.Run) (tools []string, change string) {
	if !run.Started {
		return cfg.KiroTrustTools, ""
	}

	recorded := recordedTrust(run.Config.KiroTrustTools)
	if !cfg.KiroTrustToolsSet {
		return recorded, ""
	}

	if cfg.Agent == agentKiro && !sameTrust(recorded, cfg.KiroTrustTools) {
		change = fmt.Sprintf("kiro_trust_tools changes from %s to %s.\n", trustText(recorded), trustText(cfg.KiroTrustTools))
	}

	return cfg.KiroTrustTools, change
}

// skillTrustWarning returns a line that warns that the Kiro workers of cfg may not be able to read the skill they are to
// follow, as no tool they are trusted with is known to read files. It is empty when there is nothing to warn about. It is
// no reason to refuse the run: a tool that muster does not know, or a shell, may do. An installed skill is read by Kiro
// itself.
func skillTrustWarning(cfg *runConfig) string {
	installed := cfg.ImplementSkill != "" && !isSkillPath(cfg.ImplementSkill)
	if cfg.Agent != agentKiro || cfg.KiroTrustTools == nil || installed {
		return ""
	}

	// An entry is a tool's name or a pattern with * and ?.
	reads := func(entry string) bool {
		return slices.ContainsFunc([]string{"fs_read", "read", "read_file", "@builtin"}, func(tool string) bool {
			ok, err := path.Match(entry, tool)

			return ok && err == nil
		})
	}
	if slices.ContainsFunc(cfg.KiroTrustTools, reads) {
		return ""
	}

	return "Warning: kiro_trust_tools has no fs_read, so the workers may not be able to read the skill they are to follow.\n"
}
