package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/claude"
	"github.com/ksysoev/muster/pkg/store"
)

// world is a repository with its workers and its user, as the ports see them. Nothing in it needs a real time: things
// happen after a number of looks.
type world struct {
	// Forge is nil: only runs that merge use more of it than PullRequestState, see merger.
	core.Forge
	// blockers are the issues that block each open issue.
	blockers map[int][]int
	// followUps are the sources of the issues that are follow-ups, by issue. Their bodies name them.
	followUps map[int]int
	// outcome is what the worker of an issue reports, ResultPROpen when there is none.
	outcome map[int]core.ResultStatus
	// works is for how many looks a worker works, 2 when not set.
	works map[int]int
	// looks counts the looks at each worker that runs.
	looks map[int]int
	// prs are the pull requests that wait, by issue, with the number of looks at them.
	prs map[int]int
	// onBacklog, when set, is called before each read of the backlog with its number, from 1.
	onBacklog func(read int) error
	// closing are the merged issues that are still open, with the number of reads that still show them.
	closing map[int]int
	// started are the issues that got a worker, in order.
	started []int
	// find, when set, answers FindWorker.
	find func(issue int) (bool, error)
	// observedAt are the times of the looks at the workers.
	observedAt []time.Time
	// unknown is an issue of which nobody knows whether its worker was started.
	unknown int
	// refuse is an issue whose worker is refused.
	refuse int
	// mergeAfter is the number of looks at a pull request after which the user merges it.
	mergeAfter int
	// closeLate is how many reads after a merge still show its issue as open.
	closeLate int
	reads     int
	// startTakes is how long a start takes.
	startTakes time.Duration
	// most is the highest number of workers that ran at once.
	most int
}

// newWorld returns a world with these open issues and their blockers, whose pull requests are merged at the third look.
func newWorld(blockers map[int][]int) *world {
	return &world{
		blockers: maps.Clone(blockers), outcome: make(map[int]core.ResultStatus), works: make(map[int]int),
		looks: make(map[int]int), prs: make(map[int]int), closing: make(map[int]int), mergeAfter: 3,
	}
}

func (w *world) ReadBacklog(ctx context.Context, repo, _ string, _ int) (core.BacklogRead, error) {
	w.reads++

	if w.onBacklog != nil {
		if err := w.onBacklog(w.reads); err != nil {
			return core.BacklogRead{}, err
		}
	}

	for issue, left := range w.closing {
		if left == 0 {
			delete(w.blockers, issue)
			delete(w.closing, issue)
		} else {
			w.closing[issue]--
		}
	}

	open := slices.Sorted(maps.Keys(w.blockers))
	read := core.BacklogRead{Backlog: core.BacklogObserved{Repo: repo, Viewer: "me", OpenIssues: open, Tasks: open}}

	for _, issue := range open {
		task := core.TaskObserved{Number: issue, Title: "Issue"}

		for _, b := range w.blockers[issue] {
			_, isOpen := w.blockers[b]
			task.BlockedBy = append(task.BlockedBy, core.IssueRef{Repo: repo, Number: b, Open: isOpen})
		}

		if source, ok := w.followUps[issue]; ok {
			task.Labels, task.Body = []string{"follow-up"}, fmt.Sprintf("<!-- follow-up-of: #%d -->", source)
		}

		if _, ok := w.prs[issue]; ok {
			task.ClosingPRs = []core.PullRef{{Number: 100 + issue, Open: true}}
		}

		read.Tasks = append(read.Tasks, task)
	}

	return read, ctx.Err()
}

func (w *world) StartWorker( //nolint:gocritic // hugeParam: the signature is core.Runtime's
	_ context.Context, cmd core.StartWorker,
) (core.WorkerRef, error) {
	if cmd.Issue == w.refuse {
		return core.WorkerRef{}, errors.New("not trusted")
	}

	if cmd.Issue == w.unknown {
		w.unknown = 0

		return core.WorkerRef{}, fmt.Errorf("%w: no list", core.ErrStartUnknown)
	}

	time.Sleep(w.startTakes)

	w.started = append(w.started, cmd.Issue)
	w.looks[cmd.Issue] = 0
	w.most = max(w.most, len(w.looks))

	return core.WorkerRef{ID: "id-" + strconv.Itoa(cmd.Issue)}, nil
}

