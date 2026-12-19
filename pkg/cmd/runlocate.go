package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/store"
	"github.com/ksysoev/muster/pkg/tracker/github"
)

// runIdentifier finds what a rename of a repository or milestone on GitHub keeps.
type runIdentifier interface {
	// RepoID returns the GitHub ID of repo ("owner/repo"), also by a name the repository had before.
	RepoID(ctx context.Context, repo string) (string, error)
	// MilestoneNumber returns the number of milestone, a title or number, in repo.
	MilestoneNumber(ctx context.Context, repo, milestone string) (int, error)
}

// runLookup is what resolving a run key and locating the run need from GitHub.
type runLookup interface {
	milestoneTitler
	runIdentifier
}

// runLocation says where the event log of a run is.
type runLocation struct {
	// LookupErr is why GitHub could not be asked for the IDs, or why no run directory was looked through.
	LookupErr error
	// Renamed is set when the run was found by its IDs under names it no longer has.
	Renamed *runKey
	// Dir is the run directory: the one the run key names, or the one of a run found after a rename.
	Dir string
	// RepoID is the repository's GitHub ID when it was looked up.
	RepoID string
	// Others are the directories of the same run that were not used, newest first.
	Others []string
	// MilestoneNumber is the milestone's number when it was looked up.
	MilestoneNumber int
}

// locateRun finds the directory of the run of key under stateHome. When the names of key have a run directory with an
// event log, that is it and GitHub is not asked. Otherwise it asks GitHub for the repository's ID and the milestone's
// number and looks for a run whose log recorded the same, which is a run that was renamed. The one with the latest
// event wins; the others are in Others. Without a match, or when GitHub cannot be asked, Dir is the directory of key,
// where a new run starts, and LookupErr says why when it could not be checked.
func locateRun(ctx context.Context, ids runIdentifier, stateHome string, key runKey) (runLocation, error) {
	loc := runLocation{Dir: store.RunDir(stateHome, key.Repo, key.Milestone)}

	_, err := os.Stat(filepath.Join(loc.Dir, store.LogFile))
	if err == nil {
		return loc, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return runLocation{}, fmt.Errorf("failed to check the run's event log: %w", err)
	}

	if err := loc.identify(ctx, ids, key); err != nil {
		return loc, nil //nolint:nilerr // the error is kept in LookupErr: a new run starts as it did without the lookup
	}

	if key.Milestone != "" && loc.MilestoneNumber == 0 {
		return loc, nil
	}

	found, err := findRenamed(filepath.Dir(loc.Dir), loc.RepoID, loc.MilestoneNumber, key.Milestone != "")
	if err != nil {
		loc.LookupErr = err

		return loc, nil
	}

	if len(found) == 0 {
		return loc, nil
	}

	loc.Dir = found[0].dir
	loc.Renamed = &found[0].key

	for _, f := range found[1:] {
		loc.Others = append(loc.Others, f.dir)
	}

	return loc, nil
}

// identify asks GitHub for the IDs of key's repository and milestone and records them in l, or the error in LookupErr.
// A milestone that does not exist leaves MilestoneNumber 0 and is no error.
func (l *runLocation) identify(ctx context.Context, ids runIdentifier, key runKey) error {
	id, err := ids.RepoID(ctx, key.Repo)
	if err != nil {
		l.LookupErr = fmt.Errorf("failed to read the ID of %s: %w", key.Repo, err)

		return l.LookupErr
	}

	number := 0

	if key.Milestone != "" {
		// A milestone that GitHub does not have cannot be the renamed one of a run.
		if number, err = ids.MilestoneNumber(ctx, key.Repo, key.Milestone); err != nil && !errors.Is(err, github.ErrMilestoneNotFound) {
			l.LookupErr = fmt.Errorf("failed to read the number of the milestone: %w", err)

			return l.LookupErr
		}
	}

	l.RepoID, l.MilestoneNumber = id, number

	return nil
}

// foundRun is a run directory whose log belongs to the run that is looked for.
type foundRun struct {
	last time.Time
	key  runKey
	dir  string
}

// findRenamed looks through the run directories in dir for logs of runs of the repository with ID repoID. A run of a
// milestone must be of the one numbered number, and a run without a milestone must have none. Logs that cannot be
// read, and those of runs that recorded no IDs, never match. The result is sorted by the time of the last event,
// latest first.
func findRenamed(dir, repoID string, number int, milestone bool) ([]foundRun, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to list the runs: %w", err)
	}

	var found []foundRun

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		runDir := filepath.Join(dir, entry.Name())

		events, err := store.Load(filepath.Join(runDir, store.LogFile))
		if err != nil || len(events) == 0 {
			continue
		}

		state, err := replay(events)
		if err != nil {
			slog.Warn("Skipping a run whose log cannot be replayed", slog.String("dir", runDir), slog.Any("error", err))

			continue
		}

		cfg := &state.Run.Config
		if !state.Run.Started || cfg.RepoID == "" || cfg.RepoID != repoID {
			continue
		}

		if (cfg.Milestone != "") != milestone || (milestone && (cfg.MilestoneNumber == 0 || cfg.MilestoneNumber != number)) {
			continue
		}

		found = append(found, foundRun{
			dir: runDir, key: runKey{Repo: cfg.Repo, Milestone: cfg.Milestone}, last: events[len(events)-1].Time,
		})
	}

	slices.SortFunc(found, func(a, b foundRun) int {
		return cmp.Or(b.last.Compare(a.last), cmp.Compare(a.dir, b.dir))
	})

	return found, nil
}

// announce tells on w that the run was found under its old name, with the old and the new names, and lists the
// directories of the same run that are not used. key is the run the user named. It writes nothing for a run that
// was not found after a rename.
func (l *runLocation) announce(w io.Writer, key runKey) {
	if l.Renamed == nil {
		return
	}

	if *l.Renamed == key {
		_, _ = fmt.Fprintf(w, "Using the run directory %s, which was made when the repository or milestone had another name.\n", l.Dir)
	} else {
		_, _ = fmt.Fprintf(w, "Found the run under its old name: %s, %s, now %s, %s. Using %s.\n",
			cleanText(l.Renamed.Repo), scopeText(l.Renamed.Milestone), cleanText(key.Repo), scopeText(key.Milestone), l.Dir)
	}

	if len(l.Others) > 0 {
		_, _ = fmt.Fprintf(w, "The same run is also in these directories, which are not used. Remove them if you do not need them:\n  %s\n",
			strings.Join(l.Others, "\n  "))
	}
}
