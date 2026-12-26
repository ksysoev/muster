package kiro

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// questionID is the session id of the question fixture, and of the resumed ones.
const questionID = "sess_aaaa0002-0000-4000-8000-000000000002"

// askingWorker starts the worker for issue 7 with the question fixture, waits until it has ended its turn and returns
// the time of its question, as ObserveWorkers reports it.
func (tr *testRepo) askingWorker(t *testing.T) time.Time {
	t.Helper()

	tr.start(t, "question", "0")
	tr.awaitExit(t)

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker(questionID, time.Now())})
	require.NoError(t, err)
	require.Len(t, obs, 1)
	require.Equal(t, core.WorkerBlocked, obs[0].Observed.State)

	return obs[0].Observed.AskedAt
}

// resumeWith makes the next kiro-cli chat write the file stream, which stays running for sleep seconds and exits with
// exit, and log its arguments. It returns the path of the log.
func resumeWith(t *testing.T, stream, sleep, exit string) string {
	t.Helper()

	log := filepath.Join(t.TempDir(), "args")
	t.Setenv("FAKE_LOG", log)
	t.Setenv("FAKE_STREAM", stream)
	t.Setenv("FAKE_SLEEP", sleep)
	t.Setenv("FAKE_EXIT", exit)

	return log
}

// streamFor writes lines, one event each, to a new file and returns its path.
func streamFor(t *testing.T, lines ...string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "stream.jsonl")
	writeFile(t, strings.Join(lines, "\n")+"\n", path)

	return path
}

// resumedFor returns a stream of a run that resumed the session id: it takes the message and ends its turn.
func resumedFor(t *testing.T, id string) string {
	t.Helper()

	return streamFor(t,
		`{"type":"runStarted","data":{}}`,
		`{"type":"sessionUpdate","data":{"sessionId":"`+id+`","update":{"_meta":{"kiro":{"kind":"user_message_id_assigned"}}}}}`,
		`{"type":"runFinished","data":{"sessionId":"`+id+`","status":"success","stopReason":"end_turn","finalText":"Fixed."}}`,
	)
}

// pid returns the process id in the job of the worker for issue 7.
func (tr *testRepo) pid(t *testing.T) int {
	t.Helper()

	j, err := readJob(tr.r.jobDir("issue-7"))
	require.NoError(t, err)

	return j.PID
}

// killResumedAtEnd kills the kiro-cli that the job of the worker for issue 7 names when the test ends, unless it is
// still first, which was started by the test and is killed then already.
func (tr *testRepo) killResumedAtEnd(t *testing.T, first int) {
	t.Helper()

	if pid := tr.pid(t); pid != first {
		killAtEnd(t, pid)
	}
}

// streamOf returns the content and the time of the stream of the worker for issue 7.
func (tr *testRepo) streamOf(t *testing.T) (string, time.Time) {
	t.Helper()

	path := filepath.Join(tr.r.jobDir("issue-7"), streamFile)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	info, err := os.Stat(path)
	require.NoError(t, err)

	return string(data), info.ModTime()
}

// setTrust records flag as the trust flag in the job of the worker for issue 7.
func (tr *testRepo) setTrust(t *testing.T, flag string) {
	t.Helper()

	dir := tr.r.jobDir("issue-7")
	j, err := readJob(dir)
	require.NoError(t, err)

	j.TrustFlag = flag
	require.NoError(t, writeJob(dir, &j))
}