func (w *world) FindWorker(_ context.Context, cmd core.FindWorker) (core.WorkerRef, bool, error) {
	ok, err := w.find(cmd.Issue)
	if ok {
		w.looks[cmd.Issue] = 0
	}

	return core.WorkerRef{ID: "id-" + strconv.Itoa(cmd.Issue)}, ok, err
}

// ReadResults finds no result: in the world a result is found by a look at the workers.
func (*world) ReadResults(context.Context, []core.Worker) ([]core.WorkerFinished, error) {
	return nil, nil
}

func (w *world) ObserveWorkers(_ context.Context, workers []core.Worker) ([]core.Observation, error) {
	w.observedAt = append(w.observedAt, time.Now())

	var obs []core.Observation

	for i := range workers {
		issue, id := workers[i].Issue, workers[i].ID

		if _, ok := w.looks[issue]; !ok {
			obs = append(obs, core.Observation{Observed: core.WorkerObserved{Issue: issue, ID: id, State: core.WorkerEnded, EndState: core.EndGone}})

			continue
		}

		works, ok := w.works[issue]
		if !ok {
			works = 2
		}

		w.looks[issue]++

		if w.looks[issue] <= works {
			obs = append(obs, core.Observation{Observed: core.WorkerObserved{Issue: issue, ID: id, State: core.WorkerWorking}})

			continue
		}

		delete(w.looks, issue)

		result := &core.WorkerFinished{Issue: issue, ID: id, Status: core.ResultPROpen, Reason: "why"}
		if status, ok := w.outcome[issue]; ok {
			result.Status = status
		} else {
			result.PRURL = fmt.Sprintf("https://x/%d", issue)
			w.prs[issue] = 0
		}

		obs = append(obs, core.Observation{Finished: result})
	}

	return obs, nil
}

func (*world) KeepNotes(context.Context, core.KeepNotes) (core.NotesKept, error) {
	return core.NotesKept{Outcome: core.NotesNone}, nil
}

func (*world) RemoveWorker(context.Context, core.RemoveWorker) error { return nil }

func (*world) SendMessage(context.Context, core.SendMessage) error {
	return errors.New("nothing asks a question here")
}

func (*world) PrepareFix(context.Context, core.PrepareFix) (string, error) {
	return "", errors.New("nothing is sent back here")
}

func (*world) SendFix(context.Context, core.DeliverFix) error {
	return errors.New("nothing is sent back here")
}

func (w *world) PullRequestState(_ context.Context, _, url string) (core.PullRequestState, error) {
	issue, err := strconv.Atoi(url[strings.LastIndex(url, "/")+1:])
	if err != nil {
		return "", err
	}

	w.prs[issue]++

	if w.prs[issue] < w.mergeAfter {
		return core.PullRequestOpen, nil
	}

	delete(w.prs, issue)
	w.closing[issue] = w.closeLate

	return core.PullRequestMerged, nil
}

// run runs a new engine in w on s with parallel workers.
func (w *world) run(ctx context.Context, s core.Store, parallel int) error {
	cfg := testConfig()
	cfg.Parallel = parallel

	return New(w.config(s)).Run(ctx, cfg)
}

// config is the configuration of an engine in w that looks at everything every time, so that a run goes the same way
// however fast it is.
func (w *world) config(s core.Store) Config {
	return Config{
		Store: s, Tracker: w, Forge: w, Runtime: w, Hints: claude.Hints{},
		PollInterval: time.Millisecond, PullRequestInterval: time.Nanosecond, BacklogInterval: time.Nanosecond, inline: true,
	}
}

