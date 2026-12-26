package core

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTextBlockers(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []int
	}{
		{name: "empty body", body: "", want: nil},
		{name: "no blockers", body: "Fixes #3 and relates to #4.", want: nil},
		{name: "blocked by line", body: "Some text.\nBlocked by: #6, #2\nMore about #9.", want: []int{2, 6}},
		{name: "depends on line without colon", body: "depends on #12", want: []int{12}},
		{name: "bold depends on in a list", body: "- **Depends on:** #4 and #5", want: []int{4, 5}},
		{name: "quoted blocked by", body: "> Blocked by #8", want: []int{8}},
		{name: "list and quote markers", body: "* > - Blocked by: #1", want: []int{1}},
		{name: "case ignored", body: "BLOCKED BY: #3", want: []int{3}},
		{name: "phrase must end at a word boundary", body: "Depends only on #12\nBlocked bystanders: #13", want: nil},
		{name: "blocked by not at line start", body: "This is blocked by #3", want: nil},
		{
			name: "dependencies section ends at blank line after content",
			body: "## Dependencies\n\n- #3\n- #4\n\nSee also #5.",
			want: []int{3, 4},
		},
		{
			name: "blocked by section",
			body: "### Blocked by\n#7 first\n#8 second\n",
			want: []int{7, 8},
		},
		{
			name: "depends on section ended by heading",
			body: "# Depends on\n- #3\n## Notes\nmentions #4",
			want: []int{3},
		},
		{
			name: "other heading resets the section",
			body: "## Dependencies\n## Context\n- #3",
			want: nil,
		},
		{
			name: "heading needs a space after the hashes",
			body: "##Dependencies\n- #3",
			want: nil,
		},
		{
			name: "dependency heading must be a whole word",
			body: "## Dependencies2\n- #3",
			want: nil,
		},
		{name: "heading line itself is collected", body: "## Blocked by #4", want: []int{4}},
		{name: "cross-repo and word-prefixed refs are not matched", body: "Blocked by: a/b#3, x#4, #5", want: []int{5}},
		{name: "ref after a slash is not matched", body: "Blocked by: /#3", want: nil},
		{name: "adjacent refs", body: "Blocked by: (#3,#4)", want: []int{3, 4}},
		{name: "ref after a non-Latin letter is not matched", body: "Blocked by: é#3 #4", want: []int{4}},
		{name: "double hash", body: "Blocked by: ##3", want: []int{3}},
		{name: "CRLF body", body: "## Dependencies\r\n\r\n- #3\r\n\r\nLater #4\r\nBlocked by: #5\r\n", want: []int{3, 5}},
		{name: "duplicates removed", body: "Blocked by: #3\nDepends on: #3, #1", want: []int{1, 3}},
		{name: "blocker line then list", body: "Blocked by:\n- #3\n- #4", want: []int{3, 4}},
		{name: "blocker line then loose list", body: "Blocked by:\n\n- #3\n\n- #4\n", want: []int{3, 4}},
		{name: "depends on then numbered list", body: "Depends on:\n1. #3\n2) #4", want: []int{3, 4}},
		{name: "blocker line then task list", body: "Depends on\n- [ ] #4\n- [x] #5", want: []int{4, 5}},
		{name: "blocker line then star and plus items", body: "Blocked by:\n* #3\n+ #4", want: []int{3, 4}},
		{name: "list ends at a paragraph", body: "Blocked by:\n- #3\n\nSee #4\n- #5", want: []int{3}},
		{name: "list ends at a heading", body: "Blocked by:\n- #3\n## Notes\n- #5", want: []int{3}},
		{name: "refs on the blocker line and the list", body: "Blocked by #2:\n- #3", want: []int{2, 3}},
		{name: "list without a blocker line", body: "Notes:\n- #3", want: nil},
		{name: "task-list blocker line is not read", body: "- [ ] Blocked by #3", want: nil},
		{name: "numbered blocker line is not read", body: "1. Depends on #3", want: nil},
		{name: "issue URL is not read", body: "Blocked by https://github.com/o/r/issues/3", want: nil},
		{name: "second item after a blank line of a dependencies list", body: "## Dependencies\n- #3\n\n- #4", want: []int{3}},
		{name: "heading in backticks fence ignored", body: "```\n## Dependencies\n```\n- #3", want: nil},
		{name: "heading in tilde fence does not close a section", body: "## Dependencies\n~~~\n# Title\n~~~\n- #3", want: []int{3}},
		{name: "blocker line in a fence ignored", body: "```\nBlocked by: #3\n```", want: nil},
		{name: "list in a fence ignored", body: "Blocked by:\n```\n- #3\n```\n- #4", want: []int{4}},
		{name: "ref in a fenced dependencies section ignored", body: "## Dependencies\n```\n- #3\n```", want: nil},
		{name: "longer closing fence", body: "```\nBlocked by #3\n````\nBlocked by #4", want: []int{4}},
		{name: "shorter or other fence does not close", body: "````\n```\n~~~~\nBlocked by #3", want: nil},
		{name: "bullet blocker line has no children", body: "- Depends on #3\n- Related: #12\n- Closes #13", want: []int{3}},
		{name: "quoted blocker line has no children", body: "> Blocked by:\n> - #3", want: nil},
		{name: "wrapped list item keeps the list", body: "Blocked by:\n- #3 needs the API\n  before this\n- #4", want: []int{3, 4}},
		{name: "inline code with backticks is not a fence", body: "```Blocked by``` is a label\nBlocked by #3", want: []int{3}},
		{name: "backtick fence with an info string", body: "```go\nBlocked by #3\n```\nBlocked by #4", want: []int{4}},
		{name: "open fence runs to the end", body: "Blocked by: #2\n```\nBlocked by: #3", want: []int{2}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, TextBlockers(tt.body))
		})
	}
}

