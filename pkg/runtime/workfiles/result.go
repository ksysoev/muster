// Package workfiles reads and keeps the files a worker leaves behind, whatever program runs it: the notes of the
// implement-issue skill, with the result a worker writes as its last step and the log that says where it is. The
// runtimes share it, so that a result is read, and notes are kept, the same way for every agent.
package workfiles

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/ksysoev/muster/pkg/core"
)

// ResultFile is the file in a worker's notes that says how it ended. A worker writes it as its very last step.
const ResultFile = "result.md"

// SkillNotes is the directory of the implement-issue skill's notes, with one directory per issue in it.
const SkillNotes = "implement-issue"

// maxQuotedLine is the most characters of an unreadable result that are quoted.
const maxQuotedLine = 200

// The first line of a result, as the implement-issue skill describes it. A model writes it, so what is not needed to
// understand it may differ.
var (
	prOpenPattern = regexp.MustCompile(`^[*_#\s]*status:\s*pr-open\b.*?(https?://[^\s<>()\[\],*]+)(.*)$`)
	ciPattern     = regexp.MustCompile(`(?:^|\W)ci=(\w+)`)
	endedPattern  = regexp.MustCompile(`^[*_#\s]*status:\s*(stopped|failed)\b[\s:,.–—-]*(.*)$`)
)

// ParseResult reads the result of a worker from the first line of data, the content of its ResultFile. It returns
// false when data is blank: the file was made but not written yet. A line it cannot read counts as failed and is quoted
// in the reason, because the worker is done either way. Issue and ID are left for the caller.
func ParseResult(data string) (core.WorkerFinished, bool) {
	data = strings.TrimSpace(data)
	if data == "" {
		return core.WorkerFinished{}, false
	}

	line, _, _ := strings.Cut(data, "\n")
	line = strings.TrimSpace(line)

	if m := prOpenPattern.FindStringSubmatch(line); len(m) > 0 && isWebURL(m[1]) {
		ci := ""
		if c := ciPattern.FindStringSubmatch(m[2]); c != nil {
			ci = c[1]
		}

		return core.WorkerFinished{Status: core.ResultPROpen, PRURL: m[1], CI: ci}, true
	}

	if m := endedPattern.FindStringSubmatch(line); m != nil {
		return core.WorkerFinished{Status: core.ResultStatus(m[1]), Reason: cmp.Or(m[2], "no reason given")}, true
	}

	if runes := []rune(line); len(runes) > maxQuotedLine {
		line = string(runes[:maxQuotedLine]) + "..."
	}

	return core.WorkerFinished{
		Status: core.ResultFailed, Reason: fmt.Sprintf("cannot read the first line of %s: %q", ResultFile, line),
	}, true
}

// isWebURL reports whether s is an http or https URL.
func isWebURL(s string) bool {
	u, err := url.Parse(s)

	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
