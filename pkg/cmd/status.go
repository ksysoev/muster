package cmd

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// newStatusCommand creates the "status" subcommand.
func newStatusCommand(flags *cmdFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status [owner/repo|URL]",
		Short: "Show the state of a run",
		Long: "Show the state of a run: its repository, its scope, when it started and whether it is still running.\n\n" +
			"The repository is given as owner/repo or a GitHub URL. Without one, the origin remote of the current\n" +
			"directory is used. A run is identified by its repository and milestone; the milestone is read like\n" +
			"\"muster run\" reads it: --milestone, then MUSTER_MILESTONE, then the config file.\n\n" +
			"The run's event log is only read, so status works while the run is going.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			if err := setup(flags); err != nil {
				return err
			}

			return runStatus(cmd.Context(), cmd.OutOrStdout(), flags.ConfigPath, cmd.Flags(), args)
		},
	}

	cmd.Flags().String(flagName(keyMilestone), "", "the milestone of the run, title or number (default: the run without a milestone filter)")

	return cmd
}

// runStatus finds the run named by args and the milestone setting, replays its event log and writes its header to w.
// A run whose log is missing or has no run_started event is reported as no run yet, which is not an error.
func runStatus(ctx context.Context, w io.Writer, configPath string, flagSet *pflag.FlagSet, args []string) error {
	v, err := loadSettings(configPath, flagSet)
	if err != nil {
		return err
	}

	milestone := strings.TrimSpace(v.GetString(keyMilestone))

	repo, err := statusRepo(ctx, args)
	if err != nil {
		return err
	}

	stateHome, err := store.StateHome()
	if err != nil {
		return err
	}

	events, err := store.Load(filepath.Join(store.RunDir(stateHome, repo, milestone), store.LogFile))
	if err != nil {
		return fmt.Errorf("failed to read the run's event log: %w", err)
	}

	state, err := replay(events)
	if err != nil {
		return err
	}

	printStatus(w, repo, milestone, &state.Run)

	return nil
}

// statusRepo returns the repository named by args or, without one, the GitHub repository of the origin remote of
// the current directory.
func statusRepo(ctx context.Context, args []string) (string, error) {
	if len(args) > 0 {
		return parseRepo(args[0])
	}

	out, err := exec.CommandContext(ctx, "git", "remote", "get-url", "origin").Output()
	if err != nil {
		return "", fmt.Errorf("no repository given and none found in the current directory (git remote get-url origin): %w", err)
	}

	return parseRemoteURL(strings.TrimSpace(string(out)))
}

// parseRemoteURL returns "owner/repo" for a GitHub remote URL: https://github.com/owner/repo(.git),
// git@github.com:owner/repo(.git) or ssh://git@github.com/owner/repo(.git). It returns an error for anything else.
func parseRemoteURL(s string) (string, error) {
	var (
		repo string
		err  error
	)

	switch {
	case strings.HasPrefix(s, "git@github.com:"):
		repo, err = parseRepo(strings.TrimPrefix(s, "git@github.com:"))
	case strings.HasPrefix(s, "ssh://"):
		u, perr := url.Parse(s)
		if perr != nil || !strings.EqualFold(u.Hostname(), "github.com") {
			return "", fmt.Errorf("origin remote %q is not a GitHub repository", s)
		}

		repo, err = parseRepo(strings.Trim(u.Path, "/"))
	case strings.Contains(s, "://"):
		repo, err = parseRepo(s)
	default:
		return "", fmt.Errorf("origin remote %q is not a GitHub repository", s)
	}

	if err != nil {
		return "", fmt.Errorf("origin remote %q is not a GitHub repository: %w", s, err)
	}

	return repo, nil
}

// replay reduces events in order from the zero state and returns the final state. Commands are ignored: status
// only reads.
func replay(events []core.Event) (core.State, error) {
	var state core.State

	for _, e := range events {
		next, _, err := core.Reduce(state, e)
		if err != nil {
			return core.State{}, fmt.Errorf("failed to replay the run's event log: %w", err)
		}

		state = next
	}

	return state, nil
}

// printStatus writes the header of run, the run of repo and milestone, to w, or says there is no run yet.
func printStatus(w io.Writer, repo, milestone string, run *core.Run) {
	scope := "all open issues"
	if milestone != "" {
		scope = fmt.Sprintf("milestone %q", milestone)
	}

	if !run.Started {
		forMilestone := ""
		if milestone != "" {
			forMilestone = fmt.Sprintf(" (milestone %q)", milestone)
		}

		_, _ = fmt.Fprintf(w, "No run yet for %s%s.\n", repo, forMilestone)

		return
	}

	status := "running"
	if run.Finished {
		status = "finished at " + formatTime(run.FinishedAt)
		if run.FinishReason != "" {
			status += " (" + run.FinishReason + ")"
		}
	}

	_, _ = fmt.Fprintf(w, "repo: %s\n", repo)
	_, _ = fmt.Fprintf(w, "scope: %s\n", scope)
	_, _ = fmt.Fprintf(w, "started: %s\n", formatTime(run.StartedAt))
	_, _ = fmt.Fprintf(w, "status: %s\n", status)
}

// formatTime formats t as RFC 3339 in UTC, to the second.
func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
