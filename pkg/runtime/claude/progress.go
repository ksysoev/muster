package claude

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// addProgress sets where w is in its work and when it last did something on o, the observation of w, as far as its
// notes and its transcript tell. What cannot be read is left out: it says nothing about the worker.
func (r *Runtime) addProgress(o *core.WorkerObserved, w *core.Worker, agents []agent) {
	if o.State == core.WorkerEnded {
		return
	}

	var sessionID string

	for i := range agents {
		if agents[i].ID == w.ID {
			sessionID = agents[i].SessionID
		}
	}

	// A notes directory that cannot be read is as good as none.
	dir, _ := r.notesDir(w.Issue, w.ID, w.RequestedAt)

	o.Step = stepOf(dir)
	o.ActiveAt = r.activity(sessionID, dir)
}

// stepOf says where the worker with the notes in dir is: the last phase its log.md names, else which of plan.md and
// brief.md exist, else that it explores. It is empty for a worker without notes.
func stepOf(dir string) string {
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

// Steps that more than one phase of the skill or entry of its log names.
const (
	stepExploring    = "exploring"
	stepPlanning     = "planning"
	stepImplementing = "implementing"
	stepReviewing    = "reviewing"
)

// phaseSteps are the steps of phases 2 to 8 of the implement-issue skill.
var phaseSteps = map[string]string{
	"2": stepExploring, "3": stepPlanning, "4": stepImplementing, "5": stepReviewing, "6": "verifying", "7": "PR open",
	"8": "waiting for CI",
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
		step = phaseSteps[m[1]]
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

// activity returns the time of the newest file among the transcript of the session sessionID, those of its subagents
// and the notes in dir, or the zero time when there is none.
func (r *Runtime) activity(sessionID, dir string) time.Time {
	var roots []string

	if sessionID != "" {
		for _, pattern := range []string{sessionID + ".jsonl", sessionID} {
			found, _ := filepath.Glob(filepath.Join(r.configDir, "projects", "*", pattern))
			roots = append(roots, found...)
		}
	}

	if dir != "" {
		roots = append(roots, dir)
	}

	var newest time.Time

	for _, root := range roots {
		_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil //nolint:nilerr // what cannot be read says nothing
			}

			if info, err := d.Info(); err == nil && info.ModTime().After(newest) {
				newest = info.ModTime()
			}

			return nil
		})
	}

	return newest
}
