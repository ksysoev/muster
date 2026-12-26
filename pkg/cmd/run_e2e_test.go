package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/store"
)

// fakeClaudeScript is a claude that "runs" workers. Its files are in the directory of the script: calls gets one line
// per call, session-<n> is the session for issue n, and result-<n>, once a test writes it, is what that worker reports.
// rm removes a worker, unless the file refuse-rm says why not. %CONFIG% is Claude Code's configuration directory.
// While ask-<n> is there the worker has asked what it says, and while perm-<n> is there it waits for a permission. stop
// stops a worker, also when the file refuse-stop makes it fail, and resuming a stopped one writes the message to
// answered-<n>, unless the file refuse-resume is there. Every message is added to messages-<n> as well, which a new
// result does not remove. A worker that was sent back a fix, and was not resumed, waits as one with a result does.
//
// A triage session answers what the file triage-answer says, and fails without one. It takes long with the file slow.
const fakeClaudeScript = `#!/bin/sh
cd "$(dirname "$0")" || exit 1
repo="$OLDPWD"
case "$1" in
agents)
  echo agents >> calls
  if [ -f agents.json ]; then cat agents.json; exit; fi
  sep=""; printf '['
  for s in session-*; do
    [ -f "$s" ] || continue
    n="${s#session-}"; state='"state":"working"'
    dir="%CONFIG%/jobs/aaaa000$n/tmp/implement-issue/$n"
    if [ -f "result-$n" ]; then mkdir -p "$dir" && mv "result-$n" "$dir/result.md" && rm -f "answered-$n"; fi
    if [ -f "$dir/result.md" ]; then state='"state":"done","pid":1'; fi
    if [ -f "$dir/merge-fix-1.md" ] && [ ! -f "answered-$n" ]; then
      state='"state":"done","pid":1'
      if [ -f "stopped-$n" ]; then state='"state":"done"'; fi
    fi
    if [ -f "perm-$n" ]; then state='"state":"blocked","waitingFor":"permission prompt","pid":1'; fi
    if [ -f "ask-$n" ]; then
      state='"state":"done","pid":1'
      if [ -f "stopped-$n" ]; then state='"state":"done"'; fi
      mkdir -p "%CONFIG%/projects/p"
      printf '{"type":"assistant","timestamp":"2026-12-17T10:00:00Z","message":{"content":[{"type":"text","text":"QUESTION: %s"}]}}\n' \
        "$(cat "ask-$n")" > "%CONFIG%/projects/p/sid-$n.jsonl"
    fi
    if [ -f "answered-$n" ] && [ ! -f "ask-$n" ]; then state='"state":"working","pid":1'; fi
    printf '%s{"id":"aaaa000%s","sessionId":"sid-%s","cwd":"%s","name":"repo-%s","kind":"background",%s}' \
      "$sep" "$n" "$n" "$repo/.claude/worktrees/issue-$n" "$n" "$state"
    sep=","
  done
  echo ']' ;;
-p)
  printf 'triage %s' "$*" | tr '\n' ' ' >> calls; echo >> calls
  if [ -f slow ]; then exec sleep 20; fi
  if [ ! -f triage-answer ]; then echo '{"type":"result","is_error":true,"result":"no luck"}'; exit 1; fi
  cat triage-answer ;;
auth)
  echo auth >> calls
  echo '{"loggedIn":true,"authMethod":"claude.ai"}' ;;
--bg)
  if [ "$2" = --resume ]; then
    n="${3#sid-}"
    echo "resume $3" >> calls
    if [ -f refuse-resume ]; then cat refuse-resume >&2; exit 1; fi
    if [ ! -f "stopped-$n" ]; then echo "note: started a copy as bbbb0001"; exit; fi
    rm -f "stopped-$n" "ask-$n"
    printf '%s' "$4" > "answered-$n"
    printf '%s\n' "$4" >> "messages-$n"
    echo "note: woke session aaaa000$n"; exit
  fi
  printf 'start %s' "$*" | tr '\n' ' ' >> calls; echo >> calls
  if [ -f refuse ]; then cat refuse >&2; exit 1; fi
  name="$5"; n="${name##*-}"
  : > "session-$n"
  mkdir -p "$repo/.claude/worktrees/$3"
  echo "backgrounded · aaaa000$n · $name" ;;
stop)
  echo "stop $2" >> calls
  : > "stopped-${2#aaaa000}"
  if [ -f refuse-stop ]; then cat refuse-stop >&2; exit 1; fi ;;
rm)
  echo "rm $2" >> calls
  if [ -f refuse-rm ]; then cat refuse-rm >&2; exit 1; fi
  n="${2#aaaa000}"
  rm -rf "%CONFIG%/jobs/$2" "$repo/.claude/worktrees/issue-$n" "session-$n" ;;
*)
  echo "unexpected $*" >> calls; exit 9 ;;
esac
`

