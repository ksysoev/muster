package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	acceptAnswer = `{"type":"result","is_error":false,"result":"{\"verdicts\":[` +
		`{\"issue\":31,\"verdict\":\"accept\",\"reason\":\"It leaks indeed.\"}]}"}`
	reviewAnswer = `{"type":"result","is_error":false,"result":"{\"verdicts\":[` +
		`{\"issue\":31,\"verdict\":\"review\",\"question\":\"Do we care?\",\"reason\":\"It is rare.\"}]}"}`
	duplicateAnswer = `{"type":"result","is_error":false,"result":"{\"verdicts\":[` +
		`{\"issue\":31,\"verdict\":\"duplicate\",\"duplicate_of\":7,\"reason\":\"It leaks there, too.\",\"detail\":\"Only at night.\"}]}"}`
)

// committedWorld is a world whose checkout has a commit that is on origin, too, which a triage session gets the files of.
func committedWorld(t *testing.T) *world {
	t.Helper()

	w := newWorld(t)
	git(t, w.repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
		"commit", "--quiet", "--allow-empty", "-m", "first")
	git(t, w.repo, "update-ref", "refs/remotes/origin/HEAD", "HEAD")

	return w
}

// followUpWorld is a world where issue 31, a follow-up, is all there is to do.
func followUpWorld(t *testing.T) *world {
	t.Helper()

	w := committedWorld(t)
	for _, name := range []string{"closed-7", "closed-8"} {
		w.write(t, "", w.github, name)
	}

	w.write(t, "follow-up\nneeds-triage\n", w.github, "labels-31")

	return w
}

// onGitHub returns what is in the file name of the fake gh, or "" when it is not there.
func (w *world) onGitHub(t *testing.T, name string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(w.github, name))
	if !os.IsNotExist(err) {
		require.NoError(t, err)
	}

	return string(data)
}

// A worker files a follow-up. It is triaged while the worker goes on, and started once the issue it waits for is closed.
func TestRun_TriageStartsAFollowUp(t *testing.T) {
	w := committedWorld(t)
	w.write(t, "", w.github, "closed-8")
	w.write(t, acceptAnswer, w.bin, "triage-answer")

	var out output

	put := func(data string, elem ...string) func() {
		return func() { _ = os.WriteFile(filepath.Join(elem...), []byte(data), 0o600) }
	}

	out.when(t, func() {
		put("follow-up\nneeds-triage\n", w.github, "labels-31")()
		put("status: pr-open https://github.com/o/repo/pull/40\nfollow-ups: #31\n", w.bin, "result-7")()
	}, "#7 working\n")
	out.when(t, put("0", w.github, "merge-in"), "#31 triage: accepted", "Waiting for you to merge or close #7")
	out.when(t, put("status: stopped enough\n", w.bin, "result-31"), "#31 working\n")

	require.NoError(t, w.muster(t.Context(), &out))

	messages := out.messages()
	assert.Contains(t, messages, "triaging #31\n")
	assert.Equal(t, 1, strings.Count(messages, "#31 triage: accepted: It leaks indeed.\n"), messages)
	assert.True(t, strings.HasSuffix(messages, "Run finished: done\n"), messages)
	assert.Contains(t, out.String(), "triage: accepted #31\n", "the status table")
	assert.Contains(t, out.String(), "\nTriaged:\n", "the final report")

	starts := w.starts(t)
	require.Len(t, starts, 2, messages)
	assert.Contains(t, starts[1], "--name repo-31 ")

	sessions := w.calls(t, "triage ")
	require.Len(t, sessions, 1, "one session")
	assert.Contains(t, sessions[0], " --tools=Read,Grep,Glob ")
	assert.Regexp(t, `Read the file .\S+/muster/skills/triage-issues-[0-9a-f]{12}/SKILL\.md. and follow it`, sessions[0])

	assert.Equal(t, "follow-up\n", w.onGitHub(t, "labels-31"))
	assert.Contains(t, w.onGitHub(t, "comments-31"), "**Triage: accepted.** It leaks indeed.\n\n<!-- muster-triage: ")

	facts := regexp.MustCompile("`(\\S+/triage/facts/triage\\.md)`").FindStringSubmatch(sessions[0])
	require.Len(t, facts, 2)

	data, err := os.ReadFile(facts[1])
	require.NoError(t, err)
	assert.Contains(t, string(data), "- #31: issues/31.md; follow-up of #7: issues/7.md\n")

	status, err := statusCmd(t)
	require.NoError(t, err)
	assert.Contains(t, status, "triage: accepted #31\n")
}

