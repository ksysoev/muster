package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// fakeIdentifier answers the IDs of one repository and one milestone, and counts the questions.
type fakeIdentifier struct {
	err    error
	repoID string
	calls  int
	number int
}

func (f *fakeIdentifier) RepoID(context.Context, string) (string, error) {
	f.calls++

	return f.repoID, f.err
}

func (f *fakeIdentifier) MilestoneNumber(context.Context, string, string) (int, error) {
	f.calls++

	return f.number, f.err
}

// atClock is a clock that is always at one time.
type atClock time.Time

func (c atClock) Now() time.Time { return time.Time(c) }

// writeIDRun writes a started run of cfg, in the directory that cfg.Repo and cfg.Milestone name, with its last event
// at last. It returns the directory.
func writeIDRun(t *testing.T, home string, cfg *core.RunConfig, last time.Time) string {
	t.Helper()

	dir := store.RunDir(home, cfg.Repo, cfg.Milestone)

	l, err := store.Open(dir, atClock(last))
	require.NoError(t, err)

	defer func() { require.NoError(t, l.Close()) }()

	cfg.Parallel = 1

	raw, err := json.Marshal(core.RunStarted{Config: *cfg})
	require.NoError(t, err)

	_, err = l.Append(context.Background(), core.EventRunStarted, raw)
	require.NoError(t, err)

	return dir
}

func TestLocateRun(t *testing.T) {
	day := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	old := runKey{Repo: "o/old", Milestone: "A"}
	renamed := runKey{Repo: "o/new", Milestone: "B"}
	ids := core.RunConfig{Repo: old.Repo, Milestone: old.Milestone, RepoID: "42", MilestoneNumber: 7}

	tests := []struct {
		runs      []core.RunConfig
		key       runKey
		wantOld   *runKey
		name      string
		ids       fakeIdentifier
		wantCalls int
		wantErr   bool
	}{
		{
			name: "the current names match: no question to GitHub", key: old, ids: fakeIdentifier{repoID: "42", number: 7},
			runs: []core.RunConfig{ids}, wantCalls: 0,
		},
		{
			name: "repository and milestone renamed", key: renamed, ids: fakeIdentifier{repoID: "42", number: 7},
			runs: []core.RunConfig{ids}, wantCalls: 2, wantOld: &old,
		},
		{
			name: "only the repository renamed", key: runKey{Repo: "o/new", Milestone: "A"}, ids: fakeIdentifier{repoID: "42", number: 7},
			runs: []core.RunConfig{ids}, wantCalls: 2, wantOld: &old,
		},
		{
			name: "run without a milestone", key: runKey{Repo: "o/new"}, ids: fakeIdentifier{repoID: "42"},
			runs: []core.RunConfig{{Repo: "o/old", RepoID: "42"}}, wantCalls: 1, wantOld: &runKey{Repo: "o/old"},
		},
		{
			name: "a run of a milestone is not the run without one", key: runKey{Repo: "o/new"}, ids: fakeIdentifier{repoID: "42"},
			runs: []core.RunConfig{ids}, wantCalls: 1,
		},
		{
			name: "another milestone", key: renamed, ids: fakeIdentifier{repoID: "42", number: 8},
			runs: []core.RunConfig{ids}, wantCalls: 2,
		},
		{
			name: "another repository", key: renamed, ids: fakeIdentifier{repoID: "43", number: 7},
			runs: []core.RunConfig{ids}, wantCalls: 2,
		},
		{
			name: "a log without IDs is not found", key: renamed, ids: fakeIdentifier{repoID: "42", number: 7},
			runs: []core.RunConfig{{Repo: "o/old", Milestone: "A"}}, wantCalls: 2,
		},
		{
			name: "GitHub fails", key: renamed, ids: fakeIdentifier{err: errors.New("no network")},
			runs: []core.RunConfig{ids}, wantCalls: 1, wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()

			var oldDir string

			for _, cfg := range tt.runs {
				oldDir = writeIDRun(t, home, &cfg, day)
			}

			loc, err := locateRun(t.Context(), &tt.ids, home, tt.key)
			require.NoError(t, err)

			assert.Equal(t, tt.wantCalls, tt.ids.calls)

			if tt.wantErr {
				require.ErrorContains(t, loc.LookupErr, "no network")
			} else {
				require.NoError(t, loc.LookupErr)
			}

			if tt.wantOld != nil || tt.key == old {
				assert.Equal(t, oldDir, loc.Dir)
			} else {
				assert.Equal(t, store.RunDir(home, tt.key.Repo, tt.key.Milestone), loc.Dir)
			}

			if tt.wantOld != nil {
				require.NotNil(t, loc.Renamed)
				assert.Equal(t, *tt.wantOld, *loc.Renamed)
			} else {
				assert.Nil(t, loc.Renamed)
			}
		})
	}
}

