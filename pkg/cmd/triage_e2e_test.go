package cmd

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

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
	w.write(t, "", w.github, "refuse-close")
	w.write(t, "follow-up\nneeds-triage\n", w.github, "labels-31")
	w.write(t, duplicateAnswer, w.bin, "triage-answer")

	var first output

	first.when(t, func() { _ = os.WriteFile(filepath.Join(w.bin, "result-7"), []byte("status: stopped enough\n"), 0o600) },
		"#7 working\n", "#31 triage: the verdict duplicate could not be applied (")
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
