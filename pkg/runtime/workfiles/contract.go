package workfiles

import (
	"strconv"
	"strings"

	"github.com/ksysoev/muster/pkg/core"
)

// SkillFile is the file of a skill, in the directory named after it.
const SkillFile = "SKILL.md"

// Skill is the skill that a worker follows: one that is installed for its agent, or a file. The zero value is none, for
// a runtime that starts no worker.
type Skill struct {
	// Name is the name of an installed skill. It is empty for a file.
	Name string
	// File is the absolute path of a skill or prompt file. It is not used when Name is set.
	File string
}

// Prompt returns the first message of the worker that cmd starts: to follow skill for the issue, with the review rounds
// when they are set. An installed skill is called as /<name> <issue url> [rounds]. It is one line.
func Prompt(cmd *core.StartWorker, skill Skill) string {
	issue := "https://github.com/" + cmd.Repo + "/issues/" + strconv.Itoa(cmd.Issue)

	if skill.Name != "" {
		prompt := "/" + skill.Name + " " + issue
		if cmd.Rounds != nil {
			prompt += " " + strconv.Itoa(*cmd.Rounds)
		}

		return prompt
	}

	prompt := "Read the file `" + skill.File + "` and follow it from start to end to implement the GitHub issue " + issue + "."

	if cmd.Rounds != nil {
		prompt += " Review rounds: " + strconv.Itoa(*cmd.Rounds) + "."
	}

	return prompt + " Follow that file, and not an installed skill for the same job, also when one has a matching name. " +
		"The files it refers to are next to it."
}

// Contract returns what every worker is told about working under muster, whatever agent runs it and whatever skill it
// follows. It is what muster reads back: the question line, and the notes in the directory notes, whose files
// ParseResult and Step read. notes may describe the directory when its path is not known yet.
func Contract(notes string) string {
	return strings.Join([]string{
		"You are a worker in a muster run. muster is a program that watches this session, reads the files below and tells " +
			"the user when you need them. These rules win over those of a skill.",
		"",
		"Questions: when you need input from the user, write the question as your final message, starting with the line " +
			"QUESTION: (then what you need decided, the options, your recommendation first), and end your turn. " +
			"The answer arrives as a new message; take it as the user's answer and continue.",
		"",
		"Notes: keep your notes (NOTES) in " + notes + ", written as its absolute path, and nowhere else. " +
			"muster reads these files there:",
		"- brief.md: the goal, the acceptance criteria and the scope, once you know them.",
		"- plan.md: the plan, once it is made.",
		"- log.md: one entry per step, added at the end of the file. Add the heading of a step when you begin it, as muster " +
			"shows the last one as what you are doing now, and below it what was done. The headings are these, and no others:",
		"## Exploration",
		"## Plan",
		"## Implementation",
		"## Review round <k>",
		"## Manual verification",
		"## PR",
		"## CI",
		"- " + ResultFile + ": how the work ended. Write it once, as your very last step, and not while you still wait for " +
			"something: muster takes it as the end of your work. Its first line is exactly one of these:",
		"status: pr-open <pr-url> ci=<green|red|pending>",
		"status: stopped <one-line reason>",
		"status: failed <one-line reason>",
		"\"stopped\" means that you are blocked or that the user has to decide, \"failed\" that it did not work. " +
			"The second line lists the issues you filed for problems outside the scope, as",
		"follow-ups: #31,#32",
		"or, when there are none,",
		"follow-ups: -",
		"Then comes your report. When muster later sends the pull request back to you, fix it and write " + ResultFile +
			" again in the same way.",
	}, "\n")
}
