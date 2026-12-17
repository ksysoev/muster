package cmd

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/observe"
	"github.com/ksysoev/muster/pkg/store"
	"github.com/ksysoev/muster/pkg/tracker/github"
)

// newPlanCommand creates the "plan" subcommand.
func newPlanCommand(flags *cmdFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "plan [owner/repo|URL]",
		Short: "Show the work queue of a repository's backlog",
		Long: "Show the work queue of a repository's backlog: the status of every open issue in scope and the order\n" +
			"in which \"muster run\" would start the ready ones. Nothing is started and nothing is written.\n\n" +
			"The repository is given as owner/repo or a GitHub URL. Without one, the origin remote of the current\n" +
			"directory is used. GitHub is read through gh, which must be installed and logged in.\n\n" +
			"--milestone and --parallel are read like \"muster run\" reads them: flag, then environment, then the\n" +
			"config file.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			if err := setup(flags); err != nil {
				return err
			}

			v, err := loadSettings(flags.ConfigPath, cmd.Flags())
			if err != nil {
				return err
			}

			parallel, err := intSetting(v, keyParallel, minParallel, maxParallel)
			if err != nil {
				return err
			}

			repo, err := resolveRepo(cmd.Context(), args)
			if err != nil {
				return err
			}

			tracker := github.New(github.ExecRunner{})

			return runPlan(cmd.Context(), cmd.OutOrStdout(), tracker, systemClock{}, repo,
				strings.TrimSpace(v.GetString(keyMilestone)), parallel)
		},
	}

	f := cmd.Flags()
	f.String(flagName(keyMilestone), "", "only plan issues of this milestone, title or number (default: no milestone filter)")
	f.Var(newIntText(defaultParallel), flagName(keyParallel),
		fmt.Sprintf("number of workers running at once (%d to %d)", minParallel, maxParallel))

	return cmd
}

// systemClock reads the wall clock.
type systemClock struct{}

// Now returns the current time.
func (systemClock) Now() time.Time { return time.Now() }

// runPlan reads the backlog of repo in scope of milestone through tracker, records the read as events in an
// in-memory log stamped by clock, replays them and writes the resulting queue to w. Nothing is written to disk.
func runPlan(ctx context.Context, w io.Writer, tracker core.Tracker, clock core.Clock, repo, milestone string,
	parallel int,
) error {
	log := store.NewMemory(clock)

	if err := observe.Backlog(ctx, tracker, log, &core.Backlog{}, repo, milestone); err != nil {
		return err
	}

	events, err := log.ReadFrom(ctx, 0)
	if err != nil {
		return fmt.Errorf("failed to read the recorded events: %w", err)
	}

	state, err := replay(events)
	if err != nil {
		return fmt.Errorf("failed to replay the observed backlog: %w", err)
	}

	rules := core.DefaultRules()

	printPlan(w, &state.Backlog, core.BuildQueue(&state.Backlog, &rules), parallel)

	return nil
}

// printPlan writes the plan of backlog to w: its scope, the number of issues per status, the ready issues in start
// order with how many of them would run at once with parallel workers, the blocked issues with their blockers, the
// issues waiting for the user and the excluded issues with the reason. Sections with no issues are left out.
func printPlan(w io.Writer, backlog *core.Backlog, queue []core.QueueItem, parallel int) {
	scope := "all open issues"
	if backlog.Milestone != "" {
		scope = fmt.Sprintf("milestone %q", backlog.Milestone)
	}

	_, _ = fmt.Fprintf(w, "repo: %s\n", cleanText(backlog.Repo))
	_, _ = fmt.Fprintf(w, "scope: %s\n", scope)

	if len(queue) == 0 {
		_, _ = fmt.Fprintln(w, "No open issues in scope.")

		return
	}

	_, _ = fmt.Fprintf(w, "issues: %d (%s)\n", len(queue), statusCounts(queue))

	var ready, blocked, waiting, excluded []core.QueueItem

	for i := range queue {
		switch queue[i].Status {
		case core.StatusReady:
			ready = append(ready, queue[i])
		case core.StatusBlocked:
			blocked = append(blocked, queue[i])
		case core.StatusNeedsTriage, core.StatusNeedsReview:
			waiting = append(waiting, queue[i])
		default:
			excluded = append(excluded, queue[i])
		}
	}

	_, _ = fmt.Fprintln(w)

	if len(ready) > 0 {
		_, _ = fmt.Fprintln(w, "Ready, in start order:")

		printRows(w, ready, func(it *core.QueueItem) []string { return []string{issueRef(it.Number), it.Title} })
	}

	_, _ = fmt.Fprintln(w, parallelLine(ready, parallel))

	printSection(w, "Blocked:", blocked, func(it *core.QueueItem) []string {
		return []string{issueRef(it.Number), "blocked by " + strings.Join(it.Blockers, ","), it.Title}
	})
	printSection(w, "Waiting for you (never started):", waiting, func(it *core.QueueItem) []string {
		return []string{issueRef(it.Number), string(it.Status), it.Detail, it.Title}
	})
	printSection(w, "Excluded:", excluded, func(it *core.QueueItem) []string {
		return []string{issueRef(it.Number), string(it.Status), it.Detail, it.Title}
	})
}

// statusCounts lists the number of issues per status, in order of precedence, leaving out statuses without issues.
func statusCounts(queue []core.QueueItem) string {
	counts := make(map[core.Status]int)
	for i := range queue {
		counts[queue[i].Status]++
	}

	var parts []string

	for _, s := range core.Statuses() {
		if n := counts[s]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", s, n))
		}
	}

	return strings.Join(parts, ", ")
}

// parallelLine says which ready issues would run at once with parallel workers.
func parallelLine(ready []core.QueueItem, parallel int) string {
	n := min(parallel, len(ready))
	if n == 0 {
		return fmt.Sprintf("With --parallel %d, nothing is ready to run.", parallel)
	}

	refs := make([]string, 0, n)
	for i := range ready[:n] {
		refs = append(refs, issueRef(ready[i].Number))
	}

	return fmt.Sprintf("With --parallel %d, %d would run at once: %s", parallel, n, strings.Join(refs, ", "))
}

// printSection writes a blank line, title and one row per item to w, or nothing when there are no items.
func printSection(w io.Writer, title string, items []core.QueueItem, row func(*core.QueueItem) []string) {
	if len(items) == 0 {
		return
	}

	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, title)

	printRows(w, items, row)
}

// printRows writes one indented row per item to w, with the cells of row aligned in columns. Every cell is passed
// through cleanText, since titles, labels and logins come from GitHub.
func printRows(w io.Writer, items []core.QueueItem, row func(*core.QueueItem) []string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	for i := range items {
		cells := row(&items[i])
		for j := range cells {
			cells[j] = cleanText(cells[j])
		}

		_, _ = fmt.Fprintln(tw, "  "+strings.Join(cells, "\t"))
	}

	_ = tw.Flush()
}

// cleanText makes text from GitHub safe to print on one line of a terminal: tabs, line breaks and other white space
// become a space, and other control characters, such as the escape that starts a terminal escape sequence, are
// dropped.
func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r):
			return -1
		default:
			return r
		}
	}, s)
}

// issueRef returns "#n".
func issueRef(n int) string {
	return "#" + strconv.Itoa(n)
}
