package skills

import (
	"fmt"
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

// dependsOnAgent returns what in text depends on one agent. The file name CLAUDE.md is fine: repositories keep
// instructions for any agent there.
func dependsOnAgent(text string) []string {
	text = strings.ReplaceAll(text, "CLAUDE.md", "")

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

		text := string(data)
		if strings.HasSuffix(path, "/"+skillFile) {
			text = checkFrontMatter(t, path, text)
		}

		assert.Empty(t, dependsOnAgent(text), path)

		return nil
	})

	require.NoError(t, err)
	assert.NotZero(t, count)
}

// checkFrontMatter checks that the skill file at path, with the content text, begins with the front matter that every
// agent needs to offer it as an installed skill, and nothing more. It returns the rest of the file.
func checkFrontMatter(t *testing.T, path, text string) string {
	t.Helper()

	text, ok := strings.CutPrefix(text, "---\n")
	require.True(t, ok, "%s has no front matter", path)

	frontMatter, body, ok := strings.Cut(text, "\n---\n")
	require.True(t, ok, "the front matter of %s has no end", path)

	// Agents want the name of the directory, and limit the length of both.
	name := strings.TrimSuffix(path, "/"+skillFile)
	assert.Regexp(t, `^[a-z0-9]+(-[a-z0-9]+)*$`, name)
	assert.LessOrEqual(t, len(name), 64)

	desc := description("---\n" + frontMatter + "\n---\n")
	assert.NotEmpty(t, desc, path)
	assert.LessOrEqual(t, len(desc), 1024, path)
	assert.Empty(t, dependsOnAgent(desc), path)

	assert.YAMLEq(t, fmt.Sprintf("name: %q\ndescription: %q\n", name, desc), frontMatter, path)

	return body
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
	list, err := List()
	require.NoError(t, err)

	for _, skill := range list {
		t.Run(skill.Name, func(t *testing.T) { checkLinks(t, skill.Name) })
	}
}

// checkLinks checks that the files of the skill called name link to each other, and to nothing else.
func checkLinks(t *testing.T, name string) {
	t.Helper()

	entries, err := files.ReadDir(name)
	require.NoError(t, err)

	// Nothing has to link to the file that an agent is told to read.
	linked := map[string]bool{skillFile: true}

	for _, entry := range entries {
		data, err := files.ReadFile(name + "/" + entry.Name())
		require.NoError(t, err)

		for _, m := range link.FindAllStringSubmatch(string(data), -1) {
			_, err := files.ReadFile(name + "/" + m[1])
			require.NoError(t, err, "%s links to %s", entry.Name(), m[1])

			linked[m[1]] = true
		}
	}

	assert.Len(t, linked, len(entries), "every other file of the skill is linked from another")
}
