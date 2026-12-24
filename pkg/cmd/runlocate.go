package cmd

import (
	"cmp"
	"context"
	"encoding/json"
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

	"github.com/ksysoev/muster/pkg/core"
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
// event wins; the others are in Others, and a pointer to it is written where the log of key would be, so that the same
// names find the run later without GitHub and without the scan. Without a match, or when GitHub cannot be asked, Dir is
// the directory of key, where a new run starts, and LookupErr says why when it could not be checked.
func locateRun(ctx context.Context, ids runIdentifier, stateHome string, key runKey) (runLocation, error) {
	loc := runLocation{Dir: store.RunDir(stateHome, key.Repo, key.Milestone)}

	_, err := os.Stat(filepath.Join(loc.Dir, store.LogFile))
	if err == nil {
		return loc, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return runLocation{}, fmt.Errorf("failed to check the run's event log: %w", err)
	}

	if target, ok := followPointer(loc.Dir, key); ok {
		loc.Dir, loc.Renamed = target.dir, &target.key
		// The IDs the run's log recorded, which the pointer matched: the run keeps them, and GitHub is not asked.
		loc.RepoID, loc.MilestoneNumber = target.repoID, target.number

		return loc, nil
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

		return loc, nil //nolint:nilerr // the error is kept in LookupErr, as above
	}

	if len(found) == 0 {
		return loc, nil
	}

	writePointer(loc.Dir, found[0].dir, loc.RepoID, loc.MilestoneNumber)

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
	// repoID and number are the IDs the run's log recorded, set when it was found by a pointer.
	repoID string
	number int
}

// scannedRun is what a run directory's log says about the run, read without replaying it.
type scannedRun struct {
	// last is the time of the last event.
	last time.Time
	// started is the time of the run_started event.
	started time.Time
	// cfg is the configuration of the latest run_started or run_resumed event.
	cfg core.RunConfig
}

// scanLog reads the log at path for the time of its last event, the time the run started and the configuration of the
// latest run_started or run_resumed event. It replays nothing. ok is false when the log cannot be read, is empty or
// has no run_started event or no readable configuration.
func scanLog(path string) (scannedRun, bool) {
	events, err := store.Load(path)
	if err != nil || len(events) == 0 {
		return scannedRun{}, false
	}

	var (
		run     scannedRun
		started bool
	)

	run.last = events[len(events)-1].Time

	for i := range events {
		e := &events[i]

		switch e.Type {
		case core.EventRunStarted:
			var p core.RunStarted
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return scannedRun{}, false
			}

			if !started {
				run.started = e.Time
			}

			started, run.cfg = true, p.Config
		case core.EventRunResumed:
			var p core.RunResumed
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return scannedRun{}, false
			}

			run.cfg = p.Config
		default:
		}
	}

	return run, started
}

// matches reports whether the run recorded repository ID repoID and, for a milestone, number. A run of a milestone
// must be of the one numbered number, and a run without a milestone must have none. A run that recorded no IDs never
// matches.
func (r *scannedRun) matches(repoID string, number int, milestone bool) bool {
	cfg := &r.cfg
	if cfg.RepoID == "" || cfg.RepoID != repoID {
		return false
	}

	return (cfg.Milestone != "") == milestone && (!milestone || (cfg.MilestoneNumber != 0 && cfg.MilestoneNumber == number))
}

// findRenamed looks through the run directories in dir for logs of runs of the repository with ID repoID. A run of a
// milestone must be of the one numbered number, and a run without a milestone must have none. Logs that cannot be
// read, and those of runs that recorded no IDs, never match. The logs are not replayed. The result is sorted by the
// time of the last event, latest first.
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

		run, ok := scanLog(filepath.Join(runDir, store.LogFile))
		if !ok || !run.matches(repoID, number, milestone) {
			continue
		}

		found = append(found, foundRun{dir: runDir, key: runKey{Repo: run.cfg.Repo, Milestone: run.cfg.Milestone}, last: run.last})
	}

	slices.SortFunc(found, func(a, b foundRun) int {
		return cmp.Or(b.last.Compare(a.last), cmp.Compare(a.dir, b.dir))
	})

	return found, nil
}

// pointerFile is the name of the pointer inside the directory of the names that a renamed run is found for. The
// pointer is a cache and not part of the event log, so it has a name of its own; a run that starts there later
// writes its log beside it, and the log wins.
const pointerFile = "pointer.json"

// runPointer says which run directory holds the run of names it is stored for, and the IDs that matched when it was
// written.
type runPointer struct {
	// Dir is the name of the run directory, beside the one the pointer is in.
	Dir string `json:"dir"`
	// RepoID is the repository's GitHub ID that matched.
	RepoID string `json:"repo_id"`
	// MilestoneNumber is the milestone's number that matched, or 0 for a run without a milestone.
	MilestoneNumber int `json:"milestone_number,omitempty"`
}

// followPointer reads the pointer in dir, the directory of the names of key, and returns the run it names. That is
// only a run whose log exists and whose latest recorded IDs are still those of the pointer, and that has a milestone
// when key has one. Names are not compared, as the run may have recorded old ones. It needs no network. ok is false
// when there is no pointer or it does not hold.
func followPointer(dir string, key runKey) (foundRun, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, pointerFile))
	if err != nil {
		return foundRun{}, false
	}

	var p runPointer
	if err := json.Unmarshal(raw, &p); err != nil || p.Dir == "" || p.Dir != filepath.Base(p.Dir) || p.Dir == "." || p.Dir == ".." {
		return foundRun{}, false
	}

	target := filepath.Join(filepath.Dir(dir), p.Dir)
	if target == dir {
		return foundRun{}, false
	}

	run, ok := scanLog(filepath.Join(target, store.LogFile))
	if !ok || !run.matches(p.RepoID, p.MilestoneNumber, key.Milestone != "") {
		return foundRun{}, false
	}

	return foundRun{
		dir: target, key: runKey{Repo: run.cfg.Repo, Milestone: run.cfg.Milestone}, last: run.last,
		repoID: p.RepoID, number: p.MilestoneNumber,
	}, true
}

// writePointer stores in dir, the directory of the names that the run was looked for by, a pointer to the run directory
// target. It is a cache: a failure is logged and nothing else. The pointer is replaced as a whole, so a reader sees the
// old one or the new one.
func writePointer(dir, target, repoID string, number int) {
	raw, err := json.Marshal(runPointer{Dir: filepath.Base(target), RepoID: repoID, MilestoneNumber: number})
	if err != nil {
		return
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		slog.Warn("Could not write the pointer to the renamed run", slog.String("dir", dir), slog.Any("error", err))

		return
	}

	tmp, err := os.CreateTemp(dir, pointerFile+".*")
	if err != nil {
		slog.Warn("Could not write the pointer to the renamed run", slog.String("dir", dir), slog.Any("error", err))

		return
	}

	_, werr := tmp.Write(raw)
	cerr := tmp.Close()

	if err := cmp.Or(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())

		slog.Warn("Could not write the pointer to the renamed run", slog.String("dir", dir), slog.Any("error", err))

		return
	}

	if err := os.Rename(tmp.Name(), filepath.Join(dir, pointerFile)); err != nil {
		_ = os.Remove(tmp.Name())

		slog.Warn("Could not write the pointer to the renamed run", slog.String("dir", dir), slog.Any("error", err))
	}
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
