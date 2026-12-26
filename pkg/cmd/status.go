package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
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
		Long: "Show the state of a run: its repository, its scope, when it started, whether it is still running and what\n" +
			"needs you, each with its age and what to do.\n\n" +
			"The repository is given as owner/repo or a GitHub URL. Without one, the origin remote of the current\n" +
			"directory is used. A run is identified by its repository and milestone; the milestone is read like\n" +
			"\"muster run\" reads it: --milestone, then MUSTER_MILESTONE, then the config file.\n" +
			"A milestone given by number is looked up on GitHub through gh; its title needs no lookup. When no run has the\n" +
			"names given, gh is asked for the IDs of the repository and milestone, to find a run that was started\n" +
			"before either was renamed.\n\n" +
			"The run's event log is only read, so status works while the run is going. A run whose process died\n" +
			"without finishing it is shown as stopped; \"muster run\" resumes it.",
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
func runStatus(ctx context.Context, w io.Writer, titler runLookup, configPath string, flagSet *pflag.FlagSet,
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

	loc := runLocation{Dir: store.RunDir(stateHome, key.Repo, key.Milestone)}

	// A milestone number that could not be looked up would fail the same way again.
	if keyErr == nil {
		if loc, err = locateRun(ctx, titler, stateHome, key); err != nil {
			return err
		}
	}

	view, err := readRun(loc.Dir, store.InUse)
	if err != nil {
		return err
	}

	// Runs are only ever stored under titles, so a log found here belongs to the milestone titled like the number.
	if keyErr != nil {
		if view.lastEvent.IsZero() {
			return keyErr
		}

		slog.Warn("Milestone number not looked up, showing the run of the milestone with that title",
			slog.String("milestone", key.Milestone), slog.Any("error", keyErr))
	}

	loc.announce(w, key)

	if loc.Renamed != nil {
		// The recorded name is the old one until the run is resumed.
		view.state.Run.Config.Repo = key.Repo
	}

	// The commands to type are those of the agent that the run was started with.
	hints, err := agentHints(ctx, view.state.Run.Config.Agent, view.state.Run.Config.Checkout)
	if err != nil {
		return err
	}

	printStatus(w, key.Repo, key.Milestone, &view, hints, systemClock{}.Now())

	if !view.state.Run.Started && loc.LookupErr != nil {
		_, _ = fmt.Fprintf(w, "A run under an old name of the repository or milestone could not be checked: %v\n", loc.LookupErr)
	}

	return nil
}

// writerState says whether a process is working on a run. The event log cannot tell: a process that is killed
// leaves it as it was.
type writerState int

const (
	// writerUnknown means the run's lock could not be checked.
	writerUnknown writerState = iota
	// writerAlive means a process holds the run's lock.
	writerAlive
	// writerGone means no process holds the run's lock.
	writerGone
)

// runView is what status shows of a run.
type runView struct {
	// lastEvent is the time of the last event, zero for an empty log.
	lastEvent time.Time
	// state is the state after the last event.
	state core.State
	// writer is only set for a run that is started and either not finished or with an answer that is being sent.
	writer writerState
}

// readRun replays the event log in the run directory dir and, for a run that has not finished, asks inUse whether a
// process still works on it. It also asks for a finished run with an answer on its way, which "muster answer" may be
// sending. A lock that cannot be checked is logged and leaves the writer unknown.
func readRun(dir string, inUse func(dir string) (bool, error)) (runView, error) {
	seen := -1

	for {
		events, err := store.Load(filepath.Join(dir, store.LogFile))
		if err != nil {
			return runView{}, fmt.Errorf("failed to read the run's event log: %w", err)
		}

		state, err := replay(events)
		if err != nil {
			return runView{}, fmt.Errorf("failed to replay the run's event log: %w", err)
		}

		view := runView{state: state}
		if len(events) > 0 {
			view.lastEvent = events[len(events)-1].Time
		}

		if !state.Run.Started || (state.Run.Finished && !isSending(&state)) {
			return view, nil
		}

		alive, err := inUse(dir)

		switch {
		case err != nil:
			slog.Warn("Cannot tell whether the run is still going", slog.Any("error", err))

			view.writer = writerUnknown

			return view, nil
		case alive:
			view.writer = writerAlive

			return view, nil
		case len(events) == seen:
			view.writer = writerGone

			return view, nil
		}

		// The run may have finished between reading the log and checking the lock, so the log is read again: only a
		// log that did not grow was left behind.
		seen = len(events)
	}
}

