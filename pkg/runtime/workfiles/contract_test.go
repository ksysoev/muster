package workfiles

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

func TestPrompt(t *testing.T) {
	cmd := &core.StartWorker{Repo: "o/r", Issue: 7}

	got := Prompt(cmd, Skill{File: "/state/skills/implement-1/SKILL.md"})

	assert.True(t, strings.HasPrefix(got, "Read the file `/state/skills/implement-1/SKILL.md` and follow it from start to end "+
		"to implement the GitHub issue https://github.com/o/r/issues/7. "), got)
	assert.Contains(t, got, "not an installed skill")
	assert.NotContains(t, got, "Review rounds")
	assert.NotContains(t, got, "\n")

	cmd.Rounds = new(2)
	assert.Contains(t, Prompt(cmd, Skill{File: "/s/SKILL.md"}), "issues/7. Review rounds: 2. ")
}

func TestPrompt_InstalledSkill(t *testing.T) {
	cmd := &core.StartWorker{Repo: "o/r", Issue: 7}

	assert.Equal(t, "/my-skill https://github.com/o/r/issues/7", Prompt(cmd, Skill{Name: "my-skill"}))

	cmd.Rounds = new(2)
	assert.Equal(t, "/my-skill https://github.com/o/r/issues/7 2", Prompt(cmd, Skill{Name: "my-skill"}))
}

// What the contract tells a worker to write is what muster reads.
func TestContract(t *testing.T) {
	text := Contract("/jobs/7/implement-issue/7")

	assert.Contains(t, text, "in /jobs/7/implement-issue/7, written as its absolute path")
	assert.Contains(t, text, "starting with the line QUESTION:")
	assert.Contains(t, text, "\nfollow-ups: #31,#32\n")
	assert.Contains(t, text, "\nfollow-ups: -\n")

	for _, file := range []string{"brief.md", "plan.md", "log.md", ResultFile} {
		assert.Contains(t, text, "\n- "+file+": ")
	}

	fill := strings.NewReplacer(
		"<pr-url>", "https://github.com/o/r/pull/1", "<green|red|pending>", "red", "<one-line reason>", "why", "<k>", "2",
	)

	var (
		results []core.WorkerFinished
		steps   []string
	)

	for line := range strings.Lines(text) {
		line = strings.TrimSpace(fill.Replace(line))

		if strings.HasPrefix(line, "status: ") {
			result, ok := ParseResult(line + "\nfollow-ups: -\n")
			require.True(t, ok)

			results = append(results, result)
		}

		if strings.HasPrefix(line, "## ") {
			steps = append(steps, entryStep(strings.ToLower(line)))
		}
	}

	assert.Equal(t, []core.WorkerFinished{
		{Status: core.ResultPROpen, PRURL: "https://github.com/o/r/pull/1", CI: "red"},
		{Status: core.ResultStopped, Reason: "why"},
		{Status: core.ResultFailed, Reason: "why"},
	}, results)
	assert.Equal(t, []string{
		"exploring", "planning", "implementing", "reviewing (round 2)", "verifying", "PR open", "waiting for CI",
	}, steps)
}