// A follow-up that names no blocker waits for the pull request of its source all the same. The issue after it does not
// wait, and the run says once what the follow-up waits for.
func TestRun_FollowUpWaitsForItsSource(t *testing.T) {
	w := committedWorld(t)
	w.write(t, "<!-- follow-up-of: #7 -->", w.github, "body-31")
	w.write(t, acceptAnswer, w.bin, "triage-answer")
	w.write(t, "status: stopped enough\n", w.bin, "result-8")
	w.write(t, "status: stopped enough\n", w.bin, "result-31")

	var out output

	put := func(data string, elem ...string) func() {
		return func() { _ = os.WriteFile(filepath.Join(elem...), []byte(data), 0o600) }
	}

	const waits = "#31 waits for #7, its source\n"

	out.when(t, put("follow-up\nneeds-triage\n", w.github, "labels-31"), "#7 working\n")
	out.when(t, put("status: pr-open https://github.com/o/repo/pull/40\nfollow-ups: #31\n", w.bin, "result-7"), waits)
	out.when(t, put("0", w.github, "merge-in"), waits, "#8 stopped", "Waiting for you to merge or close #7")

	require.NoError(t, w.muster(t.Context(), &out))

	messages := out.messages()
	assert.Equal(t, 1, strings.Count(messages, waits), messages)
	assert.True(t, strings.HasSuffix(messages, "Run finished: done\n"), messages)
	assert.Contains(t, out.String(), " · 1 held (#31 ← #7) · ", "the status table")

	_, after, found := strings.Cut(messages, "#7: pull request is merged\n")
	require.True(t, found, messages)
	assert.Contains(t, after, "#31 started: ", "after the merge")

	starts := w.starts(t)
	require.Len(t, starts, 3, messages)
	assert.Contains(t, starts[1], "--name repo-8 ")
	assert.Contains(t, starts[2], "--name repo-31 ")
}

// An issue that a person has to decide on gets the question and the label. When GitHub fails between the two, the next
// run finishes it without a second comment.
func TestRun_TriageAsksTheUser(t *testing.T) {
	w := followUpWorld(t)
	w.write(t, reviewAnswer, w.bin, "triage-answer")
	w.write(t, "", w.github, "refuse-label")

	var first output

	require.NoError(t, w.muster(t.Context(), &first))
	assert.Contains(t, first.messages(), "#31 triage: the verdict review could not be applied (", first.messages())
	assert.Contains(t, first.messages(), "left to you\n")
	assert.Equal(t, "follow-up\nneeds-triage\n", w.onGitHub(t, "labels-31"))

	require.NoError(t, os.Remove(filepath.Join(w.github, "refuse-label")))
	require.NoError(t, os.Remove(filepath.Join(w.bin, "triage-answer")))

	var second output

	require.NoError(t, w.muster(t.Context(), &second))
	assert.Contains(t, second.messages(), "#31 triage: needs review\n")
	assert.Equal(t, 1, strings.Count(second.messages(), "Do we care?"), "the user is asked once: "+second.messages())
	assert.Equal(t, "follow-up\nneeds-review\n", w.onGitHub(t, "labels-31"))
	assert.Equal(t, 1, strings.Count(w.onGitHub(t, "comments-31"), "muster-triage"), "one comment")
	assert.Contains(t, w.onGitHub(t, "label-made"), "name=needs-review")
	assert.Len(t, w.calls(t, "triage "), 1, "the verdict is known")
	assert.Empty(t, w.starts(t))

	var third output

	require.NoError(t, w.muster(t.Context(), &third))
	assert.Len(t, w.calls(t, "triage "), 1)
	assert.Equal(t, 1, strings.Count(w.onGitHub(t, "comments-31"), "muster-triage"))
}