func TestLocateRun_NewestOfSeveral(t *testing.T) {
	home := t.TempDir()
	day := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	first := writeIDRun(t, home, &core.RunConfig{Repo: "o/a", RepoID: "42"}, day)
	last := writeIDRun(t, home, &core.RunConfig{Repo: "o/b", RepoID: "42"}, day.Add(time.Hour))
	middle := writeIDRun(t, home, &core.RunConfig{Repo: "o/c", RepoID: "42"}, day.Add(time.Minute))

	key := runKey{Repo: "o/d"}

	loc, err := locateRun(t.Context(), &fakeIdentifier{repoID: "42"}, home, key)
	require.NoError(t, err)

	assert.Equal(t, last, loc.Dir)
	assert.Equal(t, []string{middle, first}, loc.Others)

	var out bytes.Buffer

	loc.announce(&out, key)

	assert.Contains(t, out.String(), "Found the run under its old name: o/b, all open issues, now o/d, all open issues.")
	assert.Contains(t, out.String(), middle)
	assert.Contains(t, out.String(), first)
}

func TestLocateRun_SkipsUnreadableLogs(t *testing.T) {
	home := t.TempDir()
	day := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	good := writeIDRun(t, home, &core.RunConfig{Repo: "o/a", RepoID: "42"}, day)

	// A directory without a log and one with a log that cannot be read.
	require.NoError(t, os.MkdirAll(filepath.Join(home, "muster", "empty"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(home, "muster", "bad"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(home, "muster", "bad", store.LogFile), []byte("not json\n"), 0o600))

	loc, err := locateRun(t.Context(), &fakeIdentifier{repoID: "42"}, home, runKey{Repo: "o/b"})
	require.NoError(t, err)

	assert.Equal(t, good, loc.Dir)
	assert.Empty(t, loc.Others)
}

func TestLocateRun_NoReplay(t *testing.T) {
	home := t.TempDir()
	day := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	first := writeIDRun(t, home, &core.RunConfig{Repo: "o/a", RepoID: "42"}, day)

	// An event that the reducer rejects: a replay of this log fails, a scan does not read it.
	appendRaw(t, first, day.Add(2*time.Hour), core.EventType("bogus_event"), `{}`)

	last := writeIDRun(t, home, &core.RunConfig{Repo: "o/b", RepoID: "42"}, day.Add(time.Hour))

	loc, err := locateRun(t.Context(), &fakeIdentifier{repoID: "42"}, home, runKey{Repo: "o/c"})
	require.NoError(t, err)

	_, replayErr := replayDir(t, first)
	require.Error(t, replayErr, "a replay of this log would fail")

	assert.Equal(t, first, loc.Dir, "the log with the newest event wins, and it is found without a replay")
	assert.Equal(t, []string{last}, loc.Others)
}

func TestLocateRun_ScanUsesLatestConfig(t *testing.T) {
	home := t.TempDir()
	day := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	dir := writeIDRun(t, home, &core.RunConfig{Repo: "o/a", RepoID: "41"}, day)

	raw, err := json.Marshal(core.RunResumed{Config: core.RunConfig{Repo: "o/a", RepoID: "42"}})
	require.NoError(t, err)
	appendRaw(t, dir, day.Add(time.Minute), core.EventRunResumed, string(raw))

	run, ok := scanLog(filepath.Join(dir, store.LogFile))
	require.True(t, ok)

	assert.Equal(t, "42", run.cfg.RepoID)
	assert.Equal(t, day, run.started)
	assert.Equal(t, day.Add(time.Minute), run.last)
}

func TestLocateRun_PointerFollowedOffline(t *testing.T) {
	home := t.TempDir()
	day := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	key := runKey{Repo: "o/new", Milestone: "B"}

	old := writeIDRun(t, home, &core.RunConfig{Repo: "o/old", Milestone: "A", RepoID: "42", MilestoneNumber: 7}, day)

	loc, err := locateRun(t.Context(), &fakeIdentifier{repoID: "42", number: 7}, home, key)
	require.NoError(t, err)
	require.Equal(t, old, loc.Dir)

	assert.FileExists(t, filepath.Join(store.RunDir(home, key.Repo, key.Milestone), pointerFile))

	// The second time no question is asked and no log is scanned but the target's.
	ids := &fakeIdentifier{err: errors.New("offline")}

	other := writeIDRun(t, home, &core.RunConfig{Repo: "o/other", Milestone: "A", RepoID: "42", MilestoneNumber: 7}, day.Add(time.Hour))
	require.NotEqual(t, old, other)

	loc, err = locateRun(t.Context(), ids, home, key)
	require.NoError(t, err)
	require.NoError(t, loc.LookupErr)

	assert.Zero(t, ids.calls)
	assert.Equal(t, old, loc.Dir, "the pointer is followed, the newer run is not looked for")
	assert.Empty(t, loc.Others)
	require.NotNil(t, loc.Renamed)
	assert.Equal(t, runKey{Repo: "o/old", Milestone: "A"}, *loc.Renamed)
	assert.Equal(t, "42", loc.RepoID, "the IDs of the run are known, so run asks GitHub for none")
	assert.Equal(t, 7, loc.MilestoneNumber)
}

func TestLocateRun_RealLogBeatsPointer(t *testing.T) {
	home := t.TempDir()
	day := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	key := runKey{Repo: "o/new"}

	writeIDRun(t, home, &core.RunConfig{Repo: "o/old", RepoID: "42"}, day)

	_, err := locateRun(t.Context(), &fakeIdentifier{repoID: "42"}, home, key)
	require.NoError(t, err)

	realDir := writeIDRun(t, home, &core.RunConfig{Repo: "o/new", RepoID: "42"}, day.Add(-time.Hour))

	ids := &fakeIdentifier{repoID: "42"}

	loc, err := locateRun(t.Context(), ids, home, key)
	require.NoError(t, err)

	assert.Equal(t, realDir, loc.Dir)
	assert.Nil(t, loc.Renamed)
	assert.Zero(t, ids.calls)
}

func TestLocateRun_StalePointer(t *testing.T) {
	day := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	key := runKey{Repo: "o/new"}

	tests := []struct {
		breakIt func(t *testing.T, home, target string)
		name    string
	}{
		{name: "target gone", breakIt: func(t *testing.T, _, target string) {
			t.Helper()
			require.NoError(t, os.RemoveAll(target))
		}},
		{name: "target log gone", breakIt: func(t *testing.T, _, target string) {
			t.Helper()
			require.NoError(t, os.Remove(filepath.Join(target, store.LogFile)))
		}},
		{name: "target resumed with other IDs", breakIt: func(t *testing.T, _, target string) {
			t.Helper()

			raw, err := json.Marshal(core.RunResumed{Config: core.RunConfig{Repo: "o/old", RepoID: "99"}})
			require.NoError(t, err)
			appendRaw(t, target, day.Add(time.Minute), core.EventRunResumed, string(raw))
		}},
		{name: "target unreadable", breakIt: func(t *testing.T, _, target string) {
			t.Helper()
			require.NoError(t, os.WriteFile(filepath.Join(target, store.LogFile), []byte("not json\n"), 0o600))
		}},
		{name: "pointer is garbage", breakIt: func(t *testing.T, home, _ string) {
			t.Helper()
			require.NoError(t, os.WriteFile(filepath.Join(store.RunDir(home, key.Repo, ""), pointerFile), []byte("{"), 0o600))
		}},
		{name: "pointer leaves the state home", breakIt: func(t *testing.T, home, _ string) {
			t.Helper()
			require.NoError(t, os.WriteFile(filepath.Join(store.RunDir(home, key.Repo, ""), pointerFile),
				[]byte(`{"dir":"../x","repo_id":"42"}`), 0o600))
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			target := writeIDRun(t, home, &core.RunConfig{Repo: "o/old", RepoID: "42"}, day)

			_, err := locateRun(t.Context(), &fakeIdentifier{repoID: "42"}, home, key)
			require.NoError(t, err)

			// Another run of the repository that the rescan finds when the target is no good.
			good := writeIDRun(t, home, &core.RunConfig{Repo: "o/good", RepoID: "42"}, day.Add(time.Hour))

			tt.breakIt(t, home, target)

			ids := &fakeIdentifier{repoID: "42"}

			loc, err := locateRun(t.Context(), ids, home, key)
			require.NoError(t, err)

			assert.Positive(t, ids.calls, "a stale pointer is a miss: GitHub is asked")
			assert.Equal(t, good, loc.Dir, "the scan finds the right run, never the stale target")

			// And the pointer names it from now on.
			ids = &fakeIdentifier{err: errors.New("offline")}

			loc, err = locateRun(t.Context(), ids, home, key)
			require.NoError(t, err)

			assert.Zero(t, ids.calls)
			assert.Equal(t, good, loc.Dir)
		})
	}
}

func TestStatus_RenamedRun_SecondStatusNeedsNoGH(t *testing.T) {
	originRepo(t, "https://github.com/o/r.git")

	calls := fakeGH(t, renamedGH)
	home := stateHome(t)
	dir := writeIDRun(t, home, &core.RunConfig{Repo: "o/old", Milestone: "A", RepoID: "42", MilestoneNumber: 3}, time.Now())

	out, err := statusCmd(t, "o/r", "--milestone", "v1.0")
	require.NoError(t, err)
	require.Contains(t, out, dir)
	require.FileExists(t, calls)

	calls = fakeGH(t, "exit 1")

	out, err = statusCmd(t, "o/r", "--milestone", "v1.0")
	require.NoError(t, err)

	assert.Contains(t, out, dir)
	assert.Contains(t, out, "status: stopped without finishing")
	assert.NoFileExists(t, calls)
}

// appendRaw appends an event of type typ with the raw JSON payload to the log in dir, at time at.
func appendRaw(t *testing.T, dir string, at time.Time, typ core.EventType, payload string) {
	t.Helper()

	l, err := store.Open(dir, atClock(at))
	require.NoError(t, err)

	defer func() { require.NoError(t, l.Close()) }()

	_, err = l.Append(context.Background(), typ, []byte(payload))
	require.NoError(t, err)
}

// replayDir replays the log in dir.
func replayDir(t *testing.T, dir string) (core.State, error) {
	t.Helper()

	events, err := store.Load(filepath.Join(dir, store.LogFile))
	require.NoError(t, err)

	return replay(events)
}

// renamedGH answers gh for a repository with ID 42 and the milestones of milestonesScript, where "v1.0" is number 3.
const renamedGH = `case "$2" in
repos/*) echo 42; exit 0 ;;
esac
` + milestonesScript

func TestStatus_RenamedRun(t *testing.T) {
	day := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		name string
		args []string
	}{
		{name: "new names by title", args: []string{"o/r", "--milestone", "v1.0"}},
		{name: "new names by number", args: []string{"o/r", "--milestone", "3"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			originRepo(t, "https://github.com/o/r.git")
			fakeGH(t, renamedGH)

			home := stateHome(t)
			dir := writeIDRun(t, home, &core.RunConfig{Repo: "o/old", Milestone: "A", RepoID: "42", MilestoneNumber: 3}, day)

			out, err := statusCmd(t, tt.args...)
			require.NoError(t, err)

			assert.Contains(t, out, "Found the run under its old name")
			assert.Contains(t, out, dir)
			assert.Contains(t, out, "status: stopped without finishing")
			assert.NotContains(t, out, "No run yet")
		})
	}
}

func TestStatus_RenamedRun_ShowsNewNames(t *testing.T) {
	originRepo(t, "https://github.com/o/r.git")
	fakeGH(t, renamedGH)

	home := stateHome(t)
	writeIDRun(t, home, &core.RunConfig{Repo: "o/old", Milestone: "A", RepoID: "42", MilestoneNumber: 3}, time.Now())

	out, err := statusCmd(t, "o/r", "--milestone", "v1.0")
	require.NoError(t, err)

	assert.Contains(t, out, `Found the run under its old name: o/old, milestone "A", now o/r, milestone "v1.0".`)
	assert.Contains(t, out, "repo: o/r\n")
	assert.Contains(t, out, `scope: milestone "v1.0"`)
}

func TestStatus_CurrentNamesNeedNoGitHub(t *testing.T) {
	originRepo(t, "https://github.com/o/r.git")

	calls := fakeGH(t, "exit 1")
	home := stateHome(t)
	writeIDRun(t, home, &core.RunConfig{Repo: "o/r", Milestone: "v1.0", RepoID: "42", MilestoneNumber: 3}, time.Now())

	out, err := statusCmd(t, "o/r", "--milestone", "v1.0")
	require.NoError(t, err)

	assert.Contains(t, out, "status: stopped without finishing")
	assert.NoFileExists(t, calls)
}

func TestStatus_RenamedRun_LookupFails(t *testing.T) {
	originRepo(t, "https://github.com/o/r.git")
	fakeGH(t, "echo boom >&2; exit 1")

	home := stateHome(t)
	writeIDRun(t, home, &core.RunConfig{Repo: "o/old", RepoID: "42"}, time.Now())

	out, err := statusCmd(t, "o/r")
	require.NoError(t, err)

	assert.Contains(t, out, "No run yet for o/r.\n")
	assert.Contains(t, out, "could not be checked")
}

func TestStatus_NoRunAndNoRenamedRun(t *testing.T) {
	originRepo(t, "https://github.com/o/r.git")
	fakeGH(t, renamedGH)

	home := stateHome(t)
	writeIDRun(t, home, &core.RunConfig{Repo: "o/other", RepoID: "99"}, time.Now())

	out, err := statusCmd(t, "o/r")
	require.NoError(t, err)

	assert.Equal(t, "No run yet for o/r.\n", out)
}

func TestStatus_RunStartedUnderNewNameFoundByOldName(t *testing.T) {
	originRepo(t, "https://github.com/o/r.git")
	fakeGH(t, renamedGH)

	home := stateHome(t)
	dir := writeIDRun(t, home, &core.RunConfig{Repo: "o/r", Milestone: "v1.0", RepoID: "42", MilestoneNumber: 3}, time.Now())

	out, err := statusCmd(t, "o/old", "--milestone", "3")
	require.NoError(t, err)

	assert.Contains(t, out, dir)
	assert.Contains(t, out, "status: stopped without finishing")
}

func TestCurrentMilestone(t *testing.T) {
	s := &core.State{}
	s.Run.Config.Milestone = "A"
	assert.Equal(t, "A", currentMilestone(s))

	s.Backlog.Observed, s.Backlog.Milestone = true, "B"
	assert.Equal(t, "B", currentMilestone(s))

	s.Run.Config.Milestone = ""
	assert.Empty(t, currentMilestone(s))
}