// replayStarts replays the log in s and returns the issues core asked to start, the issues the log has a start of and
// the last state.
func replayStarts(t *testing.T, s core.Store) (asked, recorded []string, state core.State) {
	t.Helper()

	events, err := s.ReadFrom(t.Context(), 0)
	require.NoError(t, err)

	for _, e := range events {
		var cmds []core.Command

		state, cmds, err = core.Reduce(state, e)
		require.NoError(t, err)

		for _, cmd := range cmds {
			if cmd.Type == core.CommandStartWorker {
				asked = append(asked, cmd.ID)
			}
		}

		if e.Type == core.EventWorkerStarting {
			for issue := range state.Workers {
				if state.Workers[issue].Phase == core.PhaseStarting {
					recorded = append(recorded, "start_worker/"+strconv.Itoa(issue))
				}
			}
		}
	}

	return asked, recorded, state
}

func TestEngine_Run_WholeQueue(t *testing.T) {
	// 1, 2 and 6 are free; 3 waits for 1, 4 for 2 and 3.
	queue := map[int][]int{1: nil, 2: nil, 3: {1}, 4: {2, 3}, 6: nil}

	tests := []struct {
		change  func(w *world)
		name    string
		reason  string
		started []int
		want    int // parallel, which must be reached and never exceeded
	}{
		{name: "one at a time", want: 1, started: []int{1, 2, 3, 4, 6}, reason: core.ReasonDone},
		{name: "two at once", want: 2, started: []int{1, 2, 6, 3, 4}, reason: core.ReasonDone},
		{name: "all at once", want: 3, started: []int{1, 2, 6, 3, 4}, reason: core.ReasonDone},
		{
			name: "GitHub closes the issues late", want: 3, started: []int{1, 2, 6, 3, 4}, reason: core.ReasonDone,
			change: func(w *world) { w.closeLate = 1 },
		},
		{
			name: "a failed issue blocks the rest", want: 3, started: []int{1, 2, 6}, reason: core.ReasonNothingReady,
			change: func(w *world) { w.outcome[1] = core.ResultFailed },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			w := newWorld(queue)
			if tt.name == "one at a time" {
				w.mergeAfter = 2
			}

			if tt.change != nil {
				tt.change(w)
			}

			s := store.NewMemory(fixedClock{})

			require.NoError(t, w.run(ctx, s, tt.want))

			asked, recorded, state := replayStarts(t, s)

			assert.Equal(t, tt.started, w.started)
			assert.Equal(t, tt.want, w.most)
			assert.Equal(t, recorded, asked, "a replay chooses the same issues in the same order")
			assert.Equal(t, tt.reason, state.Run.FinishReason)
		})
	}
}

// A refused start ends the run only after the workers that run have reached their end, and nothing else is started.
func TestEngine_Run_RefusedWhileOthersRun(t *testing.T) {
	w := newWorld(map[int][]int{1: nil, 2: nil, 3: nil})
	w.refuse = 2
	w.mergeAfter = 1000000

	s := store.NewMemory(fixedClock{})

	require.ErrorContains(t, w.run(t.Context(), s, 2), "failed to start a worker for issue #2: not trusted")

	_, _, state := replayStarts(t, s)
	assert.Equal(t, []int{1}, w.started)
	assert.Equal(t, core.ReasonNotStarted, state.Run.FinishReason)
	assert.Equal(t, core.CleanupDone, state.Workers[1].Cleanup)
}

// An issue whose blocker closes by itself starts although nothing in the run changed, and a read that finds nothing new
// records only that it was made.
func TestEngine_Run_BacklogReadOnSchedule(t *testing.T) {
	w := newWorld(map[int][]int{1: nil, 2: {9}})
	w.works[1] = 1000000
	w.outcome[2] = core.ResultStopped

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	w.onBacklog = func(read int) error {
		switch {
		case read == 1:
			w.blockers[9] = nil
		case read == 4:
			delete(w.blockers, 9)
		case len(w.started) == 2 && len(w.looks) == 1:
			cancel()
		}

		return nil
	}

	s := store.NewMemory(fixedClock{})
	cfg := testConfig()
	cfg.Parallel = 2
	// Issue 9 is somebody else's, so it is left alone.
	engine := w.config(s)
	engine.Tracker = assigned{world: w, issue: 9}

	require.NoError(t, New(engine).Run(ctx, cfg))
	assert.Equal(t, []int{1, 2}, w.started)

	events, err := s.ReadFrom(t.Context(), 0)
	require.NoError(t, err)

	tasks := 0

	for _, e := range events {
		if e.Type == core.EventTaskObserved {
			tasks++
		}
	}

	assert.Equal(t, 4, tasks, "three issues at first, and issue 2 once its blocker closed")
}

