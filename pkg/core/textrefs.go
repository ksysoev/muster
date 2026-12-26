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
		out  []int
		scan blockerScanner
	)

	for line := range strings.SplitSeq(strings.ReplaceAll(body, "\r", ""), "\n") {
		if scan.namesBlockers(line) {
			out = append(out, issueRefs(line)...)
		}
	}

	slices.Sort(out)

	return slices.Compact(out)
}

// issueRefs returns the numbers of the "#n" references in line.
func issueRefs(line string) []int {
	var out []int

	for _, m := range issueRefRe.FindAllStringSubmatch(line, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil {
			out = append(out, n)
		}
	}

	return out
}

// blockerScanner tells which lines of a body name blockers, by the rules of TextBlockers. It is given the lines in
// order. The zero value is ready to use.
type blockerScanner struct {
	// fence is what opened the fenced code block the last line is in, empty outside of one.
	fence string
	// section is true in a section that lists blockers, and seen once it had a line that is not blank.
	section bool
	seen    bool
	// list is true in the list that follows a blocker line.
	list bool
}

// namesBlockers takes the next line and reports whether the references in it are blockers.
func (b *blockerScanner) namesBlockers(line string) bool {
	if b.fenced(line) {
		return false
	}

	isBlockerLine := blockerLineRe.MatchString(line)

	b.trackSection(line)
	b.trackList(line, isBlockerLine)

	return b.section || b.list || isBlockerLine
}

// fenced reports whether line belongs to a fenced code block, the lines that open and close it included.
func (b *blockerScanner) fenced(line string) bool {
	if b.fence != "" {
		if closesFence(line, b.fence) {
			b.fence = ""
		}

		return true
	}

	if m := fenceRe.FindStringSubmatch(line); len(m) > 1 && (m[1][0] != '`' || !backtickInInfo(line, m[1])) {
		b.fence = m[1]

		return true
	}

	return false
}

// trackSection records whether line is in a section that lists blockers.
func (b *blockerScanner) trackSection(line string) {
	switch {
	case headingRe.MatchString(line):
		b.section = blockerHeadingRe.MatchString(line)
		b.seen = false
	case b.section && blankLineRe.MatchString(line):
		if b.seen {
			b.section = false
		}
	case b.section:
		b.seen = true
	}
}

// trackList records whether line is in the list of a blocker line, where isBlockerLine tells whether it is one.
func (b *blockerScanner) trackList(line string, isBlockerLine bool) {
	switch {
	case isBlockerLine:
		// A blocker line that is itself a list item or a quote has siblings, not children: its neighbours are
		// not its list.
		b.list = !listItemRe.MatchString(line) && !strings.HasPrefix(strings.TrimLeft(line, " "), ">")
	case blankLineRe.MatchString(line):
	case listItemRe.MatchString(line):
	case line[0] == ' ' || line[0] == '\t':
		// An indented line continues the current item.
	default:
		b.list = false
	}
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
// or a github.com/<repo>/issues/n URL), see NamedSource, else the first issue the body refers to ("#n" or such a URL)
// that is not one of its blockers (those of "blockers" and every one TextBlockers finds in the body, open or not). The
// issue itself is never its own source.
func FollowUpSource(body, repo string, self int, blockers []string) int {
	if n := NamedSource(body, repo, self); n != 0 {
		return n
	}

	anyRe := regexp.MustCompile(`(?:^|` + notWordOrSlash + `)#(\d+)|` + issueURL(repo))
	textBlockers := TextBlockers(body)

	for _, m := range anyRe.FindAllStringSubmatch(body, -1) {
		n := firstNumber(m[1:])
		if n > 0 && n != self && !slices.Contains(blockers, "#"+strconv.Itoa(n)) && !slices.Contains(textBlockers, n) {
			return n
		}
	}

	return 0
}

// NamedSource returns the issue that a marker in the body of a follow-up issue names as its source, or 0 when there is no
// such marker. See FollowUpSource for the markers, repo and self. An issue that the body only refers to is not named.
// The comment "<!-- follow-up-of: #n -->", which muster's own skill writes at the end of the body, comes before any other
// marker, and the last one counts: the text above it may tell where else the problem was found, or quote such a comment.
func NamedSource(body, repo string, self int) int {
	commentRe := regexp.MustCompile(`(?i)<!--\s*follow-up-of:\s*#(\d+)\s*-->`)
	// The marker must start a word, so "resource #3" names no source.
	markerRe := regexp.MustCompile(
		`(?i)\b(?:follow[- ]?up[- ](?:of|to|from|for)|found (?:in|while working on)|source):?\s+(?:issue\s+)?` +
			`(?:#(\d+)|(?:https?://)?` + issueURL(repo) + `)`)

	comments := commentRe.FindAllStringSubmatch(body, -1)
	slices.Reverse(comments)

	markers := slices.Concat(comments, markerRe.FindAllStringSubmatch(body, -1))
	for _, m := range markers {
		if n := firstNumber(m[1:]); n > 0 && n != self {
			return n
		}
	}

	return 0
}

// issueURL returns the expression that matches the URL of an issue of repo, whose group is the number. Case is ignored,
// as GitHub does in owner and repository names.
func issueURL(repo string) string {
	return `(?i:github\.com/` + regexp.QuoteMeta(repo) + `/issues/)(\d+)`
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