// fakeGHScript answers what muster run asks gh about o/repo, which has the ready issues 7 and 8, issue 9 when the file
// nine is there, which waits for issue 7, and the milestones in the file milestones (a JSON list, none by default).
// Pull request 4<n> is the one for issue 7+n. It is in the state in the file pr-4<n>, open when there is none, and 40
// is listed with issue 7 while that file says OPEN; once the number in the file merge-in is used up, one look at a
// time, every pull request is merged and its issue closed. Its files are in %GITHUB%.
//
// The checks of a pull request passed, or are what the file checks-4<n> says. A merge is written to merges and is done
// at once, unless the file queue is there: then it takes two looks at the merge gate. The head of 4<n> is abc4<n>, or
// what the file head-4<n> says to the merge gate, its branch feat/4<n>, whose deletion is written to deleted.
//
// Issue 31 is there, a follow-up of issue 7 that waits for it, while the file labels-31 is, which has one label per line
// and which adding and removing a label changes. Its author is me, or what the file author-31 says as JSON. The file
// body-31 replaces its body, for one that names its source and does not wait for it.
// Comments on it are added to comments-31, those on issue 7 to comments-7. The files fields-7
// and fields-31 have more JSON fields of these issues.
// While the file outside-7 is there, issue 7 is not among the issues of a milestone.
// Closing it as a duplicate is written to closes and makes closed-31, unless the file refuse-close is there.
//
// A closed issue <n> was closed as a duplicate of the issue in the file duplicate-<n>, or as completed when there is none.
const fakeGHScript = `cd '%GITHUB%' || exit 1
labels_31() { sed 's/.*/{"name":"&"}/' labels-31 | paste -sd, -; }
said() { [ ! -f "comments-$1" ] || grep -o '<!-- .* -->' "comments-$1" | sed 's/.*/{"viewerDidAuthor":true,"body":"&"}/' | paste -sd, -; }
state() { if [ -f "closed-$1" ]; then echo CLOSED; else echo OPEN; fi; }
case "$1 $2" in
"auth status") exit 0 ;;
"api user") echo me ;;
"api repos/o/repo") echo 42 ;;
"api graphql")
  case "$*" in *isInMergeQueue*)
    n="$*"; n="${n##*number=}"; state=OPEN; queued=false; conclusion=SUCCESS
    if [ -f "queued-$n" ]; then
      queued=true; echo x >> "queued-$n"
      if [ "$(wc -l < "queued-$n")" -gt 2 ]; then echo MERGED > "pr-$n"; : > "closed-$((n - 33))"; fi
    fi
    if [ -f "pr-$n" ]; then state="$(cat "pr-$n")"; fi
    if [ -f "checks-$n" ]; then conclusion="$(cat "checks-$n")"; fi
    head="abc$n"; if [ -f "head-$n" ]; then head="$(cat "head-$n")"; fi
    echo '{"data":{"repository":{"pullRequest":{"viewerDidAuthor":true,"url":"https://github.com/o/repo/pull/'"$n"'","state":"'"$state"'",
      "mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","headRefOid":"'"$head"'","baseRefName":"main","isInMergeQueue":'"$queued"',
      "commits":{"nodes":[{"commit":{"oid":"'"$head"'","statusCheckRollup":{"contexts":{"nodes":[
      {"name":"tests","status":"COMPLETED","conclusion":"'"$conclusion"'"}]}}}}]}}}}}'
    exit ;;
  esac
  case "$*" in *"resource(url: "*)
    answers=""
    for asked in $(echo "$*" | sed -n 's|.* \(issue[0-9]*\): resource(url: "https://github.com/o/repo/issues/\([0-9]*\)").*|\1=\2|p'); do
      n="${asked#*=}"; reason=COMPLETED; original=null
      if [ -f "duplicate-$n" ]; then
        reason=DUPLICATE; of="$(cat "duplicate-$n")"
        original='{"number":'"$of"',"state":"'"$(state "$of")"'","repository":{"nameWithOwner":"o/repo"}}'
      fi
      answers="$answers"',"'"${asked%%=*}"'":{"number":'"$n"',"state":"'"$(state "$n")"'","stateReason":"'"$reason"'",
        "repository":{"nameWithOwner":"o/repo"},"duplicateOf":'"$original"'}'
    done
    echo '{"data":{'"${answers#,}"'}}'
    exit ;;
  *closeIssue*)
    if [ -f refuse-close ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    echo "$*" | grep -o 'issue=.*' >> closes; : > closed-31
    exit ;;
  *"issue(number: 31)"*)
    echo '{"data":{"repository":{"nameWithOwner":"o/repo","page":{"id":"I_31","number":31,"title":"Follow-up","body":"It leaks.",
      "state":"'"$(state 31)"'","labels":{"nodes":['"$(labels_31)"']},
      "comments":{"nodes":['"$(said 31)"']}'"$(cat fields-31 2>/dev/null)"'}}}}'
    exit ;;
  *"issue(number: 7)"*)
    echo '{"data":{"repository":{"nameWithOwner":"o/repo","page":{"id":"I_7","number":7,"title":"Seven",
      "state":"'"$(state 7)"'","comments":{"nodes":['"$(said 7)"']}'"$(cat fields-7 2>/dev/null)"'}}}}'
    exit ;;
  *"states: CLOSED"*)
    echo '{"data":{"repository":{"nameWithOwner":"o/repo","page":{"nodes":[]}}}}'
    exit ;;
  esac
  case "$*" in *"milestones("*)
    echo '{"data":{"repository":{"nameWithOwner":"o/repo","page":{"nodes":'"$(cat milestones 2>/dev/null || echo '[]')"'}}}}'
    exit ;;
  esac
  nodes=""
  [ -f nine ] && [ ! -f closed-9 ] && nodes="$nodes"',{"number":9,"title":"Nine","body":"Blocked by: #7"}'
  [ -f closed-8 ] || nodes="$nodes"',{"number":8,"title":"Eight"}'
  [ -f labels-31 ] && [ ! -f closed-31 ] &&
    nodes="$nodes"',{"number":31,"title":"Follow-up",
    "body":"'"$(cat body-31 2>/dev/null || echo 'Blocked by: #7 <!-- follow-up-of: #7 -->')"'",
    '"$(cat author-31 2>/dev/null || echo '"authorAssociation":"NONE","author":{"login":"me"}')"',
    "labels":{"nodes":['"$(labels_31)"']}}'
  refs=""
  [ -f pr-40 ] && [ "$(cat pr-40)" = OPEN ] &&
    refs=',"closedByPullRequestsReferences":{"nodes":[{"number":40,"state":"OPEN","repository":{"nameWithOwner":"o/repo"}}]}'
  outside=""
  case "$*" in *" milestone="*) [ ! -f outside-7 ] || outside=yes ;; esac
  [ -f closed-7 ] || [ -n "$outside" ] || nodes="$nodes"',{"number":7,"title":"Seven"'"$refs$(cat fields-7 2>/dev/null)"'}'
  echo '{"data":{"repository":{"nameWithOwner":"o/repo","page":{"nodes":['"${nodes#,}"']}}}}' ;;
pr\ view)
  [ "$4 $5" = "--repo o/repo" ] || exit 1
  if [ -f "missing-$3" ]; then echo "no pull request $3" >&2; exit 1; fi
  state=OPEN
  if [ -f "pr-$3" ]; then state="$(cat "pr-$3")"; fi
  if [ -f merge-in ] && [ "$state" = OPEN ]; then
    left="$(cat merge-in)"
    if [ "$left" -gt 0 ]; then echo $((left - 1)) > merge-in
    else state=MERGED; echo MERGED > "pr-$3"; : > "closed-$(($3 - 33))"; fi
  fi
  echo '{"state":"'"$state"'","url":"https://github.com/o/repo/pull/'"$3"'","headRefName":"feat/'"$3"'","headRefOid":"abc'"$3"'"}' ;;
"repo view") echo '{"squashMergeAllowed":false,"mergeCommitAllowed":true,"rebaseMergeAllowed":true}' ;;
"pr merge")
  echo "$*" >> merges
  if [ -f queue ]; then : > "queued-$3"; exit; fi
  echo MERGED > "pr-$3"; : > "closed-$(($3 - 33))" ;;
"api repos/o/repo/git/ref/heads/feat/"*) echo "abc${2##*/}" ;;
"pr list") echo '[]' ;;
"api --method")
  case "$3 $4" in
  "POST repos/o/repo/issues/31/comments") printf '%s\n' "$7" >> comments-31 ;;
  "POST repos/o/repo/issues/7/comments") printf '%s\n' "$7" >> comments-7 ;;
  "GET repos/o/repo/labels/"*) if [ ! -f label-made ]; then echo "gh: Not Found (HTTP 404)" >&2; exit 1; fi ;;
  "POST repos/o/repo/labels") echo "$7" > label-made ;;
  "POST repos/o/repo/issues/31/labels")
    if [ -f refuse-label ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    echo "${7#*=}" >> labels-31 ;;
  "DELETE repos/o/repo/issues/31/labels/"*) grep -vx "${4##*/}" labels-31 > labels-new; mv labels-new labels-31 ;;
  *) echo "$3 $4" >> deleted ;;
  esac ;;
*) echo "unexpected gh $*" >&2; exit 9 ;;
esac`

