package claude

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestRuntime_PrepareFix(t *testing.T) {
	const prev = "result.1.md.prev-20261216T134353Z"

	tests := []struct {
		job     map[string]string // files in the job's tmp directory; nil for no job directory
		want    map[string]string // files in the job's tmp directory afterwards
		name    string
		dir     string // where the details go, below tmp
		wantErr bool
	}{
		{
			name: "result set aside", dir: "implement-issue/7",
			job: map[string]string{"implement-issue/7/result.md": "r", "implement-issue/7/log.md": "l"},
			want: map[string]string{
				"implement-issue/7/result.1.md": "r", "implement-issue/7/log.md": "l", "implement-issue/7/merge-fix-1.md": "details",
			},
		},
		{
			name: "in the other place", dir: "notes", job: map[string]string{"notes/result.md": "r"},
			want: map[string]string{"notes/result.1.md": "r", "notes/merge-fix-1.md": "details"},
		},
		{
			name: "done before", dir: "implement-issue/7",
			job:  map[string]string{"implement-issue/7/result.1.md": "r", "implement-issue/7/merge-fix-1.md": "old"},
			want: map[string]string{"implement-issue/7/result.1.md": "r", "implement-issue/7/merge-fix-1.md": "details"},
		},
		{
			name: "a file in the way is set aside", dir: "implement-issue/7",
			job: map[string]string{"implement-issue/7/result.md": "new", "implement-issue/7/result.1.md": "old"},
			want: map[string]string{
				"implement-issue/7/result.1.md": "new", "implement-issue/7/" + prev: "old", "implement-issue/7/merge-fix-1.md": "details",
			},
		},
		{
			name: "no notes yet", dir: "implement-issue/7", job: map[string]string{},
			want: map[string]string{"implement-issue/7/merge-fix-1.md": "details"},
		},
		{name: "no job directory", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			listRow(runner, r, `"state":"done","pid":1`)
			tmp := filepath.Join(r.jobDir("aaaa0007"), "tmp")

			if tt.job != nil {
				require.NoError(t, os.MkdirAll(tmp, 0o750))
			}

			for name, data := range tt.job {
				writeFile(t, data, tmp, filepath.FromSlash(name))
			}

			path, err := r.PrepareFix(t.Context(), core.PrepareFix{
				Issue: 7, ID: "aaaa0007", File: "merge-fix-1.md", Aside: "result.1.md", Details: "details",
			})

			if tt.wantErr {
				require.ErrorIs(t, err, core.ErrNotSent)
				require.ErrorIs(t, err, core.ErrWorkerGone, "no fix ever reaches it")
				assert.NoDirExists(t, tmp)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, filepath.Join(tmp, filepath.FromSlash(tt.dir), "merge-fix-1.md"), path)
			assert.Equal(t, tt.want, readTree(t, tmp))
		})
	}
}

func TestRuntime_PrepareFix_BadName(t *testing.T) {
	for _, name := range []string{"", "result.md", "../x.md", "a/b.md"} {
		t.Run(name, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			listRow(runner, r, `"state":"done","pid":1`)
			writeFile(t, "r", r.jobDir("aaaa0007"), "tmp", "implement-issue", "7", "result.md")

			_, err := r.PrepareFix(t.Context(), core.PrepareFix{Issue: 7, ID: "aaaa0007", File: name, Aside: "result.1.md"})
			require.ErrorIs(t, err, core.ErrNotSent)
		})
	}
}

// A worker whose turn does not end is not sent its pull request back: nothing in its notes is touched.
func TestRuntime_PrepareFix_Busy(t *testing.T) {
	tests := []struct {
		want error
		row  string
	}{
		{row: `"state":"working","pid":1`, want: ErrBusy},
		{row: `"state":"blocked","waitingFor":"permission prompt","pid":1`, want: ErrBusy},
		{row: "", want: ErrNotListed},
		{row: `"pid":1`, want: ErrNotListed},
	}

	for _, tt := range tests {
		t.Run(tt.row, func(t *testing.T) {
			r, runner := newTestRuntime(t)
			listRow(runner, r, tt.row)
			start := r.now()

			tmp := filepath.Join(r.jobDir("aaaa0007"), "tmp")
			writeFile(t, "r", tmp, "implement-issue", "7", "result.md")

			_, err := r.PrepareFix(t.Context(), core.PrepareFix{
				Issue: 7, ID: "aaaa0007", File: "merge-fix-1.md", Aside: "result.1.md", Details: "details",
			})
			require.ErrorIs(t, err, core.ErrNotSent)
			require.ErrorIs(t, err, tt.want)
			assert.Equal(t, map[string]string{"implement-issue/7/result.md": "r"}, readTree(t, tmp))

			if errors.Is(tt.want, ErrNotListed) {
				assert.Less(t, r.now().Sub(start), time.Minute, "not waited for")
				assert.ErrorIs(t, err, core.ErrWorkerGone)
			} else {
				assert.NotErrorIs(t, err, core.ErrWorkerGone, "tried again later")
			}
		})
	}
}