// isSending reports whether the log of s leaves open what became of an answer.
func isSending(s *core.State) bool {
	for issue := range s.Workers {
		if w := s.Workers[issue]; w.Active() && w.Answer.Sending() {
			return true
		}
	}

	return false
}

// resolveRepo returns the repository named by args or, without one, the GitHub repository of the origin remote of
// the current directory.
func resolveRepo(ctx context.Context, args []string) (string, error) {
	if len(args) > 0 {
		return parseRepo(args[0])
	}

	out, err := exec.CommandContext(ctx, "git", "remote", "get-url", "origin").Output()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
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

// printStatus writes the header of view, the run of repo and milestone, to w, or says there is no run yet.
// A started run shows the repository as recorded in its configuration, falling back to repo, and below the header the
// status table, the one "muster run" prints, and what needs the user, with its age at the time now and the commands
// of hints to type.
func printStatus(w io.Writer, repo, milestone string, view *runView, hints core.Hints, now time.Time) {
	run := &view.state.Run

	scope := allOpenIssues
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

	if run.Config.Repo != "" {
		repo = run.Config.Repo
	}

	_, _ = fmt.Fprintf(w, "repo: %s\n", repo)
	_, _ = fmt.Fprintf(w, "scope: %s\n", scope)

	if run.Config.Checkout != "" {
		_, _ = fmt.Fprintf(w, "checkout: %s\n", cleanText(run.Config.Checkout))
	}

	// Only Kiro workers use the setting.
	if recordedAgent(run.Config.Agent) == agentKiro {
		_, _ = fmt.Fprintf(w, "kiro_trust_tools: %s\n", trustText(recordedTrust(run.Config.KiroTrustTools)))
	}

	_, _ = fmt.Fprintf(w, "implement_skill: %s\n", skillText(run.Config.ImplementSkill))

	// Only a run that triages uses the setting.
	if run.Config.Triage {
		_, _ = fmt.Fprintf(w, "triage_skill: %s\n", skillText(run.Config.TriageSkill))
	}

	_, _ = fmt.Fprintf(w, "started: %s\n", formatTime(run.StartedAt))
	_, _ = fmt.Fprintf(w, "status: %s\n", statusText(view))

	printFailing(w, &view.state, now, hints)

	table := buildStatusTable(&view.state, now, hints)
	table.render(w, now)

	items := view.state.Attention
	if len(items) == 0 {
		_, _ = fmt.Fprintln(w, "attention: none")

		return
	}

	_, _ = fmt.Fprintf(w, "attention: %d\n", len(items))

	for i := range items {
		text := attentionText(&items[i], &view.state, hints)

		// Without a process nobody knows whether the answer arrived.
		worker := view.state.Workers[items[i].Issue]
		if items[i].Kind == core.AttentionQuestion && worker.Answer.Sending() && view.writer == writerAlive {
			text = sendingText(&items[i])
		}

		_, _ = fmt.Fprintf(w, "  %s  %s\n", ageText(now.Sub(items[i].OpenedAt)), text)
	}
}

// printFailing writes to w the calls of providers that fail in the run of s that is not finished, one line each with
// how long they have been failing at the time now, named as hints names them. It writes nothing when none fails.
func printFailing(w io.Writer, s *core.State, now time.Time, hints core.Hints) {
	if s.Run.Finished || len(s.Degraded) == 0 {
		return
	}

	_, _ = fmt.Fprintf(w, "failing: %d\n", len(s.Degraded))

	for _, call := range slices.Sorted(maps.Keys(s.Degraded)) {
		d := s.Degraded[call]

		failures := "failures"
		if d.Failures == 1 {
			failures = "failure"
		}

		_, _ = fmt.Fprintf(w, "  %s  %s: %s (%d %s since %s)\n", ageText(now.Sub(d.Since)), callName(call, hints), cleanText(d.Error), d.Failures,
			failures, formatTime(d.Since))
	}
}

// statusText says whether the started run of view is running, finished, or left behind by a process that died.
func statusText(view *runView) string {
	if view.state.Run.Finished {
		status := "finished at " + formatTime(view.state.Run.FinishedAt)
		if view.state.Run.FinishReason != "" {
			status += " (" + view.state.Run.FinishReason + ")"
		}

		return status
	}

	lastEvent := "last event at " + formatTime(view.lastEvent)

	switch view.writer {
	case writerAlive:
		return "running"
	case writerGone:
		return "stopped without finishing, " + lastEvent + " (muster run resumes it)"
	default:
		return "unknown, not finished but its lock cannot be checked, " + lastEvent
	}
}

// formatTime formats t as RFC 3339 in UTC, to the second.
func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