// world is everything "muster run" touches, faked: the programs in PATH and the directories.
type world struct {
	repo   string
	bin    string
	config string
	home   string
	// github is the directory of the fake gh's files.
	github string
}

// newWorld makes a checkout of o/repo the current directory, puts a fake claude and gh in PATH. No skill is installed.
func newWorld(t *testing.T) *world {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}

	originRepo(t, "git@github.com:o/repo.git")

	github := t.TempDir()
	fakeGH(t, strings.ReplaceAll(fakeGHScript, "%GITHUB%", github))

	repo, err := os.Getwd()
	require.NoError(t, err)

	w := &world{repo: repo, bin: t.TempDir(), config: t.TempDir(), home: stateHome(t), github: github}

	t.Setenv("CLAUDE_CONFIG_DIR", w.config)
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("PATH", w.bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	script := strings.ReplaceAll(fakeClaudeScript, "%CONFIG%", w.config)
	//nolint:gosec // G306: the fake claude must be executable
	require.NoError(t, os.WriteFile(filepath.Join(w.bin, "claude"), []byte(script), 0o700))

	return w
}

// quickCommand returns the root command with intervals short enough for a test.
func quickCommand() *cobra.Command {
	return initCommand(BuildInfo{Version: "dev", AppName: "app"}, intervals{
		workers: 10 * time.Millisecond, pullRequests: time.Millisecond, backlog: time.Millisecond,
		answers: 5 * time.Millisecond, answerPoll: 5 * time.Millisecond,
	})
}

func (*world) write(t *testing.T, data string, elem ...string) {
	t.Helper()

	path := filepath.Join(elem...)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
}

// starts returns the calls that started a worker.
func (w *world) starts(t *testing.T) []string {
	t.Helper()

	return w.calls(t, "start ")
}

// calls returns the calls of claude that begin with prefix.
func (w *world) calls(t *testing.T, prefix string) []string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(w.bin, "calls"))
	if os.IsNotExist(err) {
		return nil
	}

	require.NoError(t, err)

	var calls []string

	for line := range strings.Lines(string(data)) {
		assert.NotContains(t, line, "unexpected")

		if strings.HasPrefix(line, prefix) {
			calls = append(calls, line)
		}
	}

	return calls
}

// output is what a run printed. It can be read while the run goes on.
type output struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

// Write adds p to the output.
func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.buf.Write(p)
}

// String returns the output so far.
func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.buf.String()
}

// messages returns the output so far without the status tables and the final report, which the tests of the messages
// do not look at.
func (o *output) messages() string {
	text := o.String()
	text, _, _ = strings.Cut(text, "\nFinal report for ")

	var b strings.Builder

	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "|") || strings.HasPrefix(line, "queue: ") || strings.HasPrefix(line, "queue empty · ") ||
			strings.HasPrefix(line, "(no workers yet)") {
			continue
		}

		b.WriteString(line)
	}

	return b.String()
}

// when calls do once, as soon as the output holds every one of texts, until t ends.
func (o *output) when(t *testing.T, do func(), texts ...string) {
	t.Helper()

	go func() {
		for t.Context().Err() == nil {
			out := o.String()
			missing := func(text string) bool { return !strings.Contains(out, text) }

			if !slices.ContainsFunc(texts, missing) {
				do()

				return
			}

			time.Sleep(5 * time.Millisecond)
		}
	}()
}

// muster runs "muster run --no-merge --yes" with args and ctx. A run that does not end is interrupted.
func (*world) muster(ctx context.Context, w io.Writer, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := quickCommand() //nolint:contextcheck // cmd.ExecuteContext below passes ctx, which the linter does not see
	cmd.SetOut(w)
	cmd.SetErr(w)
	cmd.SetArgs(append([]string{"run", "--no-merge", "--yes", "--log-level=error"}, args...))

	return cmd.ExecuteContext(ctx)
}

func TestRun_EndToEnd(t *testing.T) {
	w := newWorld(t)

	// First run: issue 7 is started, then Ctrl-C comes while its worker works.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var first output

	first.when(t, cancel, "#7 working\n")
	require.NoError(t, w.muster(ctx, &first, "--rounds", "2", "--permission-mode", "manual"))
	require.ErrorIs(t, ctx.Err(), context.Canceled, "the worker was never seen working")
	assert.Contains(t, first.messages(), "repo: o/repo\n")
	assert.Contains(t, first.messages(), "Reminder: all sessions and their subagents share your plan's 5-hour and weekly limits")
	assert.Contains(t, first.messages(),
		"#7 started: session repo-7 (aaaa0007) in .claude/worktrees/issue-7, look in with: claude attach aaaa0007\n#7 working\n")
	assert.Contains(t, first.messages(), "Interrupted. Workers that still run keep going")

	starts := w.starts(t)
	require.Len(t, starts, 1)
	assert.Contains(t, starts[0], "--bg --worktree issue-7 --name repo-7 --permission-mode manual --allowedTools=Read(/")
	assert.Contains(t, starts[0], "/issues/7. Review rounds: 2. ")
	assert.NotContains(t, starts[0], "--bare")

	status, err := statusCmd(t)
	require.NoError(t, err)
	assert.Contains(t, status, "(interrupted)")

	// Second run: the same worker is watched, and it is done. Its notes are kept and it is removed. Then issue 8 is
	// started, whose worker gives up and stays, and once the pull request is merged nothing is left.
	w.write(t, "status: pr-open https://github.com/o/repo/pull/40 ci=green\n", w.bin, "result-7")
	w.write(t, "status: stopped needs a decision\n", w.bin, "result-8")

	var second output

	second.when(t, func() { _ = os.WriteFile(filepath.Join(w.github, "merge-in"), []byte("0"), 0o600) },
		"Waiting for you to merge or close #7 → https://github.com/o/repo/pull/40 (")
	require.NoError(t, w.muster(t.Context(), &second))
	assert.Contains(t, second.messages(), "Resuming the run started at ")
	assert.Contains(t, second.messages(), "#7 already has session repo-7 (aaaa0007)")

	kept := filepath.Join(w.gitDir(t), "implement-issue", "7")
	assert.Contains(t, second.messages(), "#7 → https://github.com/o/repo/pull/40 (ci=green)\n")
	assert.Contains(t, second.messages(), "#7: notes kept in "+kept+"\n#7: worker aaaa0007 removed\n")
	assert.Contains(t, second.messages(), "#8 stopped: needs a decision — claude attach aaaa0008\n")
	assert.Equal(t, 1, strings.Count(second.messages(), "Waiting for you"), second.messages())
	assert.True(t, strings.HasSuffix(second.messages(), "#7: pull request is merged\nRun finished: done\n"), second.messages())
	assert.NotContains(t, second.messages(), "Reminder")
	assert.Contains(t, second.String(), "| 7 | Seven | aaaa0007 | merged |", "the status table")
	assert.Contains(t, second.String(), "Final report for o/repo, all open issues: finished (done)\n")
	assert.Contains(t, second.String(), "| #7 | Seven | #40 | green | merged |")
	assert.NotContains(t, second.String(), "\x1b", "plain text")
	assert.NoFileExists(t, filepath.Join(w.github, "merges"), "the user merges")

	assert.FileExists(t, filepath.Join(kept, "result.md"))
	assert.NoDirExists(t, filepath.Join(w.repo, ".claude", "worktrees", "issue-7"))
	assert.NoDirExists(t, filepath.Join(w.config, "jobs", "aaaa0007"))
	assert.DirExists(t, filepath.Join(w.repo, ".claude", "worktrees", "issue-8"))
	assert.Equal(t, []string{"rm aaaa0007\n"}, w.calls(t, "rm "))
	assert.Len(t, w.starts(t), 2, "the worker for issue 7 is not started again")

	// Third run: every issue had its worker.
	var third output

	require.NoError(t, w.muster(t.Context(), &third))
	assert.True(t, strings.HasSuffix(third.messages(), "Run finished: done\n"), third.messages())
	assert.Len(t, w.starts(t), 2)
}

