package workfiles

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Step says where the worker with the notes in dir is: the last phase its log.md names, else which of plan.md and
// brief.md exist, else that it explores. It is empty for a worker without notes.
func Step(dir string) string {
	if dir == "" {
		return ""
	}

	if step := logStep(filepath.Join(dir, "log.md")); step != "" {
		return step
	}

	for _, f := range []struct{ file, step string }{{"plan.md", stepImplementing}, {"brief.md", "planning"}} {
		if _, err := os.Stat(filepath.Join(dir, f.file)); err == nil {
			return f.step
		}
	}

	return stepExploring
}

var (
	logPrefix   = regexp.MustCompile(`^(?:#+|-) +\**`)
	logPhase    = regexp.MustCompile(`^phase ([2-8])`)
	logRound    = regexp.MustCompile(`^(?:review |code review )?round (\d+)`)
	logAnyRound = regexp.MustCompile(`round (\d+)`)
	logCI       = regexp.MustCompile(`^ci(?:[^a-z0-9]|$)`)
	logPR       = regexp.MustCompile(`^(?:pr|pull request)(?:[^a-z0-9]|$)`)
	logManual   = regexp.MustCompile(`^(?:manual|e2e)`)
)

// Steps that more than one entry of the log names. Contract tells the workers how an entry begins; the phases are how
// older workers name them.
const (
	stepExploring    = "exploring"
	stepPlanning     = "planning"
	stepImplementing = "implementing"
	stepReviewing    = "reviewing"
)

// phaseStep returns the step of phase, 2 to 8, of the skill, or "" for another one.
func phaseStep(phase string) string {
	switch phase {
	case "2":
		return stepExploring
	case "3":
		return stepPlanning
	case "4":
		return stepImplementing
	case "5":
		return stepReviewing
	case "6":
		return "verifying"
	case "7":
		return "PR open"
	case "8":
		return "waiting for CI"
	default:
		return ""
	}
}

// logStep returns the phase of the last entry of the log at path that names one, or "" when the log is missing or
// names none. Entries are headings, or top-level bullets when the log has no phase headings: the headings count first.
func logStep(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}

	defer func() { _ = f.Close() }()

	var heading, bullet string

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)

	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "- ") {
			continue
		}

		step := entryStep(strings.ToLower(line))
		switch {
		case step == "":
		case strings.HasPrefix(line, "#"):
			heading = step
		default:
			bullet = step
		}
	}

	if heading != "" {
		return heading
	}

	return bullet
}

// entryStep returns the step that the log entry line, in lower case, names, or "".
func entryStep(line string) string {
	loc := logPrefix.FindStringIndex(line)
	if loc == nil {
		return ""
	}

	l := line[loc[1]:]

	var step string
	if m := logPhase.FindStringSubmatch(l); m != nil {
		step = phaseStep(m[1])
	}

	switch m := logRound.FindStringSubmatch(l); {
	case m != nil:
		step = "reviewing (round " + m[1] + ")"
	case logCI.MatchString(l):
		step = "waiting for CI"
	case logPR.MatchString(l):
		step = "PR open"
	case logManual.MatchString(l):
		step = "verifying"
	case step == "" && strings.HasPrefix(l, "review"):
		step = stepReviewing
	case step == "" && strings.HasPrefix(l, "implement"):
		step = stepImplementing
	case step == "" && strings.HasPrefix(l, "plan"):
		step = stepPlanning
	case step == "" && (strings.HasPrefix(l, "explor") || strings.HasPrefix(l, "requirement")):
		step = stepExploring
	}

	if m := logAnyRound.FindStringSubmatch(l); step == stepReviewing && m != nil {
		step = "reviewing (round " + m[1] + ")"
	}

	return step
}