// An issue of someone outside the project that the session accepts waits for the user, and is started once the label is gone.
func TestRun_TriageHoldsAnIssueOfAStranger(t *testing.T) {
	for name, tt := range map[string]struct{ author, want string }{
		"stranger": {
			author: `"authorAssociation":"CONTRIBUTOR","author":{"login":"ann"}`, want: "Its author, ann, is not part of the project",
		},
		"deleted account": {author: `"authorAssociation":"NONE","author":null`, want: "Its author is not known"},
	} {
		t.Run(name, func(t *testing.T) {
			w := followUpWorld(t)
			w.write(t, tt.author, w.github, "author-31")
			w.write(t, acceptAnswer, w.bin, "triage-answer")

			var first output

			require.NoError(t, w.muster(t.Context(), &first))
			assert.Contains(t, first.messages(), "#31 triage: needs review\n")
			assert.Equal(t, 1, strings.Count(first.messages(), tt.want+", so a person has to decide. Triage would accept it: It leaks indeed."),
				first.messages())
			assert.Equal(t, "follow-up\nneeds-review\n", w.onGitHub(t, "labels-31"))
			assert.Contains(t, w.onGitHub(t, "comments-31"), "**Triage: needs review.** Is this to be worked on? "+tt.want)
			assert.Empty(t, w.starts(t))

			w.write(t, "follow-up\n", w.github, "labels-31")
			w.write(t, "status: stopped enough\n", w.bin, "result-31")

			var second output

			require.NoError(t, w.muster(t.Context(), &second))
			assert.Len(t, w.starts(t), 1, second.messages())
			assert.Len(t, w.calls(t, "triage "), 1)
		})
	}
}

func TestRun_TriageGivesUp(t *testing.T) {
	w := followUpWorld(t)

	var out output

	require.NoError(t, w.muster(t.Context(), &out))
	assert.Contains(t, out.messages(), "triage gave no usable verdict for #31: the triage session failed: no luck, trying once more\n")
	assert.Contains(t, out.messages(), "triage gave no usable verdict for #31: the triage session failed: no luck, left to you\n")
	assert.Contains(t, out.messages(), "#31 needs triage")
	assert.Len(t, w.calls(t, "triage "), 2)
	assert.Empty(t, w.onGitHub(t, "comments-31"))
	assert.Equal(t, "follow-up\nneeds-triage\n", w.onGitHub(t, "labels-31"))
}

// limitAnswer is the output of a session that ended at the limit called name, which resets at the time reset.
func limitAnswer(name string, reset time.Time) string {
	return fmt.Sprintf(`{"type":"system","subtype":"init"}
{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d,"rateLimitType":"five_hour"}}
{"type":"result","is_error":true,"api_error":"usage_limit_reached","result":"You've hit your %s · resets 3pm"}
`, reset.Unix(), name)
}

// At a limit that resets much later there is one session, and the issue is left to the user at once. The next run tries again.
func TestRun_TriageLimitLeftToTheUser(t *testing.T) {
	w := followUpWorld(t)
	reset := time.Now().Add(72 * time.Hour)
	w.write(t, limitAnswer("weekly limit", reset), w.bin, "triage-answer")

	var out output

	require.NoError(t, w.muster(t.Context(), &out))
	assert.Contains(t, out.messages(),
		"triage of #31 stopped at a usage limit (weekly limit, resets "+reset.Format("Mon 2 Jan 15:04")+"), left to you\n")
	assert.Contains(t, out.messages(), "#31 needs triage")
	assert.Contains(t, out.messages(), "Run finished: nothing ready.")
	assert.Equal(t, "follow-up\nneeds-triage\n", w.onGitHub(t, "labels-31"))

	sessions := w.calls(t, "triage ")
	require.Len(t, sessions, 1)
	assert.Contains(t, sessions[0], " --output-format stream-json --verbose ")

	w.write(t, reviewAnswer, w.bin, "triage-answer")

	var second output

	require.NoError(t, w.muster(t.Context(), &second))
	assert.Len(t, w.calls(t, "triage "), 2)
	assert.Contains(t, second.messages(), "#31 triage: needs review\n")
}

// At a limit that resets soon the run waits, and one that is resumed before the reset goes on waiting.
func TestRun_TriageLimitWaits(t *testing.T) {
	w := followUpWorld(t)
	w.write(t, limitAnswer("session limit", time.Now().Add(2*time.Hour)), w.bin, "triage-answer")

	const shown = "triage: waiting until "

	run := func(said string) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var out output

		out.when(t, func() {
			time.Sleep(100 * time.Millisecond) // time for a session that must not start
			cancel()
		}, said, shown)
		require.NoError(t, w.muster(ctx, &out))
		require.ErrorIs(t, ctx.Err(), context.Canceled, "the run ended by itself: "+out.messages())

		assert.Equal(t, 1, strings.Count(out.messages(), said), out.messages())
		assert.NotContains(t, out.messages(), "#31 needs triage")
		assert.Contains(t, out.String(), "#31: triage waits for a usage limit (session limit, resets ", "the final report")
		assert.Len(t, w.calls(t, "triage "), 1)
	}

	run("triage of #31 stopped at a usage limit (session limit), waiting until ")
	run("Triage: waiting until ")
}