// Two workers run at once, and the issue that waits for the first one starts when the pull request is merged.
func TestRun_Parallel(t *testing.T) {
	w := newWorld(t)
	w.write(t, "", w.github, "nine")

	var out output

	out.when(t, func() {
		_ = os.WriteFile(filepath.Join(w.bin, "result-7"), []byte("status: pr-open https://github.com/o/repo/pull/40\n"), 0o600)
		_ = os.WriteFile(filepath.Join(w.bin, "result-8"), []byte("status: pr-open https://github.com/o/repo/pull/41\n"), 0o600)
	}, "#7 working\n", "#8 working\n")
	out.when(t, func() { _ = os.WriteFile(filepath.Join(w.github, "merge-in"), []byte("0"), 0o600) },
		"Waiting for you to merge or close #7 → https://github.com/o/repo/pull/40, #8 → https://github.com/o/repo/pull/41 (")
	out.when(t, func() {
		_ = os.WriteFile(filepath.Join(w.bin, "result-9"), []byte("status: failed no network\n"), 0o600)
	}, "#9 working\n")

	require.NoError(t, w.muster(t.Context(), &out, "--parallel", "2"))

	starts := w.starts(t)
	require.Len(t, starts, 3, out.messages())

	for i, issue := range []string{"7", "8", "9"} {
		assert.Contains(t, starts[i], "--name repo-"+issue+" ")
	}

	assert.Contains(t, out.messages(), "#9 failed: no network — claude attach aaaa0009\nRun finished: done\n")
}

// file returns what the fake gh wrote to its file name.
func (w *world) file(t *testing.T, name string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(w.github, name))
	require.NoError(t, err)

	return string(data)
}

// Without --no-merge muster merges what passes, also through a merge queue, and starts what that unblocks. A pull
// request whose checks fail is sent back to its worker, and merged once the worker fixed it.
func TestRun_Merges(t *testing.T) {
	w := newWorld(t)
	w.write(t, "", w.github, "nine")
	w.write(t, "", w.github, "closed-8")
	w.write(t, "FAILURE", w.github, "checks-40")
	w.write(t, "status: pr-open https://github.com/o/repo/pull/40 ci=red\n", w.bin, "result-7")
	w.write(t, "status: pr-open https://github.com/o/repo/pull/42 ci=green\n", w.bin, "result-9")

	var out output

	out.when(t, func() {
		_ = os.WriteFile(filepath.Join(w.github, "checks-40"), []byte("SUCCESS"), 0o600)
		_ = os.WriteFile(filepath.Join(w.bin, "result-7"), []byte("status: pr-open https://github.com/o/repo/pull/40 ci=green\n"), 0o600)
	}, "#7: worker aaaa0007 got the fix, details in ")
	out.when(t, func() { _ = os.WriteFile(filepath.Join(w.github, "queue"), nil, 0o600) }, "#7 merged → ")
	require.NoError(t, w.muster(t.Context(), &out, "--no-merge=false"))

	kept := filepath.Join(w.gitDir(t), "implement-issue")
	assert.Contains(t, out.messages(), "#7: pull request failed its checks: tests — muster sends it back to its worker\n"+
		"#7: pull request sent back to worker aaaa0007: red, attempt 1/2 (https://github.com/o/repo/pull/40)\n")
	assert.Contains(t, out.messages(), "#7: pull request passed, merging it\n#7 merged → unblocks #9\n")
	// The notes are kept beside the loop, so what else happens meanwhile is printed in between.
	assert.Contains(t, out.messages(), "#7: notes kept in "+filepath.Join(kept, "7")+"\n#7: worker aaaa0007 removed\n")

	// The worker got the message, with the details in its notes, and its first result was set aside.
	sent, err := os.ReadFile(filepath.Join(w.bin, "messages-7"))
	if assert.NoError(t, err) {
		assert.Contains(t, string(sent), "PR https://github.com/o/repo/pull/40 failed the merge gate (red, attempt 1/2). Details: ")
		assert.Contains(t, string(sent), filepath.Join("implement-issue", "7", "merge-fix-1.md"))
	}

	assert.FileExists(t, filepath.Join(kept, "7", "merge-fix-1.md"))
	assert.FileExists(t, filepath.Join(kept, "7", "result.1.md"))
	assert.FileExists(t, filepath.Join(kept, "7", "result.md"))
	assert.Contains(t, out.messages(), "#9: pull request passed, merging it\n#9: merge queued, ")
	assert.True(t, strings.HasSuffix(out.messages(), "#9 merged → unblocks nothing\n"+
		"#9: notes kept in "+filepath.Join(kept, "9")+"\n#9: worker aaaa0009 removed\nRun finished: done\n"), out.messages())

	assert.Equal(t, "pr merge 40 --repo o/repo --merge --match-head-commit abc40\n"+
		"pr merge 42 --repo o/repo --merge --match-head-commit abc42\n", w.file(t, "merges"))
	assert.Equal(t, "DELETE repos/o/repo/git/refs/heads/feat/40\nDELETE repos/o/repo/git/refs/heads/feat/42\n", w.file(t, "deleted"))
}

// An issue whose blocker was closed as a duplicate waits for the original, and starts once that is merged.
func TestRun_WaitsForTheOriginalOfADuplicate(t *testing.T) {
	w := newWorld(t)
	w.write(t, "", w.github, "nine")
	w.write(t, "", w.github, "closed-7")
	w.write(t, "8", w.github, "duplicate-7")
	w.write(t, "status: pr-open https://github.com/o/repo/pull/41 ci=green\n", w.bin, "result-8")
	w.write(t, "status: failed no network\n", w.bin, "result-9")

	var plan output

	cmd := quickCommand()
	cmd.SetArgs([]string{"plan", "o/repo"})
	cmd.SetOut(&plan)
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	assert.Contains(t, plan.String(), "Blocked:\n  #9  blocked by #8  Nine\n")

	var out output

	require.NoError(t, w.muster(t.Context(), &out, "--no-merge=false", "--parallel", "2"))
	assert.Contains(t, out.messages(), "#8 merged → unblocks #9\n")
	assert.Contains(t, out.String(), "#9 ← #8")

	starts := w.starts(t)
	require.Len(t, starts, 2, out.messages())
	assert.Contains(t, starts[0], "--name repo-8 ")
	assert.Contains(t, starts[1], "--name repo-9 ")
}

