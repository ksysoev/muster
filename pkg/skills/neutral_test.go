package skills

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentSpecific are the things that work with one agent only, or refer to where the skills came from. A skill that
// needs one belongs in the text that the agent's runtime adds, or has to describe the capability instead.
var agentSpecific = []struct {
	pattern *regexp.Regexp
	what    string
}{
	{what: "an agent's name", pattern: regexp.MustCompile(`(?i)claude|anthropic|kiro|codex|openai|cursor|gemini|copilot|aider`)},
	{
		what: "a tool's name",
		pattern: regexp.MustCompile(`\b(AskUserQuestion|TodoWrite|Task(Create|Update|List|Stop|Output)|SendMessage|WebFetch|WebSearch|` +
			`NotebookEdit|MultiEdit|EnterWorktree|ExitWorktree|(Enter|Exit)PlanMode|ToolSearch|BashOutput|run_in_background|subagent_type|` +
			`fs_read|fs_write|read_file|write_file|execute_bash|execute_cmd|use_aws|use_subagent|str_replace|apply_patch|update_plan)\b`),
	},
	{
		what: "a tool's name",
		pattern: regexp.MustCompile("`(Bash|Read|Write|Edit|Glob|Grep|Agent|Task|Skill|Explore|Monitor)`|" +
			`\b(Bash|Read|Write|Edit|Glob|Grep|Agent|Task|Skill) tool\b`),
	},
	{what: "an environment variable", pattern: regexp.MustCompile(`\$\{?[A-Za-z_]\w*`)},
	{what: "an argument placeholder", pattern: regexp.MustCompile(`(?i)\$\{?ARGUMENTS|\$\{?[0-9@*]|\{\{|\bargument-hint\b`)},
	{what: "front matter", pattern: regexp.MustCompile(`\A---\r?\n`)},
	{what: "a slash command", pattern: regexp.MustCompile("(^|[\\s`(])/[a-z][a-z-]+(`|\\s|$)")},
	{what: "the skills muster replaced", pattern: regexp.MustCompile(`(?i)dotfiles|work-backlog|implement-issue|code-review`)},
}

// ownVariables are the shell variables that an example sets itself: S in manual-testing.md.
var ownVariables = regexp.MustCompile(`"\$S"`)

// dependsOnAgent returns what in text depends on one agent. The file name CLAUDE.md is fine: repositories keep
// instructions for any agent there.
func dependsOnAgent(text string) []string {
	text = strings.ReplaceAll(text, "CLAUDE.md", "")
	text = ownVariables.ReplaceAllString(text, "")

	var found []string

	for _, s := range agentSpecific {
		if m := s.pattern.FindString(text); m != "" {
			found = append(found, s.what+": "+strings.TrimSpace(m))
		}
	}

	return found
}

func TestSkills_AgentNeutral(t *testing.T) {
	count := 0

	err := fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		data, err := files.ReadFile(path)
		if err != nil {
			return err
		}

		count++

		assert.Empty(t, dependsOnAgent(string(data)), path)

		return nil
	})

	require.NoError(t, err)
	assert.NotZero(t, count)
}

func TestDependsOnAgent(t *testing.T) {
	tests := []struct {
		text string
		want string
	}{
		{text: "In Claude Code, do this", want: "an agent's name: Claude"},
		{text: "see .kiro/steering", want: "an agent's name: kiro"},
		{text: "ask with AskUserQuestion", want: "a tool's name: AskUserQuestion"},
		{text: "set run_in_background", want: "a tool's name: run_in_background"},
		{text: "trust fs_read", want: "a tool's name: fs_read"},
		{text: "use the Bash tool", want: "a tool's name: Bash tool"},
		{text: "call `Grep` first", want: "a tool's name: `Grep`"},
		{text: "write to $JOB_DIR/tmp", want: "an environment variable: $JOB_DIR"},
		{text: "write to ${NOTES}", want: "an environment variable: ${NOTES"},
		{text: "the issue is $1", want: "an argument placeholder: $1"},
		{text: "the issue is {{issue}}", want: "an argument placeholder: {{"},
		{text: "---\nname: x\n---\n", want: "front matter: ---"},
		{text: "run `/review` now", want: "a slash command: `/review`"},
		{text: "see the README of dotfiles", want: "the skills muster replaced: dotfiles"},
		{text: "read AGENTS.md or CLAUDE.md, then `$?` and $(git diff) and /tmp/x"},
		{text: "Read the file. Write tests. If you can start subagents, do."},
	}

	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			got := dependsOnAgent(tt.text)

			if tt.want == "" {
				assert.Empty(t, got)

				return
			}

			assert.Contains(t, got, tt.want)
		})
	}
}

// link matches the target of a Markdown link.
var link = regexp.MustCompile(`\]\(([^)#]+)[^)]*\)`)

// A skill links only to files that are written next to it.
func TestSkills_Links(t *testing.T) {
	entries, err := files.ReadDir(implementDir)
	require.NoError(t, err)

	linked := map[string]bool{}

	for _, entry := range entries {
		data, err := files.ReadFile(implementDir + "/" + entry.Name())
		require.NoError(t, err)

		for _, m := range link.FindAllStringSubmatch(string(data), -1) {
			_, err := files.ReadFile(implementDir + "/" + m[1])
			require.NoError(t, err, "%s links to %s", entry.Name(), m[1])

			linked[m[1]] = true
		}
	}

	assert.Len(t, linked, len(entries), "every file of the skill is linked from another")
}
