package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
	"github.com/ksysoev/muster/pkg/tracker/github"
)

// newStatusCommand creates the "status" subcommand.
func newStatusCommand(flags *cmdFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status [owner/repo|URL]",
		Short: "Show the state of a run",
		Long: "Show the state of a run: its repository, its scope, when it started and whether it is still running.\n\n" +
			"The repository is given as owner/repo or a GitHub URL. Without one, the origin remote of the current\n" +
			"directory is used. A run is identified by its repository and milestone; the milestone is read like\n" +
			"\"muster run\" reads it: --milestone, then MUSTER_MILESTONE, then the config file.\n" +
			"A milestone given by number is looked up on GitHub through gh; its title needs no lookup.\n\n" +
			"The run's event log is only read, so status works while the run is going.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			if err := setup(flags); err != nil {
				return err
			}

			return runStatus(cmd.Context(), cmd.OutOrStdout(), github.New(github.ExecRunner{}), flags.ConfigPath, cmd.Flags(), args)
		},
	}

	cmd.Flags().String(flagName(keyMilestone), "", "the milestone of the run, title or number (default: the run without a milestone filter)")

	return cmd
}

// runStatus finds the run named by args and the milestone setting with resolveRunKey, replays its event log and writes
// its header to w.
// A run whose log is missing or has no run_started event is reported as no run yet, which is not an error.
// When a milestone number cannot be looked up, a run of the milestone with that number as its title is still shown,
// with a warning.
func runStatus(ctx context.Context, w io.Writer, titler milestoneTitler, configPath string, flagSet *pflag.FlagSet,
	args []string,
) error {
	v, err := loadSettings(configPath, flagSet)
	if err != nil {
		return err
	}

	key, keyErr := resolveRunKey(ctx, titler, args, v.GetString(keyMilestone))
	if keyErr != nil && key.Repo == "" {
		return keyErr
	}

	stateHome, err := store.StateHome()
	if err != nil {
		return err
	}

	events, err := store.Load(filepath.Join(store.RunDir(stateHome, key.Repo, key.Milestone), store.LogFile))
	if err != nil {
		return fmt.Errorf("failed to read the run's event log: %w", err)
	}

	// Runs are only ever stored under titles, so a log found here belongs to the milestone titled like the number.
	if keyErr != nil {
		if len(events) == 0 {
			return keyErr
		}

		slog.Warn("Milestone number not looked up, showing the run of the milestone with that title",
			slog.String("milestone", key.Milestone), slog.Any("error", keyErr))
	}

	state, err := replay(events)
	if err != nil {
		return fmt.Errorf("failed to replay the run's event log: %w", err)
	}

	printStatus(w, key.Repo, key.Milestone, &state.Run)

	return nil
}

// resolveRepo returns the repository named by args or, without one, the GitHub repository of the origin remote of
// the current directory.
func resolveRepo(ctx context.Context, args []string) (string, error) {
	if len(args) > 0 {
		return parseRepo(args[0])
	}

	out, err := exec.CommandContext(ctx, "git", "remote", "get-url", "origin").Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
				err = fmt.Errorf("%w: %s", err, msg)
			}
		}

		return "", fmt.Errorf("no repository given and none found in the current directory (git remote get-url origin): %w", err)
	}

	return parseRemoteURL(strings.TrimSpace(string(out)))
}

// parseRemoteURL returns "owner/repo" for a GitHub remote URL: https://github.com/owner/repo(.git),
// git@github.com:owner/repo(.git) or ssh://git@github.com/owner/repo(.git). It returns an error for anything else,
// such as an SSH host alias, telling the user to name the repository instead. Credentials in the URL never appear
// in an error.
func parseRemoteURL(s string) (string, error) {
	s = stripUserinfo(s)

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
			return "", notGitHubRemoteError(s, nil)
		}

		repo, err = parseRepo(strings.Trim(u.Path, "/"))
	case strings.Contains(s, "://"):
		repo, err = parseRepo(s)
	default:
		return "", notGitHubRemoteError(s, nil)
	}

	if err != nil {
		return "", notGitHubRemoteError(s, err)
	}

	return repo, nil
}

// notGitHubRemoteError returns the error for an origin remote s that is not a GitHub repository URL muster
// understands, wrapping err when there is one.
func notGitHubRemoteError(s string, err error) error {
	const hint = "pass the repository as owner/repo"

	if err != nil {
		return fmt.Errorf("origin remote %q is not a GitHub repository URL (%s): %w", s, hint, err)
	}

	return fmt.Errorf("origin remote %q is not a GitHub repository URL (%s)", s, hint)
}

// stripUserinfo removes the user name and password, which may hold an access token, from a URL of the form
// scheme://user:password@host/path. Everything between "://" and the last '@' in the string is dropped, so userinfo
// holding an unencoded '/', '?' or '#' is removed too; an '@' in the path drops part of the path as well, which only
// matters for URLs muster rejects anyway. Other strings, scp-like "git@host:path" included, are returned unchanged.
func stripUserinfo(s string) string {
	i := strings.Index(s, "://")
	if i < 0 {
		return s
	}

	start := i + len("://")

	at := strings.LastIndex(s[start:], "@")
	if at < 0 {
		return s
	}

	return s[:start] + s[start+at+1:]
}

// replay reduces events in order from the zero state and returns the final state. Commands are ignored: status and
// plan only read. The error, from core.Reduce, names the event; callers say which events were replayed.
func replay(events []core.Event) (core.State, error) {
	var state core.State

	for _, e := range events {
		next, _, err := core.Reduce(state, e)
		if err != nil {
			return core.State{}, err
		}

		state = next
	}

	return state, nil
}

// printStatus writes the header of run, the run of repo and milestone, to w, or says there is no run yet.
// A started run shows the repository as recorded in its configuration, falling back to repo.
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

	if run.Config.Repo != "" {
		repo = run.Config.Repo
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