// assigned is a world in which issue belongs to somebody else.
type assigned struct {
	*world
	issue int
}

func (a assigned) ReadBacklog(ctx context.Context, repo, milestone string, number int) (core.BacklogRead, error) {
	read, err := a.world.ReadBacklog(ctx, repo, milestone, number)

	for i := range read.Tasks {
		if read.Tasks[i].Number == a.issue {
			read.Tasks[i].Assignees = []string{"you"}
		}
	}

	return read, err
}

// GitHub being away for a while ends no run that has something to go on with. Each failing call is recorded, and that
// it works again.
func TestEngine_Run_GitHubAway(t *testing.T) {
	w := newWorld(map[int][]int{1: nil, 2: {1}})
	w.onBacklog = func(read int) error {
		// The reads after each worker's end and each merge.
		if read > 1 && read%3 != 0 {
			return errors.New("no network")
		}

		return nil
	}

	s := store.NewMemory(fixedClock{})
	engine := w.config(s)
	engine.Forge = &flaky{world: w}

	require.NoError(t, New(engine).Run(t.Context(), testConfig()))

	_, _, state := replayStarts(t, s)
	assert.Equal(t, []int{1, 2}, w.started)
	assert.Equal(t, core.ReasonDone, state.Run.FinishReason)
	assert.Equal(t, core.CleanupDone, state.Workers[1].Cleanup, "the cleanup goes on once the pull request can be read")
	assert.Empty(t, state.Degraded, "every call works again")

	events, err := s.ReadFrom(t.Context(), 0)
	require.NoError(t, err)

	failed := make(map[string]int)

	for _, e := range events {
		if e.Type != core.EventProviderDegraded {
			continue
		}

		var p core.ProviderDegraded

		require.NoError(t, json.Unmarshal(e.Payload, &p))
		assert.Equal(t, core.ProviderGitHub, p.Provider)
		assert.Equal(t, "no network", p.Error)

		failed[p.Call]++
	}

	assert.Positive(t, failed[core.CallBacklog])
	assert.Positive(t, failed[core.CallPullRequests])
}

// flaky is a forge that fails every look but the third, the sixth and so on.
type flaky struct {
	*world
	looks int
}

func (f *flaky) PullRequestState(ctx context.Context, repo, url string) (core.PullRequestState, error) {
	f.looks++

	if f.looks%3 != 0 {
		return "", errors.New("no network")
	}

	return f.world.PullRequestState(ctx, repo, url)
}

// A run that is resumed keeps the workers that still run, reports those whose session is gone, waits for the pull
// requests that are open and never starts an issue twice.
func TestEngine_Run_ResumeParallel(t *testing.T) {
	w := newWorld(map[int][]int{1: nil, 2: nil, 3: nil, 4: {1}, 5: nil})
	w.works[1], w.works[2], w.works[3] = 1, 1000000, 1000000
	w.mergeAfter = 1000000

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	s := store.NewMemory(fixedClock{})

	// Interrupted once the pull request for issue 1 is open and issues 2 and 3 are worked on.
	w.onBacklog = func(int) error {
		if len(w.started) == 3 {
			cancel()
		}

		return nil
	}

	require.NoError(t, w.run(ctx, s, 2))
	require.Equal(t, []int{1, 2, 3}, w.started)

	// Meanwhile the session of issue 2 goes away, leaving a pull request, and issue 5 gets one from somebody else.
	delete(w.looks, 2)
	w.prs[2], w.prs[5] = 0, 0
	w.works[3] = 2
	w.outcome[3] = core.ResultStopped
	w.mergeAfter = 5

	merge := w.reads + 20
	w.onBacklog = func(read int) error {
		if read == merge {
			delete(w.prs, 2)
			w.closing[2] = 0
		}

		return nil
	}

	require.NoError(t, w.run(t.Context(), s, 2))

	_, _, state := replayStarts(t, s)
	assert.Equal(t, []int{1, 2, 3, 4}, w.started)
	assert.Equal(t, core.EndGone, state.Workers[2].EndState)
	assert.Equal(t, core.ResultStopped, state.Workers[3].Result.Status)
	assert.Equal(t, core.PullRequestMerged, state.Workers[4].PullRequest)
	assert.Equal(t, core.ReasonDone, state.Run.FinishReason)
	assert.GreaterOrEqual(t, w.reads, merge, "the run waited for the pull request of the worker that is gone")
}

