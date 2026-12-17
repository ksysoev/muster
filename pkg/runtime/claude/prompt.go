package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/ksysoev/muster/pkg/core"
)

const (
	// maxAsk is the most characters of what a worker asks that are kept.
	maxAsk = 2000
	// maxWhy is the most characters of the reason from the notes that are kept.
	maxWhy = 200
)

// prompt returns what the prompt that session id shows is about, or "" when that is not known. last is the last message
// of the session.
//
// The job's state names it, also when a subagent asks. While it says nothing yet, only a shell command is described, as
// the words for that are the same: other words, a moment before the right ones, would look like another prompt. Every
// pending tool call is described when there is no job state to wait for.
func (r *Runtime) prompt(id string, last *message) string {
	needs, readable := r.needs(id)
	if needs != "" || (readable && last.Tool.Name != "Bash") {
		return needs
	}

	return last.Tool.describe()
}

// needs returns what the job state of session id says the session needs, or "" when it says nothing, and whether the job
// state could be read. The file is internal to Claude Code, so one that is missing or different is not an error.
func (r *Runtime) needs(id string) (needs string, readable bool) {
	data, err := os.ReadFile(filepath.Join(r.jobDir(id), "state.json"))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Debug("Job state not read", slog.String("session", id), slog.Any("error", err))
		}

		return "", false
	}

	var state struct {
		Needs string `json:"needs"`
	}

	if err := json.Unmarshal(data, &state); err != nil {
		slog.Debug("Job state not read", slog.String("session", id), slog.Any("error", err))

		return "", false
	}

	return strings.TrimSpace(state.Needs), true
}

// describe says what the tool call asks, or returns "" when there is none or when it runs a subagent: then the subagent
// asks, and what is not known.
func (c *toolCall) describe() string {
	switch c.Name {
	case "", "Task", "Agent":
		return ""
	}

	var input struct {
		Command   string `json:"command"`
		Questions []struct {
			Question string `json:"question"`
		} `json:"questions"`
	}

	// Another kind of input leaves the fields empty.
	_ = json.Unmarshal(c.Input, &input)

	if c.Name == "AskUserQuestion" && len(input.Questions) > 0 {
		questions := make([]string, 0, len(input.Questions))
		for _, q := range input.Questions {
			questions = append(questions, q.Question)
		}

		return strings.Join(questions, "\n")
	}

	text := input.Command
	if text == "" {
		var compact bytes.Buffer
		if json.Compact(&compact, c.Input) == nil {
			text = compact.String()
		}
	}

	return strings.TrimSuffix("approve "+c.Name+": "+text, ": ")
}

// why says what the worker is doing, from the end of its log or else of its plan. It returns "" when the notes say
// nothing or cannot be read.
func (r *Runtime) why(w *core.Worker) string {
	dir, err := r.notesDir(w.Issue, w.ID, w.RequestedAt)
	if err != nil {
		slog.Debug("Notes not read", slog.Int("issue", w.Issue), slog.Any("error", err))
	}

	if err != nil || dir == "" {
		return ""
	}

	for _, name := range []string{"log.md", "plan.md"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}

		lines := strings.Split(string(data), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if line := strings.Trim(lines[i], "#-*_ \t\r"); line != "" {
				return shorten(line, maxWhy)
			}
		}
	}

	return ""
}

// shorten returns s, cut to limit characters when it is longer.
func shorten(s string, limit int) string {
	if runes := []rune(s); len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}

	return s
}