// A pull request that is closed and not merged unblocks nothing, so the run ends at once.
func TestRun_PullRequestClosed(t *testing.T) {
	w := newWorld(t)
	w.write(t, "", w.github, "nine")
	w.write(t, "", w.github, "closed-8")

	var out output

	out.when(t, func() {
		_ = os.WriteFile(filepath.Join(w.github, "pr-40"), []byte("OPEN"), 0o600)
		_ = os.WriteFile(filepath.Join(w.bin, "result-7"), []byte("status: pr-open https://github.com/o/repo/pull/40"), 0o600)
	}, "#7 working\n")
	out.when(t, func() { _ = os.WriteFile(filepath.Join(w.github, "pr-40"), []byte("CLOSED"), 0o600) },
		"Waiting for you to merge or close #7 → ")
	require.NoError(t, w.muster(t.Context(), &out))
	assert.True(t, strings.HasSuffix(out.messages(),
		"#7: pull request is closed\nRun finished: nothing ready. Left: blocked #9 (by #7)\n"), out.messages())
}

// A run that cannot go on says which issues are left and why.
func TestRun_NothingReady(t *testing.T) {
	w := newWorld(t)
	w.write(t, "", w.github, "nine")
	w.write(t, "status: failed no network", w.bin, "result-7")
	w.write(t, "status: failed no network", w.bin, "result-8")

	var out output

	require.NoError(t, w.muster(t.Context(), &out))
	assert.True(t, strings.HasSuffix(out.messages(), "Run finished: nothing ready. Left: blocked #9 (by #7)\n"), out.messages())
	assert.Len(t, w.starts(t), 2)
}

// A run whose repository was renamed is found by the ID it recorded and goes on in its directory, with no second log.
func TestRun_FoundAfterRename(t *testing.T) {
	w := newWorld(t)
	w.write(t, "status: failed no network", w.bin, "result-7")
	w.write(t, "status: failed no network", w.bin, "result-8")

	require.NoError(t, w.muster(t.Context(), io.Discard))

	// The run is where the names of its time put it, now not those of the repository.
	dir := store.RunDir(w.home, "o/repo", "")
	old := filepath.Join(w.home, "muster", "old-name-12345678")
	require.NoError(t, os.Rename(dir, old))

	events, err := store.Load(filepath.Join(old, store.LogFile))
	require.NoError(t, err)

	state, err := replay(events)
	require.NoError(t, err)
	assert.Equal(t, "42", state.Run.Config.RepoID)

	var out output

	require.NoError(t, w.muster(t.Context(), &out))
	assert.Contains(t, out.String(), "Using the run directory "+old)
	assert.NoFileExists(t, filepath.Join(dir, store.LogFile), "no second log is started")
	assert.FileExists(t, filepath.Join(dir, pointerFile), "the names point at the run")

	events, err = store.Load(filepath.Join(old, store.LogFile))
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(events, func(e core.Event) bool { return e.Type == core.EventRunResumed }),
		"the log in the old directory is resumed")
}

// A run that recorded milestone 1, titled "A" then, goes on with it after a new milestone 2 took the title "A": the
// recorded number is kept in the resumed run, and one line names both milestones.
func TestRun_RecordedMilestoneWinsOverReusedTitle(t *testing.T) {
	w := newWorld(t)
	w.write(t, `[{"number":1,"title":"A","dueOn":null}]`, w.github, "milestones")
	w.write(t, "status: failed no network", w.bin, "result-7")
	w.write(t, "status: failed no network", w.bin, "result-8")

	var first output

	require.NoError(t, w.muster(t.Context(), &first, "--milestone", "A"))
	assert.NotContains(t, first.messages(), "Warning")

	// "A" is renamed to "B" and a new milestone takes the title "A".
	w.write(t, `[{"number":1,"title":"B","dueOn":null},{"number":2,"title":"A","dueOn":null}]`, w.github, "milestones")

	var out output

	require.NoError(t, w.muster(t.Context(), &out, "--milestone", "A"))
	assert.Contains(t, out.messages(),
		"Warning: the run follows milestone #1, now titled \"B\". Another milestone, #2, now has the title \"A\" and is not used.\n")
	assert.Equal(t, 1, strings.Count(out.messages(), "Warning"))

	events, err := store.Load(filepath.Join(store.RunDir(w.home, "o/repo", "A"), store.LogFile))
	require.NoError(t, err)

	var numbers []int

	for _, e := range events {
		if e.Type != core.EventRunStarted && e.Type != core.EventRunResumed {
			continue
		}

		var p struct {
			Config core.RunConfig `json:"config"`
		}

		require.NoError(t, json.Unmarshal(e.Payload, &p))
		numbers = append(numbers, p.Config.MilestoneNumber)
	}

	assert.Equal(t, []int{1, 1}, numbers, "run_started and run_resumed record the number 1")
}

// A run with --idle-exit goes on when its queue is empty, tells what changes and starts what comes up. After Ctrl-C it
// goes on with the same wait.
func TestRun_IdleExit(t *testing.T) {
	w := newWorld(t)
	w.write(t, "", w.github, "closed-7")
	w.write(t, "", w.github, "closed-8")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var first output

	const wait = "queue empty, watching for new issues (60 min left)\n"

	w.write(t, "status: stopped needs a decision\n", w.bin, "result-7")
	first.when(t, func() {
		_ = os.WriteFile(filepath.Join(w.github, "nine"), nil, 0o600)
		_ = os.Remove(filepath.Join(w.github, "closed-7"))
	}, wait)
	first.when(t, func() { _ = os.WriteFile(filepath.Join(w.github, "closed-9"), nil, 0o600) }, "#7 stopped: ", "#9 ")
	first.when(t, cancel, "gone #9: ")
	require.NoError(t, w.muster(ctx, &first, "--idle-exit", "60"))
	require.ErrorIs(t, ctx.Err(), context.Canceled)

	out := first.messages()
	assert.Contains(t, out, "new #7 ready\n")
	assert.Contains(t, out, "new #9 ")
	assert.Contains(t, out, "#7 started: ")
	assert.Equal(t, 2, strings.Count(out, wait), "once for each wait\n"+out)
	assert.True(t, strings.HasSuffix(out, "Interrupted. Workers that still run keep going; run the same command again to resume.\n"), out)

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()

	var second output

	second.when(t, cancel, "Still watching for new issues (60 min left)\n")
	require.NoError(t, w.muster(ctx, &second, "--idle-exit", "60"))
	assert.NotContains(t, second.messages(), wait)

	// Without it the run ends at once.
	var third output

	require.NoError(t, w.muster(t.Context(), &third))
	assert.True(t, strings.HasSuffix(third.messages(), "Run finished: done\n"), third.messages())
	assert.Len(t, w.starts(t), 1)
}

// gitDir returns the git directory of the checkout as git prints it.
func (w *world) gitDir(t *testing.T) string {
	t.Helper()

	dir, err := gitCommonDir(t.Context(), w.repo)
	require.NoError(t, err)

	return dir
}