// A start that nobody can tell the outcome of ends no run that has other workers: its session is looked for until it is
// known whether there is one.
func TestEngine_Run_StartUnknownWhileOthersRun(t *testing.T) {
	for _, found := range []bool{true, false} {
		t.Run(fmt.Sprintf("found %t", found), func(t *testing.T) {
			w := newWorld(map[int][]int{1: nil, 2: nil, 3: nil})
			w.works[1] = 10
			w.unknown = 2

			finds := 0
			w.find = func(int) (bool, error) {
				finds++

				if finds < 3 {
					return false, errors.New("no list")
				}

				return found, nil
			}

			s := store.NewMemory(fixedClock{})

			require.NoError(t, w.run(t.Context(), s, 2))

			_, _, state := replayStarts(t, s)
			assert.Equal(t, core.ReasonDone, state.Run.FinishReason)
			assert.Equal(t, 2, w.most, "the worker that may run takes up a slot")
			assert.Equal(t, core.PullRequestMerged, state.Workers[2].PullRequest)

			if found {
				assert.Equal(t, []int{1, 3}, w.started, "issue 2 is not started again")
			} else {
				assert.Equal(t, []int{1, 2, 3}, w.started)
			}
		})
	}
}

// A run that has nothing to watch does not wait for a backlog that stays unreadable.
func TestEngine_Run_BacklogGone(t *testing.T) {
	w := newWorld(map[int][]int{1: nil, 2: nil})
	w.outcome[1] = core.ResultStopped
	w.onBacklog = func(read int) error {
		if read > 1 && len(w.looks) == 0 {
			return errors.New("milestone not found")
		}

		return nil
	}

	s := store.NewMemory(fixedClock{})

	require.ErrorContains(t, w.run(t.Context(), s, 1), "milestone not found")

	_, _, state := replayStarts(t, s)
	assert.Equal(t, core.ReasonError, state.Run.FinishReason)
	assert.Equal(t, []int{1}, w.started)
}

// The URL a worker reports is written by a model. One that names no pull request is not waited for.
func TestEngine_Run_NoSuchPullRequest(t *testing.T) {
	w := newWorld(map[int][]int{1: nil})
	s := store.NewMemory(fixedClock{})
	engine := w.config(s)
	engine.Forge = noPullRequest{}
	w.onBacklog = func(int) error {
		delete(w.prs, 1)

		return nil
	}

	require.NoError(t, New(engine).Run(t.Context(), testConfig()))

	_, _, state := replayStarts(t, s)
	assert.Equal(t, core.PullRequestNone, state.Workers[1].PullRequest)
	assert.Equal(t, core.CleanupSkipped, state.Workers[1].Cleanup)
}

// noPullRequest is a forge without pull requests.
type noPullRequest struct{ core.Forge }

func (noPullRequest) PullRequestState(context.Context, string, string) (core.PullRequestState, error) {
	return "", core.ErrNoPullRequest
}

// Two looks at the workers are never closer than PollInterval, also after starts that took long: an end is only believed
// when both see it.
func TestEngine_Run_TimeBetweenLooks(t *testing.T) {
	w := newWorld(map[int][]int{1: nil, 2: nil})
	w.startTakes = 30 * time.Millisecond

	engine := w.config(store.NewMemory(fixedClock{}))
	engine.PollInterval = 20 * time.Millisecond
	cfg := testConfig()
	cfg.Parallel = 2

	require.NoError(t, New(engine).Run(t.Context(), cfg))
	require.Greater(t, len(w.observedAt), 2)

	for i := 1; i < len(w.observedAt); i++ {
		assert.GreaterOrEqual(t, w.observedAt[i].Sub(w.observedAt[i-1]), engine.PollInterval)
	}
}