func TestRun_NoTriage(t *testing.T) {
	for name, tt := range map[string]struct {
		env  map[string]string
		args []string
	}{
		"flag":        {args: []string{"--no-triage"}},
		"environment": {env: map[string]string{"MUSTER_NO_TRIAGE": "true"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := followUpWorld(t)
			w.write(t, acceptAnswer, w.bin, "triage-answer")

			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			var out output

			require.NoError(t, w.muster(t.Context(), &out, tt.args...))
			assert.Contains(t, out.messages(), "no_triage: true\n")
			assert.Contains(t, out.messages(), "#31 needs triage")
			assert.Empty(t, w.calls(t, "triage "))
			assert.Empty(t, w.onGitHub(t, "comments-31"))
			assert.Equal(t, "follow-up\nneeds-triage\n", w.onGitHub(t, "labels-31"))
		})
	}
}

// Ctrl-C while a session goes on ends it, and the next run starts a new one.
func TestRun_TriageInterrupted(t *testing.T) {
	w := followUpWorld(t)
	w.write(t, "", w.bin, "slow")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var first output

	first.when(t, cancel, "triaging #31\n")
	require.NoError(t, w.muster(ctx, &first))
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	assert.Contains(t, first.String(), "#31 was being judged, the next run judges it again")

	require.NoError(t, os.Remove(filepath.Join(w.bin, "slow")))
	w.write(t, reviewAnswer, w.bin, "triage-answer")

	var second output

	require.NoError(t, w.muster(t.Context(), &second))
	assert.Contains(t, second.messages(), "#31 triage: needs review\n")
}

// A duplicate is closed once GitHub lets muster, with one comment on each of the two issues, although the first run does
// not get to the end.
func TestRun_TriageClosesADuplicate(t *testing.T) {
	w := committedWorld(t)
	w.write(t, "", w.github, "closed-8")
	// The label keeps a worker off the other issue, which does not wait for a person.
	w.write(t, `,"labels":{"nodes":[{"name":"question"}]}`, w.github, "fields-7")
	w.write(t, "", w.github, "refuse-close")
	w.write(t, "follow-up\nneeds-triage\n", w.github, "labels-31")
	w.write(t, duplicateAnswer, w.bin, "triage-answer")

	var first output

	require.NoError(t, w.muster(t.Context(), &first))
	assert.Contains(t, first.messages(), "left to you\n")
	assert.Empty(t, w.onGitHub(t, "closes"))
	assert.Equal(t, "follow-up\nneeds-triage\n", w.onGitHub(t, "labels-31"))

	require.NoError(t, os.Remove(filepath.Join(w.github, "refuse-close")))

	var second output

	require.NoError(t, w.muster(t.Context(), &second))
	assert.Equal(t, 1, strings.Count(second.messages(), "#31 duplicate of #7, closed\n"), second.messages())
	assert.NotContains(t, second.messages(), "gone #31")
	assert.Regexp(t, `(?s)\nTriaged:\n[^\n]*#31 duplicate of #7, closed\n`, second.String())

	assert.Equal(t, "issue=I_31 -f original=I_7\n", w.onGitHub(t, "closes"))
	assert.Equal(t, "follow-up\n", w.onGitHub(t, "labels-31"))
	assert.Equal(t, 1, strings.Count(w.onGitHub(t, "comments-31"), "**Triage: duplicate of #7.** It leaks there, too."))
	assert.Equal(t, 1, strings.Count(w.onGitHub(t, "comments-7"),
		"**Triage: #31 is a duplicate of this issue.** What it adds, to be checked and not a requirement: Only at night."))
	assert.Len(t, w.calls(t, "triage "), 1, "the verdict is known")
}

// A duplicate of an issue that waits for a person is left to the user, whatever it adds, and nothing is written to that issue.
func TestRun_TriageAsksAboutADuplicateOfOneThatWaits(t *testing.T) {
	w := committedWorld(t)
	w.write(t, "", w.github, "closed-8")
	w.write(t, `,"labels":{"nodes":[{"name":"needs-review"}]}`, w.github, "fields-7")
	w.write(t, "follow-up\nneeds-triage\n", w.github, "labels-31")
	w.write(t, duplicateAnswer, w.bin, "triage-answer")

	var out output

	require.NoError(t, w.muster(t.Context(), &out))

	question := "Is this a duplicate of #7, which waits for a decision itself? Triage would close this one: It leaks there, too."

	assert.Contains(t, out.messages(), question)
	assert.Empty(t, w.onGitHub(t, "closes"))
	assert.Empty(t, w.onGitHub(t, "comments-7"))
	assert.Equal(t, 1, strings.Count(w.onGitHub(t, "comments-31"), "**Triage: needs review.** "+question))
	assert.Equal(t, "follow-up\nneeds-review\n", w.onGitHub(t, "labels-31"))
}