// A worker that cannot be cleaned up stays, the run goes on, and the next run tries again.
func TestRun_CleanupFails(t *testing.T) {
	prOpen := "status: pr-open https://github.com/o/repo/pull/40\n"
	job := func(w *world, elem ...string) string {
		return filepath.Join(append([]string{w.config, "jobs", "aaaa0007", "tmp"}, elem...)...)
	}

	tests := []struct {
		setup func(t *testing.T, w *world)
		fix   func(t *testing.T, w *world)
		want  func(w *world) string
		name  string
		rms   int // calls of claude rm before the fix
		final bool
	}{
		{
			name: "notes split",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, "x", job(w, "notes", "log.md"))
			},
			fix: func(t *testing.T, w *world) {
				t.Helper()
				require.NoError(t, os.RemoveAll(job(w, "notes")))
			},
			want: func(w *world) string {
				return "#7: notes not kept (notes split between " + job(w, "implement-issue", "7") + " and " + job(w, "notes") +
					"), worker aaaa0007 left in place\n"
			},
		},
		{
			name: "copy fails",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, "in the way", w.gitDir(t), "implement-issue")
			},
			fix: func(t *testing.T, w *world) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(w.gitDir(t), "implement-issue")))
			},
			want: func(*world) string { return "#7: notes not kept (failed to make the directory for the notes: " },
		},
		{
			name: "claude refuses",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, "worktree has unpushed commits", w.bin, "refuse-rm")
			},
			fix: func(t *testing.T, w *world) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(w.bin, "refuse-rm")))
			},
			want: func(*world) string {
				return "#7: worker aaaa0007 not removed (failed to remove session aaaa0007: claude rm aaaa0007 failed (exit 1): " +
					"worktree has unpushed commits)\n"
			},
			rms: 1,
		},
		{
			name: "pull request not found",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, "", w.github, "missing-40")
			},
			fix: func(t *testing.T, w *world) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(w.github, "missing-40")))
			},
			want: func(*world) string { return "#7: pull request not checked (failed to read the pull request: " },
		},
		{
			name: "pull request closed",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, "CLOSED", w.github, "pr-40")
			},
			want: func(*world) string { return "#7: pull request is closed, worker aaaa0007 left in place\n" }, final: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.write(t, prOpen, w.bin, "result-7")
			w.write(t, "status: stopped enough", w.bin, "result-8")
			tt.setup(t, w)

			worktree := filepath.Join(w.repo, ".claude", "worktrees", "issue-7")

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var out, again output

			// The run goes on with issue 8. While the pull request is open it waits for it then.
			out.when(t, cancel, "Waiting for you to merge or close #7 → ")
			require.NoError(t, w.muster(ctx, &out))
			assert.Contains(t, out.messages(), tt.want(w))
			assert.Contains(t, out.messages(), "#8 stopped: enough")
			assert.DirExists(t, worktree)
			assert.FileExists(t, job(w, "implement-issue", "7", "result.md"))
			assert.Len(t, w.calls(t, "rm "), tt.rms)

			if tt.final {
				assert.Contains(t, out.messages(), "Run finished: done\n")
				require.NoError(t, w.muster(t.Context(), &again))
				assert.NotContains(t, again.messages(), "#7")
				assert.DirExists(t, worktree)

				return
			}

			// The next run tries again.
			tt.fix(t, w)
			w.write(t, "1", w.github, "merge-in")
			require.NoError(t, w.muster(t.Context(), &again))
			assert.Contains(t, again.messages(), "#7: worker aaaa0007 removed\n")
			assert.Contains(t, again.messages(), "#7: pull request is merged\n")
			assert.True(t, strings.HasSuffix(again.messages(), "Run finished: done\n"), again.messages())
			assert.NoDirExists(t, worktree)
			assert.FileExists(t, filepath.Join(w.gitDir(t), "implement-issue", "7", "result.md"))
		})
	}
}

func TestRun_WorktreeLeftBehind(t *testing.T) {
	w := newWorld(t)
	kept := filepath.Join(w.repo, ".claude", "worktrees", "issue-7", "work.txt")
	w.write(t, "precious", kept)
	w.write(t, "status: failed no network\n", w.bin, "result-8")

	var out bytes.Buffer

	require.NoError(t, w.muster(t.Context(), &out))
	assert.Regexp(t, `#7 not started: worktree \S+/issue-7 already exists, left from an earlier run\? muster leaves it alone`, out.String())
	assert.Contains(t, out.String(), "#8 failed: no network — claude attach aaaa0008\n")
	assert.Regexp(t, `Run finished: nothing ready\. Left: not started #7 \(worktree \S+/issue-7 already exists\)\n`, out.String())
	assert.FileExists(t, kept)
	assert.Len(t, w.starts(t), 1)
}

func TestRun_Refused(t *testing.T) {
	w := newWorld(t)
	w.write(t, "Workspace not trusted. Run `claude` in /x once and accept the trust prompt, then retry.", w.bin, "refuse")

	var out bytes.Buffer

	err := w.muster(t.Context(), &out)

	require.ErrorContains(t, err, "failed to start a worker for issue #7: workspace not trusted: run `claude` in ")
	assert.Contains(t, out.String(), "Run finished: worker not started\n")
	assert.Len(t, w.starts(t), 1, "issue 8 is not tried")
}

// skillInPrompt returns the path of the skill file that the prompt of a worker names, after checking that the skill and
// the files it needs are there and are muster's own.
func (w *world) skillInPrompt(t *testing.T, prompt string) string {
	t.Helper()

	m := regexp.MustCompile("Read the file `([^`]+)` and follow it .*? https://github\\.com/o/repo/issues/[78]\\.").FindStringSubmatch(prompt)
	require.Len(t, m, 2, prompt)

	home, err := filepath.EvalSymlinks(w.home)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "muster", "skills"), filepath.Dir(filepath.Dir(m[1])))

	for _, name := range []string{"SKILL.md", "subagent-briefs.md", "manual-testing.md"} {
		assert.FileExists(t, filepath.Join(filepath.Dir(m[1]), name))
	}

	return m[1]
}

// The workers follow the skill that muster brings, whether or not one is installed for the agent or in the repository.
func TestRun_BuiltInSkill(t *testing.T) {
	for _, agent := range agentNames {
		for _, installed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, installed %t", agent, installed), func(t *testing.T) {
				w := newWorld(t)
				home := kiroWorld(t, w)

				if installed {
					for _, dir := range []string{
						w.config, filepath.Join(home, ".kiro"), filepath.Join(home, ".agents"),
						filepath.Join(w.repo, ".claude"), filepath.Join(w.repo, ".kiro"),
					} {
						w.write(t, "x", dir, "skills", "implement-issue", "SKILL.md")
					}
				}

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				var out output

				out.when(t, cancel, "#7 started: ")
				require.NoError(t, w.muster(ctx, &out, "--agent", agent), out.String())

				var prompt string

				if agent == agentKiro {
					data, err := os.ReadFile(filepath.Join(w.bin, "kiro-prompt-7"))
					require.NoError(t, err)

					prompt = string(data)
				} else {
					starts := w.starts(t)
					require.NotEmpty(t, starts)

					prompt = starts[0]
				}

				skill := w.skillInPrompt(t, prompt)

				if agent == agentClaude {
					assert.Contains(t, prompt, " --allowedTools=Read(/"+filepath.Dir(skill)+"/**) ")
				}
			})
		}
	}
}