// Several events of one look may lead to the same start. It is made once.
func TestEngine_Run_SameDecisionTwice(t *testing.T) {
	w := newWorld(map[int][]int{1: nil, 2: nil, 3: nil, 4: nil})
	w.unknown = 3

	s := store.NewMemory(fixedClock{})
	engine := w.config(s)
	engine.BacklogInterval = time.Hour
	engine.Tracker = &awayOnce{world: w}
	cfg := testConfig()
	cfg.Parallel = 4

	finds := 0
	w.find = func(int) (bool, error) {
		finds++

		if finds == 1 {
			return false, errors.New("no list")
		}

		return true, nil
	}

	require.NoError(t, New(engine).Run(t.Context(), cfg))
	assert.Equal(t, []int{1, 2, 4}, w.started)
}

// After a merge the backlog is read often until the issue is closed, however long the usual interval is.
func TestEngine_Run_IssueClosesLate(t *testing.T) {
	w := newWorld(map[int][]int{1: nil, 2: {1}})
	w.closeLate = 3

	s := store.NewMemory(fixedClock{})
	engine := w.config(s)
	engine.BacklogInterval = time.Hour

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	require.NoError(t, New(engine).Run(ctx, testConfig()))
	assert.Equal(t, []int{1, 2}, w.started)
}

// A look that has no time for every pull request goes on next time where it stopped.
func TestEngine_Run_ManyPullRequests(t *testing.T) {
	w := newWorld(map[int][]int{1: nil, 2: nil, 3: nil})
	s := store.NewMemory(fixedClock{})
	engine := w.config(s)
	engine.PullRequestsTimeout = 30 * time.Millisecond
	engine.Forge = &slow{world: w}
	cfg := testConfig()
	cfg.Parallel = 3

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	require.NoError(t, New(engine).Run(ctx, cfg))

	_, _, state := replayStarts(t, s)
	assert.Equal(t, core.ReasonDone, state.Run.FinishReason)
	assert.Equal(t, core.PullRequestMerged, state.Workers[3].PullRequest)
}

// slow is a forge on which only the pull request of issue 3 is ever merged before those of 1 and 2, whose reads take
// nearly all the time of a look.
type slow struct{ *world }

func (f *slow) PullRequestState(ctx context.Context, repo, url string) (core.PullRequestState, error) {
	_, third := f.prs[3]
	if strings.HasSuffix(url, "/3") || !third {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}

		return f.world.PullRequestState(ctx, repo, url)
	}

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(20 * time.Millisecond):
		return core.PullRequestOpen, nil
	}
}

// awayOnce is a world whose second read of the backlog fails.
type awayOnce struct{ *world }

func (a *awayOnce) ReadBacklog(ctx context.Context, repo, milestone string, number int) (core.BacklogRead, error) {
	if a.reads == 1 {
		a.reads++

		return core.BacklogRead{}, errors.New("no network")
	}

	return a.world.ReadBacklog(ctx, repo, milestone, number)
}

// Starts that stay unclear do not keep each other's run alive.
func TestEngine_Run_OnlyUnclearStarts(t *testing.T) {
	w := newWorld(map[int][]int{1: nil, 2: nil, 3: nil})
	w.outcome[1] = core.ResultStopped
	w.find = func(int) (bool, error) { return false, errors.New("no list") }

	s := store.NewMemory(fixedClock{})
	engine := w.config(s)
	engine.Runtime = unclear{world: w}
	cfg := testConfig()
	cfg.Parallel = 3

	require.ErrorContains(t, New(engine).Run(t.Context(), cfg), "no list")
	assert.Equal(t, []int{1}, w.started)
}

// unclear is a world in which only the start of issue 1 has a clear outcome.
type unclear struct{ *world }

//nolint:gocritic // hugeParam: the signature is core.Runtime's
func (u unclear) StartWorker(ctx context.Context, cmd core.StartWorker) (core.WorkerRef, error) {
	if cmd.Issue != 1 {
		return core.WorkerRef{}, core.ErrStartUnknown
	}

	return u.world.StartWorker(ctx, cmd)
}