func TestRuntime_SendMessage_Sent(t *testing.T) {
	tests := []struct {
		name      string
		trust     string
		wantTrust string
		opts      Options
		keep      bool
	}{
		{name: "trusts what the worker was started with", keep: true, wantTrust: "--trust-all-tools"},
		{
			name: "a run trusts its own settings, not the job's", opts: Options{TrustTools: []string{"read"}},
			trust: "--trust-all-tools", wantTrust: "--trust-tools=read",
		},
		{name: "a run resumes a job of an older muster", trust: "", wantTrust: "--trust-all-tools"},
		{
			name: "without the settings it trusts the tools of the job",
			opts: Options{TrustTools: []string{"read"}, TrustFromJob: true}, trust: "--trust-tools=fs_read,@git/status",
			wantTrust: "--trust-tools=fs_read,@git/status",
		},
		{
			name: "without the settings it trusts all when the job does", opts: Options{TrustFromJob: true}, keep: true,
			wantTrust: "--trust-all-tools",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			askedAt := tr.askingWorker(t)

			if !tt.keep {
				tr.setTrust(t, tt.trust)
			}

			tr.r.opts = tt.opts

			before, _ := tr.streamOf(t)
			first, err := readJob(tr.r.jobDir("issue-7"))
			require.NoError(t, err)

			log := resumeWith(t, fixture(t, "resumed"), "0", "0")

			err = tr.r.SendMessage(t.Context(), core.SendMessage{ID: questionID, Worktree: "issue-7", Issue: 7, Text: "blue", AskedAt: askedAt})
			tr.killResumedAtEnd(t, first.PID)
			require.NoError(t, err)

			tr.awaitExit(t)

			args, err := os.ReadFile(log)
			require.NoError(t, err)

			want := []string{
				tr.r.worktreePath("issue-7"), "chat", "--resume-id", questionID, "--no-interactive", "--agent-engine=v3",
				"--output-format", "stream-json", tt.wantTrust, answerIntro + "blue",
			}
			assert.Equal(t, strings.Join(want, "\n")+"\n", string(args))

			resumed, err := os.ReadFile(fixture(t, "resumed"))
			require.NoError(t, err)

			after, _ := tr.streamOf(t)
			assert.Equal(t, before+string(resumed), after, "the run writes to the end of the stream")

			j, err := readJob(tr.r.jobDir("issue-7"))
			require.NoError(t, err)
			assert.NotEqual(t, first.PID, j.PID, "the job names the resumed run")
			assert.Equal(t, first.StartedAt, j.StartedAt)
		})
	}
}