// A duplicate that adds something to an issue with a worker is left to the user, and nothing is written to that issue.
func TestRun_TriageAsksAboutADuplicateOfOneInProgress(t *testing.T) {
	w := committedWorld(t)
	w.write(t, "", w.github, "closed-8")
	w.write(t, "follow-up\nneeds-triage\n", w.github, "labels-31")
	w.write(t, duplicateAnswer, w.bin, "triage-answer")

	const question = "#7 is already being worked on. Does that cover this, which is to be checked and not a requirement: Only at night."

	var out output

	out.when(t, func() { _ = os.WriteFile(filepath.Join(w.bin, "result-7"), []byte("status: stopped enough\n"), 0o600) },
		"#7 working\n", question)
	require.NoError(t, w.muster(t.Context(), &out))

	assert.Contains(t, out.messages(), "#31 triage: not closed as a duplicate of #7, which is already being worked on\n")
	assert.Empty(t, w.onGitHub(t, "closes"))
	assert.Empty(t, w.onGitHub(t, "comments-7"))
	assert.Equal(t, 1, strings.Count(w.onGitHub(t, "comments-31"), "**Triage: needs review.** "+question))
	assert.Equal(t, "follow-up\nneeds-review\n", w.onGitHub(t, "labels-31"))
}

// In a run with a milestone, a duplicate of an issue outside it is left to the user, and nothing is written to that issue.
func TestRun_TriageAsksAboutADuplicateOfOneOutsideTheMilestone(t *testing.T) {
	for name, tt := range map[string]struct{ fields, where string }{
		"another milestone": {fields: `,"milestone":{"number":2,"title":"B"}`, where: `but in "B"`},
		"no milestone":      {where: "and has none"},
	} {
		t.Run(name, func(t *testing.T) {
			w := committedWorld(t)
			w.write(t, `[{"number":1,"title":"A","dueOn":null},{"number":2,"title":"B","dueOn":null}]`, w.github, "milestones")
			w.write(t, "", w.github, "closed-8")
			w.write(t, "", w.github, "outside-7")
			w.write(t, tt.fields, w.github, "fields-7")
			w.write(t, `,"milestone":{"number":1,"title":"A"}`, w.github, "fields-31")
			w.write(t, "follow-up\nneeds-triage\n", w.github, "labels-31")
			w.write(t, duplicateAnswer, w.bin, "triage-answer")

			var out output

			require.NoError(t, w.muster(t.Context(), &out, "--milestone", "A"))

			question := "Is this a duplicate of #7, which is not in the milestone of this run " + tt.where + "? " +
				"Triage would close this one: It leaks there, too."

			assert.Contains(t, out.messages(), "#31 triage: not closed as a duplicate of #7, which is not in the milestone of the run\n")
			assert.Contains(t, out.messages(), question)
			assert.Empty(t, w.onGitHub(t, "closes"))
			assert.Empty(t, w.onGitHub(t, "comments-7"))
			assert.Equal(t, 1, strings.Count(w.onGitHub(t, "comments-31"), "**Triage: needs review.** "+question))
			assert.Equal(t, "follow-up\nneeds-review\n", w.onGitHub(t, "labels-31"))
		})
	}
}

// A duplicate of an issue in the milestone of the run is closed, also after that milestone got another title.
func TestRun_TriageClosesADuplicateInARenamedMilestone(t *testing.T) {
	w := committedWorld(t)
	w.write(t, `[{"number":1,"title":"A","dueOn":null}]`, w.github, "milestones")
	w.write(t, "", w.github, "closed-8")
	w.write(t, `,"labels":{"nodes":[{"name":"question"}]},"milestone":{"number":1,"title":"A"}`, w.github, "fields-7")
	w.write(t, `,"milestone":{"number":1,"title":"A"}`, w.github, "fields-31")
	w.write(t, "", w.github, "refuse-close")
	w.write(t, "follow-up\nneeds-triage\n", w.github, "labels-31")
	w.write(t, duplicateAnswer, w.bin, "triage-answer")

	var first output

	require.NoError(t, w.muster(t.Context(), &first, "--milestone", "A"))
	assert.Empty(t, w.onGitHub(t, "closes"))

	w.write(t, `[{"number":1,"title":"B","dueOn":null}]`, w.github, "milestones")
	w.write(t, `,"labels":{"nodes":[{"name":"question"}]},"milestone":{"number":1,"title":"B"}`, w.github, "fields-7")
	w.write(t, `,"milestone":{"number":1,"title":"B"}`, w.github, "fields-31")
	require.NoError(t, os.Remove(filepath.Join(w.github, "refuse-close")))

	var second output

	require.NoError(t, w.muster(t.Context(), &second, "--milestone", "A"))
	assert.Contains(t, second.messages(), "#31 duplicate of #7, closed\n")
	assert.Equal(t, 1, strings.Count(w.onGitHub(t, "closes"), "issue=I_31"))
}