// Nothing may be started, and nothing recorded, while something a run needs is missing.
func TestRun_StartupChecks(t *testing.T) {
	tests := []struct {
		setup   func(t *testing.T, w *world)
		name    string
		wantErr []string
		args    []string
	}{
		{
			name: "every check at once",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, "not a list", w.bin, "agents.json")
				fakeGH(t, "echo 'You are not logged into any GitHub hosts.' >&2; exit 1")
				t.Setenv("PATH", os.Getenv("PATH"))
			},
			wantErr: []string{
				"nothing was started", "unexpected output of claude agents --json", "run gh auth login",
			},
		},
		{
			name: "skill not writable",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, "in the way", w.home, "muster", "skills")
			},
			wantErr: []string{"nothing was started: failed to write the built-in skill to ", filepath.Join("muster", "skills", "implement-issue-")},
		},
		{
			name: "worktree hook",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				w.write(t, `{"hooks":{"WorktreeCreate":[{"hooks":[{"type":"command","command":"x"}]}]}}`, w.repo, ".claude", "settings.local.json")
			},
			wantErr: []string{"nothing was started", "a WorktreeCreate hook is defined in ", "settings.local.json"},
		},
		{
			name: "claude missing",
			setup: func(t *testing.T, w *world) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(w.bin, "claude")))

				gitPath, err := exec.LookPath("git")
				require.NoError(t, err)

				// Only the tools the test needs, so that an installed claude is not found.
				require.NoError(t, os.Symlink(gitPath, filepath.Join(w.bin, "git")))
				require.NoError(t, os.Symlink("/bin/sh", filepath.Join(w.bin, "sh")))
				fakeGH(t, strings.ReplaceAll(fakeGHScript, "%GITHUB%", w.github))
				t.Setenv("PATH", strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]+string(os.PathListSeparator)+w.bin)
			},
			wantErr: []string{"claude (Claude Code) not found in PATH: install it from "},
		},
		{
			name: "permission mode not allowed", args: []string{"--permission-mode", "bypassPermissions"},
			wantErr: []string{"must be one of auto, manual, acceptEdits, dontAsk"},
		},
		{name: "another repository", args: []string{"o/other"}, wantErr: []string{"run muster from a local clone of o/other"}},
		{
			name: "another muster",
			setup: func(t *testing.T, w *world) {
				t.Helper()

				l, err := store.Open(store.RunDir(w.home, "o/repo", ""), systemClock{})
				require.NoError(t, err)
				t.Cleanup(func() { _ = l.Close() })
			},
			wantErr: []string{"run is in use by another muster process"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			if tt.setup != nil {
				tt.setup(t, w)
			}

			err := w.muster(t.Context(), &bytes.Buffer{}, tt.args...)

			require.Error(t, err)

			for _, want := range tt.wantErr {
				require.ErrorContains(t, err, want)
			}

			assert.Empty(t, w.starts(t))

			events, lerr := store.Load(filepath.Join(store.RunDir(w.home, "o/repo", ""), store.LogFile))
			require.NoError(t, lerr)
			assert.Empty(t, events)
		})
	}
}

func TestRun_APIKeyNeedsConfirmation(t *testing.T) {
	w := newWorld(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-secret")

	cmd := quickCommand()

	var out bytes.Buffer

	cmd.SetIn(strings.NewReader("\n"))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"run", "--no-merge", "--log-level=error"})

	require.ErrorContains(t, cmd.Execute(), "pass --yes")
	assert.Contains(t, out.String(), "ANTHROPIC_API_KEY in the environment")
	assert.NotContains(t, out.String(), "sk-secret")
	assert.Empty(t, w.starts(t))
}

// TestRunConfig_core checks that no setting is lost on the way to the log, except the notify command, which may hold
// a secret.
func TestRunConfig_core(t *testing.T) {
	rounds := 2
	cfg := runConfig{
		Rounds: &rounds, Repo: "o/r", Milestone: "v1", PermissionMode: "auto", Checkout: "/src/r", NotifyCommand: "secret", Parallel: 1,
		UpdateEvery: 5, IdleExit: 6, NoMerge: true, Agent: "claude", AgentSet: true, ImplementSkill: "my-skill",
	}

	raw, err := json.Marshal(cfg.core())

	require.NoError(t, err)
	assert.JSONEq(t, `{"rounds":2,"repo":"o/r","milestone":"v1","permission_mode":"auto","checkout":"/src/r","agent":"claude",
		"implement_skill":"my-skill","parallel":1,"update_every":5,"idle_exit":6,"no_merge":true,"triage":true}`, string(raw))

	cfg.NoTriage = true
	assert.False(t, cfg.core().Triage)
	assert.Nil(t, cfg.core().KiroTrustTools, "tools that are not set are not recorded")
}