// listRow makes every list of the sessions show session aaaa0007 with fields, or no session when fields is empty.
func listRow(runner *MockRunner, r *Runtime, fields string) {
	list := "[]"
	if fields != "" {
		list = fmt.Sprintf(`[{"id":"aaaa0007","sessionId":"sid-7","kind":"background","cwd":%q,%s}]`, r.dir, fields)
	}

	runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(list)}, nil).Maybe()
}

// readTree returns the regular files below dir, by their path relative to dir with forward slashes, with their content.
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()

	files := make(map[string]string)

	tree := os.DirFS(dir)

	require.NoError(t, fs.WalkDir(tree, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		data, err := fs.ReadFile(tree, path)
		files[path] = string(data)

		return err
	}))

	return files
}

func TestRuntime_SendFix(t *testing.T) {
	const (
		done      = `"state":"done","pid":1,"cwd":"%DIR%/.claude/worktrees/issue-7"`
		working   = `"state":"working","pid":2,"cwd":"%DIR%/.claude/worktrees/issue-7"`
		stopped   = `"state":"done","cwd":"%DIR%"`
		blocked   = `"state":"blocked","waitingFor":"permission prompt","pid":1,"cwd":"%DIR%/.claude/worktrees/issue-7"`
		otherTree = `"state":"done","pid":1,"cwd":"%DIR%/.claude/worktrees/issue-70"`
		text      = "PR https://x/1 failed the merge gate (red, attempt 1/2)."
	)

	ok := &Output{Stdout: []byte("stopped aaaa0007")}
	woke := &Output{Stdout: []byte("note: woke session aaaa0007 with its saved options")}
	copied := &Output{Stdout: []byte("note: this started a copy as bbbb0001")}

	tests := []struct {
		wantErr error
		stop    *Output // nil when claude stop must not be called
		resume  *Output // nil when claude --resume must not be called
		name    string
		rows    []string
		removes bool
	}{
		// A question that the worker asked last does not matter: the fix goes to a worker that reported its result.
		{name: "delivered", rows: []string{done, stopped, working}, stop: ok, resume: woke},
		{name: "stopped before", rows: []string{stopped, working}, resume: woke},
		{name: "working", rows: []string{working}, wantErr: ErrBusy},
		{name: "waits for a permission", rows: []string{blocked}, wantErr: ErrBusy},
		{name: "gone", rows: []string{""}, wantErr: ErrBusy},
		{name: "another worktree", rows: []string{otherTree}, wantErr: ErrOtherCheckout},
		{name: "copied", rows: []string{done, stopped}, stop: ok, resume: copied, removes: true, wantErr: ErrCopied},
		{name: "not woken", rows: []string{done, stopped, stopped, stopped, stopped}, stop: ok, resume: woke, wantErr: ErrNotWoken},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, runner := newTestRuntime(t)

			for _, row := range tt.rows {
				list := "[]"
				if row != "" {
					list = fmt.Sprintf(`[{"id":"aaaa0007","sessionId":"sid-7","kind":"background",%s}]`, replaceDir(row, r.dir))
				}

				runner.EXPECT().Run(mock.Anything, r.dir, listArgs).Return(Output{Stdout: []byte(list)}, nil).Once()
			}

			if tt.stop != nil {
				runner.EXPECT().Run(mock.Anything, r.dir, []string{"stop", "aaaa0007"}).Return(*tt.stop, nil).Once()
			}

			if tt.resume != nil {
				runner.EXPECT().Run(mock.Anything, r.dir, []string{"--bg", "--resume", "sid-7", text}).Return(*tt.resume, nil).Once()
			}

			if tt.removes {
				runner.EXPECT().Run(mock.Anything, r.dir, []string{"stop", "bbbb0001"}).Return(Output{}, nil).Once()
				runner.EXPECT().Run(mock.Anything, r.dir, []string{"rm", "bbbb0001"}).Return(Output{}, nil).Once()
			}

			err := r.SendFix(t.Context(), core.DeliverFix{Issue: 7, ID: "aaaa0007", Worktree: "issue-7", Text: text})

			if tt.wantErr == nil {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.resume == nil, errors.Is(err, core.ErrNotSent))
		})
	}
}