// A triage follows the skill that the user chose, with the limits and the rules for the answer that muster's own has. The
// log records it, a resumed run keeps it unless another one is given, and the status shows it.
func TestRun_TriageSkill(t *testing.T) {
	w := followUpWorld(t)
	w.write(t, reviewAnswer, w.bin, "triage-answer")
	w.write(t, "x", w.config, "skills", "mine", "SKILL.md")
	w.write(t, "x", w.repo, "prompts", "triage.md")

	repo, err := filepath.EvalSymlinks(w.repo)
	require.NoError(t, err)

	file := filepath.Join(repo, "prompts", "triage.md")

	config, err := filepath.EvalSymlinks(w.config)
	require.NoError(t, err)

	steps := []struct {
		want       string
		wantRead   string
		wantChange string
		args       []string
	}{
		{args: []string{"--triage-skill", "mine"}, want: "mine", wantRead: "Read the file `" + config + "/skills/mine/SKILL.md` and follow it "},
		{want: "mine", wantRead: "/skills/mine/SKILL.md` and follow it "},
		{
			args: []string{"--triage-skill", "./prompts/triage.md"}, want: file, wantRead: "/triage/skill/triage.md` and follow it ",
			wantChange: "\ntriage_skill changes from mine to " + file + ".\n",
		},
		{want: file, wantRead: "/triage/skill/triage.md` and follow it "},
	}

	for i, step := range steps {
		// The label is set again, so the issue is judged again.
		w.write(t, "needs-triage\n", w.github, "labels-31")

		var out output

		require.NoError(t, w.muster(t.Context(), &out, step.args...), out.String())
		assert.Contains(t, out.messages(), "\ntriage_skill: "+step.want+"\n")

		if step.wantChange == "" {
			assert.NotContains(t, out.messages(), "triage_skill changes")
		} else {
			assert.Contains(t, out.messages(), step.wantChange)
		}

		sessions := w.calls(t, "triage ")
		if i < 3 { // An issue is judged at most 3 times in a run.
			require.Len(t, sessions, i+1, out.messages())
			assert.Contains(t, sessions[i], step.wantRead)
			assert.Contains(t, sessions[i], " --tools=Read,Grep,Glob ")
			assert.Contains(t, sessions[i], "There are no other verdicts")
		}

		status, err := statusCmd(t)
		require.NoError(t, err)
		assert.Contains(t, status, "\ntriage_skill: "+step.want+"\n")
	}

	written, err := filepath.Glob(filepath.Join(w.home, "muster", "skills", "triage-issues-*"))
	require.NoError(t, err)
	assert.Empty(t, written, "the built-in skill is not written")
}

// A run that triages with another skill goes back to muster's own with built-in, although a skill of that name is installed,
// and later resumes stay with it.
func TestRun_TriageSkillBuiltIn(t *testing.T) {
	w := followUpWorld(t)
	w.write(t, reviewAnswer, w.bin, "triage-answer")
	w.write(t, "x", w.config, "skills", "mine", "SKILL.md")
	w.write(t, "x", w.config, "skills", "built-in", "SKILL.md")

	steps := []struct {
		want       string
		wantRead   string
		wantChange string
		args       []string
	}{
		{args: []string{"--triage-skill", "mine"}, want: "mine", wantRead: "/skills/mine/SKILL.md` and follow it "},
		{
			args: []string{"--triage-skill", "built-in"}, want: "(built-in)", wantRead: "/muster/skills/triage-issues-",
			wantChange: "\ntriage_skill changes from mine to (built-in).\n",
		},
		{want: "(built-in)", wantRead: "/muster/skills/triage-issues-"},
	}

	for i, step := range steps {
		// The label is set again, so the issue is judged again.
		w.write(t, "needs-triage\n", w.github, "labels-31")

		var out output

		require.NoError(t, w.muster(t.Context(), &out, step.args...), out.String())
		assert.Contains(t, out.messages(), "\ntriage_skill: "+step.want+"\n")

		if step.wantChange == "" {
			assert.NotContains(t, out.messages(), "triage_skill changes")
		} else {
			assert.Contains(t, out.messages(), step.wantChange)
		}

		sessions := w.calls(t, "triage ")
		require.Len(t, sessions, i+1, out.messages())
		assert.Contains(t, sessions[i], step.wantRead)

		status, err := statusCmd(t)
		require.NoError(t, err)
		assert.Contains(t, status, "\ntriage_skill: "+step.want+"\n")
	}
}