// TestRunConfig_coreKiroTrustTools checks that the three states of the tools of the Kiro workers stay apart on the way
// to the log and back, through run_started and run_resumed.
func TestRunConfig_coreKiroTrustTools(t *testing.T) {
	tests := []struct {
		name     string
		wantJSON string
		tools    []string
	}{
		{
			name: "not set trusts all",
			wantJSON: `{"repo":"o/r","permission_mode":"","agent":"kiro","parallel":0,"update_every":0,
				"idle_exit":0,"no_merge":false,"triage":true}`,
		},
		{
			name: "empty trusts none", tools: []string{},
			wantJSON: `{"repo":"o/r","permission_mode":"","agent":"kiro","kiro_trust_tools":[],"parallel":0,"update_every":0,
				"idle_exit":0,"no_merge":false,"triage":true}`,
		},
		{
			name: "a list", tools: []string{"fs_read", "fs_write"},
			wantJSON: `{"repo":"o/r","permission_mode":"","agent":"kiro","kiro_trust_tools":["fs_read","fs_write"],"parallel":0,"update_every":0,
				"idle_exit":0,"no_merge":false,"triage":true}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := runConfig{Repo: "o/r", Agent: "kiro", KiroTrustTools: tt.tools}

			started, err := json.Marshal(core.RunStarted{Config: cfg.core()})
			require.NoError(t, err)
			assert.JSONEq(t, `{"config":`+tt.wantJSON+`}`, string(started))

			events := []core.Event{{Type: core.EventRunStarted, Payload: started, Seq: 1, Version: core.SchemaVersion}}

			state, err := replay(events)
			require.NoError(t, err)
			assert.Equal(t, tt.tools, recordedTrust(state.Run.Config.KiroTrustTools), "after run_started")

			// A resume that gives nothing records what the log had.
			var change string

			cfg.KiroTrustTools, change = resumedTrust(&runConfig{Agent: "kiro"}, &state.Run)
			assert.Empty(t, change)

			resumed, err := json.Marshal(core.RunResumed{Config: cfg.core()})
			require.NoError(t, err)
			assert.JSONEq(t, `{"config":`+tt.wantJSON+`}`, string(resumed))

			state, err = replay(append(events, core.Event{Type: core.EventRunResumed, Payload: resumed, Seq: 2, Version: core.SchemaVersion}))
			require.NoError(t, err)
			assert.Equal(t, tt.tools, recordedTrust(state.Run.Config.KiroTrustTools), "after run_resumed")
		})
	}
}

// The recorded tools are a list of their own: changing the setting later does not change what was recorded.
func TestRunConfig_coreCopiesKiroTrustTools(t *testing.T) {
	cfg := runConfig{KiroTrustTools: []string{"fs_read"}}
	recorded := cfg.core()
	cfg.KiroTrustTools[0] = "fs_write"

	require.NotNil(t, recorded.KiroTrustTools)
	assert.Equal(t, []string{"fs_read"}, *recorded.KiroTrustTools)
}

// recordedAgents returns the agent that each run_started and run_resumed event of the run of o/repo records.
func (w *world) recordedAgents(t *testing.T) []string {
	t.Helper()

	events, err := store.Load(filepath.Join(store.RunDir(w.home, "o/repo", ""), store.LogFile))
	require.NoError(t, err)

	var agents []string

	for _, e := range events {
		if e.Type != core.EventRunStarted && e.Type != core.EventRunResumed {
			continue
		}

		var p struct {
			Config map[string]any `json:"config"`
		}

		require.NoError(t, json.Unmarshal(e.Payload, &p))

		agent, _ := p.Config["agent"].(string)
		agents = append(agents, agent)
	}

	return agents
}

// startedWith writes the log of a run of o/repo that was started, as recorded by config.
func (w *world) startedWith(t *testing.T, config string) {
	t.Helper()

	l, err := store.Open(store.RunDir(w.home, "o/repo", ""), systemClock{})
	require.NoError(t, err)

	_, err = l.Append(t.Context(), core.EventRunStarted, json.RawMessage(`{"config":`+config+`}`))
	require.NoError(t, err)
	require.NoError(t, l.Close())
}

// A new run records its agent, and a resumed one keeps it.
func TestRun_RecordsAgent(t *testing.T) {
	w := newWorld(t)
	w.write(t, "status: failed no network", w.bin, "result-7")
	w.write(t, "status: failed no network", w.bin, "result-8")

	require.NoError(t, w.muster(t.Context(), io.Discard))
	require.NoError(t, w.muster(t.Context(), io.Discard))

	assert.Equal(t, []string{"claude", "claude"}, w.recordedAgents(t))
}

// A log written before the agent was recorded is that of a claude run: it resumes as one, also with --agent claude.
func TestRun_OldLogResumesAsClaude(t *testing.T) {
	for _, args := range [][]string{nil, {"--agent", "claude"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			w := newWorld(t)
			w.write(t, "status: failed no network", w.bin, "result-7")
			w.write(t, "status: failed no network", w.bin, "result-8")
			w.startedWith(t, `{"repo":"o/repo","permission_mode":"auto","parallel":1,"update_every":10,"idle_exit":0,"no_merge":true}`)

			var out output

			require.NoError(t, w.muster(t.Context(), &out, args...))
			assert.Contains(t, out.messages(), "Resuming the run started at ")
			assert.NotContains(t, out.messages(), "The run goes on with agent")
			assert.Len(t, w.starts(t), 2)
			assert.Equal(t, []string{"", "claude"}, w.recordedAgents(t))
		})
	}
}

// A run goes on with the agent it was started with: another one is refused before anything starts or is recorded.
func TestRun_ResumeWithAnotherAgent(t *testing.T) {
	tests := []struct {
		env     string
		name    string
		config  string
		wantErr string
		wantOut string
		args    []string
	}{
		{
			name: "flag", config: `{"repo":"o/repo","agent":"kiro"}`, args: []string{"--agent", "claude"},
			wantErr: "the run was started with agent kiro, not claude: pass --agent kiro or leave the agent unset",
		},
		{
			name: "environment", config: `{"repo":"o/repo","agent":"kiro"}`, env: "claude",
			wantErr: "the run was started with agent kiro, not claude: pass --agent kiro or leave the agent unset",
		},
		{
			name: "old log", config: `{"repo":"o/repo"}`, args: []string{"--agent", "kiro"},
			wantErr: "the run was started with agent claude, not kiro: pass --agent claude or leave the agent unset",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			if tt.env != "" {
				t.Setenv("MUSTER_AGENT", tt.env)
			}

			if tt.config != "" {
				w.startedWith(t, tt.config)
			}

			var out output

			require.EqualError(t, w.muster(t.Context(), &out, tt.args...), tt.wantErr)
			assert.Empty(t, w.starts(t))
			assert.Empty(t, w.calls(t, ""), "claude is not run")

			if tt.wantOut != "" {
				assert.Contains(t, out.messages(), tt.wantOut)
			}

			events, err := store.Load(filepath.Join(store.RunDir(w.home, "o/repo", ""), store.LogFile))
			require.NoError(t, err)
			assert.Len(t, events, min(len(tt.config), 1), "nothing is recorded")
		})
	}
}

// "muster status" shows the tools that the workers of a Kiro run may use, as the run's log records them.
func TestStatus_KiroTrustTools(t *testing.T) {
	tests := []struct {
		name   string
		config string
		want   string
	}{
		{name: "kiro, old log trusts all", config: `{"repo":"o/repo","agent":"kiro"}`, want: "kiro_trust_tools: (all)\n"},
		{name: "kiro, none", config: `{"repo":"o/repo","agent":"kiro","kiro_trust_tools":[]}`, want: "kiro_trust_tools: (none)\n"},
		{
			name: "kiro, a list", config: `{"repo":"o/repo","checkout":"/src/repo","agent":"kiro","kiro_trust_tools":["fs_read","fs_write"]}`,
			want: "checkout: /src/repo\nkiro_trust_tools: fs_read,fs_write\nimplement_skill: ",
		},
		{name: "claude", config: `{"repo":"o/repo","agent":"claude","kiro_trust_tools":["fs_read"]}`},
		{name: "agent not recorded", config: `{"repo":"o/repo","kiro_trust_tools":["fs_read"]}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.startedWith(t, tt.config)

			out, err := statusCmd(t)
			require.NoError(t, err)

			if tt.want == "" {
				assert.NotContains(t, out, "kiro_trust_tools")

				return
			}

			assert.Contains(t, out, tt.want)
		})
	}
}

// "muster status" and "muster answer" use the agent that the run's log records, and fail on one they do not know.
func TestStatusAndAnswer_AgentFromLog(t *testing.T) {
	tests := []struct {
		name    string
		agent   string
		wantErr string
	}{
		{name: "unknown", agent: "codex", wantErr: `invalid agent "codex": must be one of claude, kiro`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.startedWith(t, `{"repo":"o/repo","agent":"`+tt.agent+`"}`)

			_, err := statusCmd(t)
			require.EqualError(t, err, tt.wantErr)

			_, err = answerCmd(t.Context(), "", "7", "A")
			require.EqualError(t, err, tt.wantErr)
			assert.Empty(t, w.calls(t, ""), "claude is not run")
		})
	}
}