// The engine is named only for a worker whose own stream says that it runs on v3, also one of an older muster.
func TestRuntime_SendFix_Engine(t *testing.T) {
	const v2ID = "4ea434ea-dbc8-450c-b91d-e877c4d70e45"

	tests := []struct {
		name    string
		id      string
		started string
		named   bool
	}{
		{name: "runs on v3", id: questionID, started: `{"type":"runStarted","data":{"engine":"v3"}}`, named: true},
		{name: "runs on v2", id: v2ID, started: `{"type":"runStarted","data":{"engine":"v2"}}`},
		{name: "does not say", id: questionID, started: `{"type":"runStarted","data":{}}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			dir := tr.r.jobDir("issue-7")

			require.NoError(t, os.MkdirAll(tr.r.worktreePath("issue-7"), 0o750))
			// What a later run says does not count: the session stays with its first engine.
			writeFile(t, strings.Join([]string{
				tt.started,
				`{"type":"runFinished","data":{"sessionId":"` + tt.id + `","status":"success","finalText":"Done."}}`,
				`{"type":"runStarted","data":{"engine":"v3"}}`,
				`{"type":"runFinished","data":{"sessionId":"` + tt.id + `","status":"success","finalText":"Done."}}`,
			}, "\n")+"\n", dir, streamFile)
			require.NoError(t, writeJob(dir, &job{
				Worktree: "issue-7", WorktreePath: tr.r.worktreePath("issue-7"), SessionID: tt.id, Issue: 7,
			}))

			log := resumeWith(t, resumedFor(t, tt.id), "0", "0")

			err := tr.r.SendFix(t.Context(), core.DeliverFix{ID: tt.id, Worktree: "issue-7", Text: "fix it"})
			tr.killResumedAtEnd(t, 0)
			require.NoError(t, err)

			tr.awaitExit(t)

			want := []string{tr.r.worktreePath("issue-7"), "chat", "--resume-id", tt.id, "--no-interactive"}
			if tt.named {
				want = append(want, "--agent-engine=v3")
			}

			want = append(want, "--output-format", "stream-json", "--trust-all-tools", "fix it")
			assert.Equal(t, strings.Join(want, "\n")+"\n", readOr(log))
		})
	}
}

// A kiro-cli that lost the engine since the worker was started takes no message, and the reason says what to do. What an
// earlier run wrote to the error file is not taken for the reason.
func TestRuntime_SendMessage_NoEngine(t *testing.T) {
	tr := newTestRepo(t)
	askedAt := tr.askingWorker(t)
	first := tr.pid(t)
	cmd := core.SendMessage{ID: questionID, Worktree: "issue-7", Issue: 7, Text: "blue", AskedAt: askedAt}
	before, _ := tr.streamOf(t)

	resumeWith(t, "", "0", "0")
	t.Setenv("FAKE_NO_ENGINE", "1")

	err := tr.r.SendMessage(t.Context(), cmd)
	tr.killResumedAtEnd(t, first)
	require.ErrorIs(t, err, core.ErrNotSent)
	require.ErrorIs(t, err, ErrNoEngine)

	after, _ := tr.streamOf(t)
	assert.Equal(t, before, after, "the stream is put back")

	t.Setenv("FAKE_NO_ENGINE", "")
	t.Setenv("FAKE_STDERR", "error: something broke")
	t.Setenv("FAKE_EXIT", "1")

	err = tr.r.SendMessage(t.Context(), cmd)
	tr.killResumedAtEnd(t, first)
	require.ErrorIs(t, err, core.ErrNotSent)
	require.NotErrorIs(t, err, ErrNoEngine)
	require.ErrorContains(t, err, "error: something broke")
}

// The v3 engine is not blamed for a worker that runs on another one.
func TestNotTaken_OtherEngine(t *testing.T) {
	stderr := filepath.Join(t.TempDir(), stderrFile)
	writeFile(t, "error: ACP initialize failed\n", stderr)

	require.ErrorIs(t, notTaken(&resumed{}, stderr, &streamState{engine: "v3"}), ErrEngineFailed)
	require.EqualError(t, notTaken(&resumed{}, stderr, &streamState{engine: "v2"}),
		"kiro-cli exited before it took the message: error: ACP initialize failed")
}

func TestRuntime_SendMessage_RepeatAfterSuccess(t *testing.T) {
	tr := newTestRepo(t)
	askedAt := tr.askingWorker(t)
	log := resumeWith(t, fixture(t, "resumed"), "30", "0")
	cmd := core.SendMessage{ID: questionID, Worktree: "issue-7", Issue: 7, Text: "blue", AskedAt: askedAt}

	first := tr.pid(t)
	err := tr.r.SendMessage(t.Context(), cmd)
	tr.killResumedAtEnd(t, first)
	require.NoError(t, err)

	obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker(questionID, time.Now())})
	require.NoError(t, err)
	require.Len(t, obs, 1)
	assert.Equal(t, core.WorkerWorking, obs[0].Observed.State, "the resumed run is the worker working")

	require.NoError(t, os.Remove(log))

	err = tr.r.SendMessage(t.Context(), cmd)
	require.ErrorIs(t, err, core.ErrNotSent)
	require.ErrorIs(t, err, ErrNotAsking)
	assert.NoFileExists(t, log, "nothing is started while the turn goes on")

	j, err := readJob(tr.r.jobDir("issue-7"))
	require.NoError(t, err)
	require.NoError(t, syscall.Kill(-j.PID, syscall.SIGKILL))
	tr.awaitExit(t)

	cmd.AskedAt = time.Time{}
	err = tr.r.SendMessage(t.Context(), cmd)
	require.ErrorIs(t, err, core.ErrNotSent)
	require.ErrorIs(t, err, ErrNotAsking, "the last message is no question")
	assert.NoFileExists(t, log)
}

func TestRuntime_SendMessage_NotSent(t *testing.T) {
	tests := []struct {
		stream func(t *testing.T) string
		name   string
		stderr string
		want   string
	}{
		{
			name: "the session is not found",
			stream: func(t *testing.T) string {
				t.Helper()

				return fixture(t, "resume-failed")
			},
			stderr: "error: ACP load_session failed",
			want:   "kiro-cli exited before it took the message: Session '" + questionID + "' not found",
		},
		{
			name: "it writes nothing",
			stream: func(t *testing.T) string {
				t.Helper()

				return streamFor(t, `{"type":"runStarted","data":{}}`)
			},
			stderr: "error: something broke",
			want:   "kiro-cli exited before it took the message: error: something broke",
		},
		{
			name: "it fails after it loaded the session",
			stream: func(t *testing.T) string {
				t.Helper()

				return streamFor(t, `{"type":"runStarted","data":{}}`,
					`{"type":"sandboxStatus","data":{"sessionId":"`+questionID+`","status":"disabled"}}`,
					`{"type":"runError","data":{"sessionId":"`+questionID+`","stage":"prompt","message":"throttled"}}`)
			},
			want: "kiro-cli exited before it took the message: throttled",
		},
		{
			name: "its turn fails before it took the message",
			stream: func(t *testing.T) string {
				t.Helper()

				return streamFor(t, `{"type":"runStarted","data":{}}`,
					`{"type":"sandboxStatus","data":{"sessionId":"`+questionID+`","status":"disabled"}}`,
					`{"type":"runFinished","data":{"sessionId":"`+questionID+`","status":"error","finalText":""}}`)
			},
			want: "kiro-cli exited before it took the message: the turn finished with status error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			tr.askingWorker(t)

			// An older time tells a stream that was put back from one that was only written.
			old := time.Now().Add(-time.Hour).Truncate(time.Second)
			stream := filepath.Join(tr.r.jobDir("issue-7"), streamFile)
			require.NoError(t, os.Chtimes(stream, old, old))

			before, beforeTime := tr.streamOf(t)
			resumeWith(t, tt.stream(t), "0", "1")
			t.Setenv("FAKE_STDERR", tt.stderr)

			first := tr.pid(t)
			err := tr.r.SendMessage(t.Context(), core.SendMessage{ID: questionID, Worktree: "issue-7", Issue: 7, Text: "blue", AskedAt: old})
			tr.killResumedAtEnd(t, first)

			require.ErrorIs(t, err, core.ErrNotSent)
			require.ErrorContains(t, err, tt.want)

			after, afterTime := tr.streamOf(t)
			assert.Equal(t, before, after, "the stream is put back")
			assert.True(t, beforeTime.Equal(afterTime), "the time of the stream is put back")

			obs, err := tr.r.ObserveWorkers(t.Context(), []core.Worker{worker(questionID, time.Now())})
			require.NoError(t, err)
			require.Len(t, obs, 1)
			assert.Equal(t, core.WorkerBlocked, obs[0].Observed.State)
			assert.True(t, old.Equal(obs[0].Observed.AskedAt), "the worker asks the same question")
		})
	}
}

func TestRuntime_SendMessage_MaybeSent(t *testing.T) {
	loaded := `{"type":"sandboxStatus","data":{"sessionId":"` + questionID + `","status":"disabled"}}`

	tests := []struct {
		name   string
		sleep  string
		exit   string
		want   string
		lines  []string
		unread bool
	}{
		{
			name: "it exits after it loaded the session", sleep: "0", exit: "1",
			lines: []string{`{"type":"runStarted","data":{}}`, loaded},
			want:  "kiro-cli exited without saying that it took the message",
		},
		{
			name: "it says nothing in time", sleep: "30", exit: "0",
			lines: []string{`{"type":"runStarted","data":{}}`},
			want:  "did not say within 300ms that it took the message",
		},
		{
			name: "ps cannot read its arguments", sleep: "30", exit: "0", unread: true,
			lines: []string{`{"type":"runStarted","data":{}}`},
			want:  "did not say within 300ms that it took the message",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			tr.r.acceptWait = 300 * time.Millisecond
			tr.askingWorker(t)
			before, _ := tr.streamOf(t)
			resumeWith(t, streamFor(t, tt.lines...), tt.sleep, tt.exit)

			if tt.unread {
				tr.r.runner = unreadPS{Runner: tr.r.runner}
			}

			first := tr.pid(t)
			err := tr.r.SendMessage(t.Context(), core.SendMessage{ID: questionID, Worktree: "issue-7", Issue: 7, Text: "blue"})
			tr.killResumedAtEnd(t, first)

			require.Error(t, err)
			require.NotErrorIs(t, err, core.ErrNotSent, "the answer may have arrived")
			require.ErrorContains(t, err, tt.want)

			after, _ := tr.streamOf(t)
			assert.Equal(t, before+strings.Join(tt.lines, "\n")+"\n", after, "the stream is left as it is")
		})
	}
}

func TestRuntime_SendMessage_Busy(t *testing.T) {
	tests := []struct {
		run  func(t *testing.T, tr *testRepo)
		name string
	}{
		{
			name: "its kiro-cli runs",
			run: func(t *testing.T, tr *testRepo) {
				t.Helper()
				tr.start(t, "question", "30")
			},
		},
		{
			// That is also how a Kiro worker waits for a permission: only an interactive session asks for one.
			name: "the user resumed the session",
			run: func(t *testing.T, tr *testRepo) {
				t.Helper()

				tr.askingWorker(t)

				devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
				require.NoError(t, err)

				defer func() { _ = devNull.Close() }()

				env := append(os.Environ(), "FAKE_SLEEP=30", "FAKE_STREAM=", "FAKE_LOG=")
				pid, err := tr.r.runner.Start(tr.r.worktreePath("issue-7"), []string{"chat", "--resume-id", questionID}, env, devNull, devNull)
				require.NoError(t, err)
				killAtEnd(t, pid)
			},
		},
		{
			// A session the user resumed would be missed: the recorded process id is never its.
			name: "the processes cannot be listed",
			run: func(t *testing.T, tr *testRepo) {
				t.Helper()

				tr.askingWorker(t)
				t.Setenv("PATH", t.TempDir())
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			tt.run(t, tr)

			before, _ := tr.streamOf(t)
			log := resumeWith(t, fixture(t, "resumed"), "0", "0")

			err := tr.r.SendMessage(t.Context(), core.SendMessage{ID: questionID, Worktree: "issue-7", Issue: 7, Text: "blue"})
			require.ErrorIs(t, err, core.ErrNotSent)
			require.ErrorIs(t, err, ErrNotAsking)

			err = tr.r.SendFix(t.Context(), core.DeliverFix{ID: questionID, Worktree: "issue-7", Issue: 7, Text: "PR x"})
			require.ErrorIs(t, err, core.ErrNotSent)
			require.ErrorIs(t, err, ErrBusy)

			assert.NoFileExists(t, log, "nothing is started")

			after, _ := tr.streamOf(t)
			assert.Equal(t, before, after)
		})
	}
}

func TestRuntime_SendMessage_NotAsking(t *testing.T) {
	tests := []struct {
		setup func(t *testing.T, tr *testRepo) core.SendMessage
		name  string
	}{
		{
			name: "it wrote something since",
			setup: func(t *testing.T, tr *testRepo) core.SendMessage {
				t.Helper()

				askedAt := tr.askingWorker(t)

				return core.SendMessage{ID: questionID, Worktree: "issue-7", Issue: 7, Text: "blue", AskedAt: askedAt.Add(-time.Second)}
			},
		},
		{
			name: "it asks nothing",
			setup: func(t *testing.T, tr *testRepo) core.SendMessage {
				t.Helper()

				ref := tr.start(t, "done", "0")
				tr.awaitExit(t)

				return core.SendMessage{ID: ref.ID, Worktree: "issue-7", Issue: 7, Text: "blue"}
			},
		},
		{
			name: "the user answered in a session of their own",
			setup: func(t *testing.T, tr *testRepo) core.SendMessage {
				t.Helper()

				tr.askingWorker(t)

				old := time.Now().Add(-time.Hour)
				require.NoError(t, os.Chtimes(filepath.Join(tr.r.jobDir("issue-7"), streamFile), old, old))
				writeFile(t, "status: pr-open https://github.com/o/repo/pull/40\n", tr.r.JobNotes("issue-7", 7), "result.md")

				return core.SendMessage{ID: questionID, Worktree: "issue-7", Issue: 7, Text: "blue"}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			cmd := tt.setup(t, tr)
			log := resumeWith(t, fixture(t, "resumed"), "0", "0")

			err := tr.r.SendMessage(t.Context(), cmd)

			require.ErrorIs(t, err, core.ErrNotSent)
			require.ErrorIs(t, err, ErrNotAsking)
			assert.NoFileExists(t, log, "nothing is started")
		})
	}
}

func TestRuntime_SendMessage_Refused(t *testing.T) {
	tests := []struct {
		change  func(t *testing.T, tr *testRepo)
		wantErr error
		name    string
		text    string
		id      string
		want    string
	}{
		{
			name: "too long", text: strings.Repeat("a", maxArgument-len(answerIntro)+1), wantErr: ErrTooLong,
			want: "the message is too long for an argument of kiro-cli: 120001 bytes, at most 120000",
		},
		{name: "unknown session", id: "sess_other", want: "no job of session sess_other"},
		{
			name: "the worktree is gone", want: "is gone",
			change: func(t *testing.T, tr *testRepo) {
				t.Helper()
				require.NoError(t, os.RemoveAll(tr.r.worktreePath("issue-7")))
			},
		},
		{
			name: "the job names another worktree", want: "names the worktree",
			change: func(t *testing.T, tr *testRepo) {
				t.Helper()

				dir := tr.r.jobDir("issue-7")
				j, err := readJob(dir)
				require.NoError(t, err)

				j.WorktreePath = tr.dir
				require.NoError(t, writeJob(dir, &j))
			},
		},
		{
			name: "the job names the worktree of another worker", want: "names the worktree",
			change: func(t *testing.T, tr *testRepo) {
				t.Helper()

				dir := tr.r.jobDir("issue-7")
				j, err := readJob(dir)
				require.NoError(t, err)

				j.Worktree, j.WorktreePath = "issue-10", tr.r.worktreePath("issue-10")
				require.NoError(t, os.MkdirAll(j.WorktreePath, 0o750))
				require.NoError(t, writeJob(dir, &j))
			},
		},
		{
			name: "without the settings, a job of an older muster",
			want: "does not say which tools it trusts, open the session with: cd .muster/worktrees/issue-7 && kiro-cli chat --resume-id",
			change: func(t *testing.T, tr *testRepo) {
				t.Helper()

				tr.setTrust(t, "")
				tr.r.opts = Options{TrustFromJob: true}
			},
		},
		{
			name: "without the settings, a job whose trust flag is not one", want: "has a trust flag that is not one",
			change: func(t *testing.T, tr *testRepo) {
				t.Helper()

				tr.setTrust(t, "--agent=other")
				tr.r.opts = Options{TrustFromJob: true}
			},
		},
		{
			name: "kiro-cli is not installed", wantErr: ErrNotFound,
			change: func(t *testing.T, tr *testRepo) {
				t.Helper()

				tr.r.runner = tr.runner("muster-test-no-such-kiro-cli")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTestRepo(t)
			tr.askingWorker(t)

			if tt.change != nil {
				tt.change(t, tr)
			}

			before, beforeTime := tr.streamOf(t)
			log := resumeWith(t, fixture(t, "resumed"), "0", "0")
			cmd := core.SendMessage{ID: orDefault(tt.id, questionID), Worktree: "issue-7", Issue: 7, Text: orDefault(tt.text, "blue")}

			err := tr.r.SendMessage(t.Context(), cmd)

			require.ErrorIs(t, err, core.ErrNotSent)

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			}

			require.ErrorContains(t, err, tt.want)
			assert.NoFileExists(t, log, "nothing is started")

			after, afterTime := tr.streamOf(t)
			assert.Equal(t, before, after)
			assert.True(t, beforeTime.Equal(afterTime))
		})
	}
}

// orDefault returns s, or def when s is empty.
func orDefault(s, def string) string {
	if s == "" {
		return def
	}

	return s
}

func TestRuntime_SendFix(t *testing.T) {
	tr := newTestRepo(t)
	tr.start(t, "done", "0")
	tr.awaitExit(t)

	log := resumeWith(t, resumedFor(t, doneID), "30", "0")
	cmd := core.DeliverFix{ID: doneID, Worktree: "issue-7", Issue: 7, Text: "PR https://github.com/o/repo/pull/40 failed CI"}

	first := tr.pid(t)
	err := tr.r.SendFix(t.Context(), cmd)
	tr.killResumedAtEnd(t, first)
	require.NoError(t, err)

	args, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(string(args), "\n--trust-all-tools\n"+cmd.Text+"\n"), "the message is the fix, as it is: %s", args)
	assert.Contains(t, string(args), "\n--resume-id\n"+doneID+"\n")

	require.NoError(t, os.Remove(log))

	err = tr.r.SendFix(t.Context(), cmd)
	require.ErrorIs(t, err, core.ErrNotSent)
	require.ErrorIs(t, err, ErrBusy, "the turn of the fix goes on")
	assert.NoFileExists(t, log)

	err = tr.r.SendFix(t.Context(), core.DeliverFix{ID: doneID, Worktree: "issue-7", Issue: 7, Text: strings.Repeat("a", maxArgument+1)})
	require.ErrorIs(t, err, core.ErrNotSent)
	require.ErrorIs(t, err, ErrTooLong)
}