// A triage skill that is not there is refused like one of the workers, but only when the run triages.
func TestRun_TriageSkillRefused(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  []string
	}{
		{name: "not installed", value: "gone", want: []string{
			"startup checks failed, nothing was started", "skill not found for Claude Code: there is no gone/SKILL.md in ", ".claude/skills",
		}},
		{name: "no file", value: "./gone.md", want: []string{"nothing was started: invalid triage_skill: ", "/gone.md"}},
		{name: "too large", value: "./large.md", want: []string{"nothing was started: invalid triage_skill: ", "at most 1 MiB"}},
		{name: "in the checkout itself", value: "./SKILL.md", want: []string{"nothing was started: invalid triage_skill: ", "the checkout"}},
		{name: "empty", want: []string{"invalid triage_skill: it is empty"}},
		{name: "no name", value: "a b", want: []string{`invalid triage_skill "a b"`}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := followUpWorld(t)
			w.write(t, "x", w.repo, "SKILL.md")
			w.write(t, strings.Repeat("x", 1<<20+1), w.repo, "large.md")

			var out output

			err := w.muster(t.Context(), &out, "--triage-skill", tt.value)

			for _, want := range tt.want {
				require.ErrorContains(t, err, want)
			}

			assert.Empty(t, w.calls(t, "triage "))
			assert.Empty(t, w.recordedSkills(t))

			require.NoError(t, w.muster(t.Context(), &out, "--no-triage", "--triage-skill", tt.value), out.String())
			assert.Empty(t, w.calls(t, "triage "))

			status, err := statusCmd(t)
			require.NoError(t, err)
			assert.NotContains(t, status, "triage_skill")
		})
	}

	t.Run("the same name for both is reported once", func(t *testing.T) {
		w := followUpWorld(t)

		var out output

		err := w.muster(t.Context(), &out, "--triage-skill", "gone", "--implement-skill", "gone")
		require.Error(t, err)
		assert.Equal(t, 1, strings.Count(err.Error(), "skill not found"), err.Error())
	})
}

// kiroVerdicts is the stream of a Kiro session that was denied a tool and then accepted issue 31.
const kiroVerdicts = `{"type":"runStarted","data":{}}
{"type":"sessionUpdate","data":{"sessionId":"sess_t","update":{"sessionUpdate":"tool_call_update","status":"failed"}}}
{"type":"runFinished","data":{"sessionId":"sess_t","status":"success","stopReason":"end_turn",` +
	`"finalText":"{\"verdicts\":[{\"issue\":31,\"verdict\":\"accept\",\"reason\":\"It leaks indeed.\"}]}"}}
`

// triageSessions returns the triage sessions of the fake kiro-cli, a line each.
func (w *world) triageSessions(t *testing.T) []string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(w.bin, "kiro-triage"))
	require.NoError(t, err)

	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// A Kiro worker files a follow-up. It is triaged with Kiro while the worker goes on, whatever the workers may use, and