func TestFollowUpSource(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		repo     string
		blockers []string
		self     int
		want     int
	}{
		{name: "empty body", body: "", repo: "o/r", self: 9, want: 0},
		{name: "follow-up of", body: "Mentions #3. Follow-up of #5.", repo: "o/r", self: 9, want: 5},
		{name: "follow up to issue", body: "See #2.\nfollow up to issue #4", repo: "o/r", self: 9, want: 4},
		{name: "followup from with colon", body: "#2\nFollowup from: #6", repo: "o/r", self: 9, want: 6},
		{name: "found in", body: "#1 here; found in #7", repo: "o/r", self: 9, want: 7},
		{name: "found while working on", body: "#1. Found while working on #8", repo: "o/r", self: 9, want: 8},
		{name: "source marker", body: "#1\nSource: #3", repo: "o/r", self: 9, want: 3},
		{
			name: "marker with URL",
			body: "#1\nFollow-up of github.com/o/r.x/issues/12",
			repo: "o/r.x",
			self: 9,
			want: 12,
		},
		{
			name: "marker URL of another repo falls back to first ref",
			body: "Follow-up of https://github.com/a/b/issues/12, see #4",
			repo: "o/r",
			self: 9,
			want: 4,
		},
		{name: "first ref when no marker", body: "Seen while doing #3, also #4", repo: "o/r", self: 9, want: 3},
		{
			name: "first URL when no marker",
			body: "Seen in https://github.com/o/r/issues/11 then #4",
			repo: "o/r",
			self: 9,
			want: 11,
		},
		{
			name:     "blockers skipped",
			body:     "Blocked by: #3\nCame from #4",
			repo:     "o/r",
			blockers: []string{"#3"},
			self:     9,
			want:     4,
		},
		{name: "marker names a blocker anyway", body: "Follow-up of #3", repo: "o/r", blockers: []string{"#3"}, self: 9, want: 3},
		{name: "self reference excluded", body: "This is #9, follow-up of #9; from #2", repo: "o/r", self: 9, want: 2},
		{name: "only self", body: "#9", repo: "o/r", self: 9, want: 0},
		{name: "source marker must start a word", body: "See #2, resource #3", repo: "o/r", self: 9, want: 2},
		{
			name: "marker URL ignores case",
			body: "#1\nFollow-up of GitHub.com/O/R/Issues/12",
			repo: "o/r",
			self: 9,
			want: 12,
		},
		{
			name: "first URL ignores case",
			body: "Seen in https://github.com/KSysoev/Muster/issues/11 then #4",
			repo: "ksysoev/muster",
			self: 9,
			want: 11,
		},
		{
			name: "closed text blocker is not the source",
			body: "Blocked by: #3\nCame from #4",
			repo: "o/r",
			self: 9,
			want: 4,
		},
		{
			name: "text blocker in a list is not the source",
			body: "Depends on:\n- #3\n\nCame from #4",
			repo: "o/r",
			self: 9,
			want: 4,
		},
		{name: "only a text blocker gives no source", body: "Blocked by: #3", repo: "o/r", self: 9, want: 0},
		{name: "marker wins over a text blocker", body: "Blocked by: #3\nFollow-up of #3", repo: "o/r", self: 9, want: 3},
		{name: "prefixed refs not matched", body: "a/b#3 x#4 #5", repo: "o/r", self: 9, want: 5},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, FollowUpSource(tt.body, tt.repo, tt.self, tt.blockers))
		})
	}
}

// Only a marker names a source. An issue that the body merely refers to is a guess of FollowUpSource.
func TestNamedSource(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{name: "comment of a worker", body: "Found it.\n\n<!-- follow-up-of: #5 -->", want: 5},
		{name: "found while working on", body: "#1. Found while working on #8", want: 8},
		{name: "URL", body: "Source: github.com/O/R/issues/7", want: 7},
		{name: "URL with its scheme", body: "See #2. Follow-up from https://github.com/o/r/issues/7", want: 7},
		{name: "URL of another repository", body: "Follow-up of https://github.com/a/b/issues/12, see #4"},
		{name: "itself, then another", body: "Follow-up of #9, follow-up of #3", want: 3},
		{name: "comment after other markers", body: "Found in #12 as well.\n\nFollow-up from #5\n\n<!-- follow-up-of: #5 -->", want: 5},
		{name: "comment that quotes another", body: "Write `<!-- follow-up-of: #12 -->`.\n\n<!-- follow-up-of: #5 -->", want: 5},
		{name: "only a reference", body: "Seen while doing #3"},
		{name: "empty"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NamedSource(tt.body, "o/r", 9))
		})
	}
}
