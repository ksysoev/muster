package cmd

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/claude"
)

// The names of the programs that can run the workers, the values of --agent.
const (
	agentClaude  = "claude"
	agentKiro    = "kiro"
	defaultAgent = agentClaude
)

// agentNames are the values accepted by --agent.
var agentNames = []string{agentClaude, agentKiro}

// workerRuntime is what muster needs of the program that runs the workers: starting and watching them, and the
// checks before a run.
type workerRuntime interface {
	core.Runtime
	preflightChecker
	billingSource
}

var _ workerRuntime = (*claude.Runtime)(nil)

// workerAgent is the program that runs the workers, as muster uses it.
type workerAgent struct {
	// runtime starts, watches and checks the workers.
	runtime workerRuntime
	// hints are the commands of the program that the user is told to type.
	hints core.Hints
	// configDir is the program's configuration directory, where the final report finds the notes of a worker.
	configDir string
}

// newAgent returns the agent named name, which runs workers in the checkout dir whose git directory is gitDir. An
// empty name means claude. It returns an error when the name is not one of agentNames or the agent is not available.
func newAgent(name, dir, gitDir string) (*workerAgent, error) {
	hints, err := agentHints(name)
	if err != nil {
		return nil, err
	}

	configDir, err := claude.ConfigDir()
	if err != nil {
		return nil, err
	}

	return &workerAgent{runtime: claude.New(claude.ExecRunner{}, dir, gitDir, configDir), hints: hints, configDir: configDir}, nil
}

// agentHints returns the commands of the agent named name that the user is told to type, without running anything.
// An empty name means claude. It returns an error when the name is not one of agentNames or the agent is not
// available.
func agentHints(name string) (core.Hints, error) {
	switch recordedAgent(name) {
	case agentClaude:
		return claude.Hints{}, nil
	case agentKiro:
		return nil, fmt.Errorf("agent %s is not available yet: use %s", agentKiro, agentClaude)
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