// started once the issue it waits for is closed.
func TestRun_KiroTriageStartsAFollowUp(t *testing.T) {
	w := newWorld(t)
	kiroWorld(t, w)
	w.write(t, "", w.github, "closed-8")
	w.write(t, "", w.bin, "hold")
	w.write(t, "", w.bin, "release-31")
	w.write(t, "status: pr-open https://github.com/o/repo/pull/40\nfollow-ups: #31\n", w.bin, "result-7")
	w.write(t, "status: stopped enough\n", w.bin, "result-31")
	w.write(t, kiroVerdicts, w.bin, "triage-stream")

	// A worker still held when the test fails is let go, so that it ends before its files are removed.
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(w.bin, "release-7"), nil, 0o600)

		time.Sleep(200 * time.Millisecond)
	})

	put := func(data string, elem ...string) func() {
		return func() { _ = os.WriteFile(filepath.Join(elem...), []byte(data), 0o600) }
	}

	var out output

	out.when(t, func() {
		put("follow-up\nneeds-triage\n", w.github, "labels-31")()
		put("", w.bin, "release-7")()
	}, "#7 working\n")
	out.when(t, put("0", w.github, "merge-in"), "#31 triage: accepted", "Waiting for you to merge or close #7")

	require.NoError(t, w.muster(t.Context(), &out, "--agent", "kiro", "--kiro-trust-tools", "fs_read,execute_bash"))

	messages := out.messages()
	assert.NotContains(t, messages, "Triage is not available")
	assert.Contains(t, messages, "triaging #31\n")
	assert.Equal(t, 1, strings.Count(messages, "#31 triage: accepted: It leaks indeed.\n"), messages)
	assert.Contains(t, messages, "#31 started: session repo-31 ")
	assert.True(t, strings.HasSuffix(messages, "Run finished: done\n"), messages)
	assert.Contains(t, out.String(), "\nTriaged:\n", "the final report")
	assert.Equal(t, "follow-up\n", w.onGitHub(t, "labels-31"))
	assert.Contains(t, w.onGitHub(t, "comments-31"), "**Triage: accepted.** It leaks indeed.\n\n<!-- muster-triage: ")

	sessions := w.triageSessions(t)
	require.Len(t, sessions, 1, "one session")
	assert.Regexp(t, `/triage/session \S+/triage/kiro chat .* --trust-tools= Read the file `, sessions[0])
	assert.Equal(t, []string{"--trust-tools=fs_read,execute_bash", "--trust-tools=", "--trust-tools=fs_read,execute_bash"}, w.kiroTrust(t),
		"the worker of issue 7, the triage and the worker of issue 31")
	assert.Empty(t, w.calls(t, ""), "claude is not run")

	facts := regexp.MustCompile("`(\\S+/triage/session/facts/triage\\.md)`").FindStringSubmatch(sessions[0])
	require.Len(t, facts, 2)

	data, err := os.ReadFile(facts[1])
	require.NoError(t, err)
	assert.Contains(t, string(data), "- #31: issues/31.md; follow-up of #7: issues/7.md\n")
}

// A Kiro session that fails is tried once more, and then the issue is left to the user.
func TestRun_KiroTriageGivesUp(t *testing.T) {
	w := newWorld(t)
	kiroWorld(t, w)
	w.write(t, "", w.github, "closed-7")
	w.write(t, "", w.github, "closed-8")
	w.write(t, "follow-up\nneeds-triage\n", w.github, "labels-31")

	var out output

	require.NoError(t, w.muster(t.Context(), &out, "--agent", "kiro"))
	assert.Contains(t, out.messages(), "triage gave no usable verdict for #31: the triage session failed: no luck, trying once more\n")
	assert.Contains(t, out.messages(), "triage gave no usable verdict for #31: the triage session failed: no luck, left to you\n")
	assert.Len(t, w.triageSessions(t), 2)
	assert.Equal(t, "follow-up\nneeds-triage\n", w.onGitHub(t, "labels-31"))
}

// A Kiro run triages with the skill that the user chose, too, and refuses one that Kiro does not find.
func TestRun_KiroTriageSkill(t *testing.T) {
	w := newWorld(t)
	home := kiroWorld(t, w)
	w.write(t, "", w.github, "closed-7")
	w.write(t, "", w.github, "closed-8")
	w.write(t, "follow-up\nneeds-triage\n", w.github, "labels-31")
	w.write(t, "x", home, ".kiro", "skills", "mine", "SKILL.md")

	var out output

	err := w.muster(t.Context(), &out, "--agent", "kiro", "--triage-skill", "gone")
	require.ErrorContains(t, err, "nothing was started")
	require.ErrorContains(t, err, "skill not found for Kiro: there is no gone/SKILL.md in "+home+"/.kiro/skills")

	require.NoError(t, w.muster(t.Context(), &out, "--agent", "kiro", "--triage-skill", "mine"))

	sessions := w.triageSessions(t)
	require.NotEmpty(t, sessions)
	assert.Regexp(t, "Read the file `\\S+/triage/session/skill/SKILL.md` and follow it", sessions[0])

	status, err := statusCmd(t)
	require.NoError(t, err)
	assert.Contains(t, status, "\ntriage_skill: mine\n")
}