// The result that a fix is for is set aside, but one that is still there, or put back, is not the fix's.
func TestRuntime_result_BeforeFix(t *testing.T) {
	r, _ := newTestRuntime(t)
	writeFile(t, "status: pr-open https://x/1", r.jobDir("aaaa0007"), "tmp", "implement-issue", "7", "result.md")

	path := filepath.Join(r.jobDir("aaaa0007"), "tmp", "implement-issue", "7", "result.md")
	written := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(path, written, written))

	w := core.Worker{Issue: 7, ID: "aaaa0007", Phase: core.PhaseStarted}

	_, found, err := r.result(&w)
	require.NoError(t, err)
	assert.True(t, found, "a worker that was not sent back")

	w.Fix.StartedAt = written.Add(time.Minute)

	_, found, err = r.result(&w)
	require.NoError(t, err)
	assert.False(t, found, "written before the fix")

	w.Fix.StartedAt = written

	_, found, err = r.result(&w)
	require.NoError(t, err)
	assert.True(t, found, "written with the fix")
}

// A worker is stopped to send it a fix. When that went wrong it waits for the user to paste the fix: it has not ended.
func TestRuntime_ObserveWorkers_StoppedForFix(t *testing.T) {
	r, runner := newTestRuntime(t)
	writeFile(t, `{"type":"assistant","timestamp":"2026-12-17T10:00:00Z","message":{"content":[{"type":"text","text":"Done."}]}}`,
		r.configDir, "projects", "p", "sid-7.jsonl")

	failed := core.Worker{Fix: core.Fix{Failure: "the session was not seen to go on"}}
	notSent := core.Worker{Fix: core.Fix{Failure: "the worker's turn has not ended", NotSent: true}}
	notSentLater := core.Worker{Fix: core.Fix{StartedAt: time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC), Failure: "busy", NotSent: true}}

	for _, row := range []string{`"state":"stopped"`, `"state":"done"`} {
		got := observeOne(t, r, runner, &failed, row)
		assert.Equal(t, core.WorkerIdle, got.State, row)

		got = observeOne(t, r, runner, &core.Worker{}, row)
		assert.Equal(t, core.WorkerEnded, got.State, row)

		for _, w := range []core.Worker{notSent, notSentLater} {
			got = observeOne(t, r, runner, &w, row)
			assert.Equal(t, core.WorkerEnded, got.State, "muster did not stop it: "+row)
			assert.Equal(t, core.EndStopped, got.EndState, row)
		}
	}
}

// A question from before a fix that did not reach the worker is not asked again: the worker waits for the user to paste
// the fix. One after the fix is.
func TestRuntime_ObserveWorkers_QuestionBeforeFix(t *testing.T) {
	asked := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	failure := "the session was not seen to go on"

	tests := []struct {
		name string
		want core.WorkerState
		fix  core.Fix
	}{
		{name: "fix after the question", fix: core.Fix{StartedAt: asked.Add(time.Minute), Failure: failure}, want: core.WorkerIdle},
		{name: "fix before the question", fix: core.Fix{StartedAt: asked.Add(-time.Minute), Failure: failure}, want: core.WorkerBlocked},
		{name: "fix delivered", fix: core.Fix{StartedAt: asked.Add(time.Minute)}, want: core.WorkerBlocked},
	}

	for _, tt := range tests {
		for _, row := range []string{`"state":"done","pid":1`, `"state":"done"`, `"state":"blocked","pid":1`} {
			t.Run(tt.name+" "+row, func(t *testing.T) {
				r, runner := newTestRuntime(t)
				writeFile(t, `{"type":"assistant","timestamp":"2026-12-17T10:00:00Z",`+
					`"message":{"content":[{"type":"text","text":"QUESTION: red or blue?"}]}}`,
					r.configDir, "projects", "p", "sid-7.jsonl")

				got := observeOne(t, r, runner, &core.Worker{Fix: tt.fix}, row)
				assert.Equal(t, tt.want, got.State)
			})
		}
	}
}
