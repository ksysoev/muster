package core

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// notWordOrSlash matches one character that is neither a word character (a letter, mark, digit or connector such as
// '_', in any script) nor '/'. RE2 has no look-behind, so "#n not preceded by a word character or '/'" is matched as
// "start of text or one such character, then #n", and the number is taken from its group. The character before a
// match can never belong to the previous match, which ends in a digit, so no reference is lost.
const notWordOrSlash = `[^\p{L}\p{M}\p{N}\p{Pc}/]`

var (
	// headingRe matches a Markdown heading line.
	headingRe = regexp.MustCompile(`^#{1,6} `)
	// blockerHeadingRe matches a heading that opens a section listing blockers.
	blockerHeadingRe = regexp.MustCompile(`(?i)^#{1,6} +(dependencies|blocked by|depends on)\b`)
	// blankLineRe matches a line holding only white space.
	blankLineRe = regexp.MustCompile(`^[\s\p{Z}]*$`)
	// blockerLineRe matches a "Blocked by:" or "Depends on:" line, also in a list, a quote or bold. The phrase must
	// end at a word boundary, so "Depends only on" is not a blocker line.
	blockerLineRe = regexp.MustCompile(`(?i)^[-*> ]*(\*\*)?(blocked by|depends on)\b(\*\*)?:?`)
	// listItemRe matches a line that starts a list item: a '-', '*' or '+' bullet (also of a task list) or a number
	// followed by '.' or ')', then white space.
	listItemRe = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s`)
	// fenceRe matches a line that opens or closes a fenced code block: up to three spaces, then three or more
	// backticks or tildes. Group 1 is the fence.
	fenceRe = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	// issueRefRe matches a reference "#n" that does not follow a word character or '/', so "a/b#3" and "x#4" are not
	// references. Group 1 is the number.
	issueRefRe = regexp.MustCompile(`(?:^|` + notWordOrSlash + `)#(\d+)`)
)

// TextBlockers returns the numbers of the issues body names as its blockers, unique and in ascending order.
//
// A blocker is a "#n" reference on a line starting with "Blocked by" or "Depends on" (optionally after list, quote or
// bold markers, optionally followed by ':'), on the list items that follow such a line, or on any line of a section
// headed "Dependencies", "Blocked by" or "Depends on". The list after a blocker line runs until the first non-blank
// line that is not a list item, so blank lines between items do not end it. A section ends at the next heading or at
// the first blank line after a line that is not blank. Lines inside a fenced code block are ignored completely; a
// fence left open runs to the end of the body. Case is ignored. Whether the issues are open is not checked here.
//
// This is stricter than the work-backlog skill's backlog.sh, which reads neither the list nor the fences.
func TextBlockers(body string) []int {
	var (
		out     []int
		section bool
		seen    bool
		list    bool
		fence   string
	)

	for line := range strings.SplitSeq(strings.ReplaceAll(body, "\r", ""), "\n") {
		if fence != "" {
			if closesFence(line, fence) {
				fence = ""
			}

			continue
		}

		if m := fenceRe.FindStringSubmatch(line); len(m) > 1 && (m[1][0] != '`' || !backtickInInfo(line, m[1])) {
			fence = m[1]

			continue
		}

		switch {
		case headingRe.MatchString(line):
			section = blockerHeadingRe.MatchString(line)
			seen = false
		case section && blankLineRe.MatchString(line):
			if seen {
				section = false
			}
		case section:
			seen = true
		}

		isBlockerLine := blockerLineRe.MatchString(line)

		switch {
		case isBlockerLine:
			// A blocker line that is itself a list item or a quote has siblings, not children: its neighbours are
			// not its list.
			list = !listItemRe.MatchString(line) && !strings.HasPrefix(strings.TrimLeft(line, " "), ">")
		case blankLineRe.MatchString(line):
		case listItemRe.MatchString(line):
		case line[0] == ' ' || line[0] == '\t':
			// An indented line continues the current item.
		default:
			list = false
		}

		if section || list || isBlockerLine {
			for _, m := range issueRefRe.FindAllStringSubmatch(line, -1) {
				if n, err := strconv.Atoi(m[1]); err == nil {
					out = append(out, n)
				}
			}
		}
	}

	slices.Sort(out)

	return slices.Compact(out)
}

// backtickInInfo reports whether the text after the opening backtick fence holds a backtick, which makes the line
// inline code and not a fence.
func backtickInInfo(line, fence string) bool {
	return strings.Contains(line[strings.Index(line, fence)+len(fence):], "`")
}

// closesFence reports whether line closes a fenced code block opened by fence: up to three spaces, then at least as
// many of the same character as the opening fence, then only white space.
func closesFence(line, fence string) bool {
	m := fenceRe.FindStringSubmatch(line)
	if len(m) < 2 || m[1][0] != fence[0] || len(m[1]) < len(fence) {
		return false
	}

	return blankLineRe.MatchString(line[strings.Index(line, m[1])+len(m[1]):])
}

// FollowUpSource returns the issue a follow-up issue came from, as its body names it, or 0 when it names none.
//
// repo is the repository as "owner/repo", self the follow-up's own number and blockers its blockers as listed by
// BuildQueue ("#n" for the same repository). The source is, in this order of preference, an issue named by a marker
// such as "follow-up of #n", "follow-up to", "found in", "found while working on" or "source:" (case ignored, "#n"
// or a github.com/<repo>/issues/n URL), else the first issue the body refers to ("#n" or such a URL) that is not one
// of its blockers (those of "blockers" and every one TextBlockers finds in the body, open or not). The issue itself is never its own source.
func FollowUpSource(body, repo string, self int, blockers []string) int {
	// The URL is matched ignoring case, as GitHub treats owner and repository names.
	url := `(?i:github\.com/` + regexp.QuoteMeta(repo) + `/issues/)(\d+)`
	// The marker must start a word, so "resource #3" names no source.
	markerRe := regexp.MustCompile(
		`(?i)\b(?:follow[- ]?up[- ](?:of|to|from|for)|found (?:in|while working on)|source):?\s+(?:issue\s+)?` +
			`(?:#(\d+)|` + url + `)`)
	anyRe := regexp.MustCompile(`(?:^|` + notWordOrSlash + `)#(\d+)|` + url)

	var candidates []int

	textBlockers := TextBlockers(body)

	for _, m := range markerRe.FindAllStringSubmatch(body, -1) {
		candidates = append(candidates, firstNumber(m[1:]))
	}

	for _, m := range anyRe.FindAllStringSubmatch(body, -1) {
		n := firstNumber(m[1:])
		if !slices.Contains(blockers, "#"+strconv.Itoa(n)) && !slices.Contains(textBlockers, n) {
			candidates = append(candidates, n)
		}
	}

	for _, n := range candidates {
		if n > 0 && n != self {
			return n
		}
	}

	return 0
}

// firstNumber returns the first non-empty group of a match as a number, or 0 when there is none.
func firstNumber(groups []string) int {
	for _, g := range groups {
		if g == "" {
			continue
		}

		n, err := strconv.Atoi(g)
		if err != nil {
			return 0
		}

		return n
	}

	return 0
}
