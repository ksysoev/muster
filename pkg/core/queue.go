package core

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Status is the status of an issue in the queue, derived from its facts.
type Status string

// Statuses, in order of precedence: an issue gets the first one that applies.
const (
	// StatusSkipped is an issue whose label means it is not work, such as duplicate or wontfix.
	StatusSkipped Status = "skipped"
	// StatusHasPR is an issue that an open pull request already closes.
	StatusHasPR Status = "has-pr"
	// StatusAssigned is an issue assigned to someone other than the viewer.
	StatusAssigned Status = "assigned"
	// StatusTracking is an issue whose sub-issues are the work: it has open sub-issues or is a tracking, epic or
	// roadmap issue.
	StatusTracking Status = "tracking"
	// StatusNeedsTriage is an issue waiting for triage by a person. It is never started.
	StatusNeedsTriage Status = "needs-triage"
	// StatusNeedsReview is an issue waiting for review by a person. It is never started.
	StatusNeedsReview Status = "needs-review"
	// StatusBlocked is an issue waiting on open issues.
	StatusBlocked Status = "blocked"
	// StatusReady is an issue that can be started now.
	StatusReady Status = "ready"
)

// Statuses returns every status in order of precedence.
func Statuses() []Status {
	return []Status{
		StatusSkipped, StatusHasPR, StatusAssigned, StatusTracking, StatusNeedsTriage, StatusNeedsReview,
		StatusBlocked, StatusReady,
	}
}

// Rules are the labels and words that decide an issue's status. Labels are compared ignoring case.
type Rules struct {
	// TriageLabel marks an issue that waits for triage.
	TriageLabel string
	// ReviewLabel marks an issue that waits for review by a person.
	ReviewLabel string
	// FollowUpLabel marks an issue that follows up on another one, whose body names its source issue.
	FollowUpLabel string
	// SkipLabels are patterns of labels that mean an issue is not work. A '.' matches any one character, so
	// "won.t fix" matches both "won't fix" and "won’t fix"; nothing else is special.
	SkipLabels []string
	// TrackingLabels mark a tracking issue.
	TrackingLabels []string
	// TrackingTitleWords mark a tracking issue when one of them is a whole word of its title.
	TrackingTitleWords []string
}

// DefaultRules returns the rules of the work-backlog skill.
func DefaultRules() Rules {
	return Rules{
		SkipLabels:         []string{"duplicate", "invalid", "wontfix", "won.t fix", "question", "discussion"},
		TrackingLabels:     []string{"tracking", "epic", "roadmap", "meta"},
		TrackingTitleWords: []string{"tracking", "epic", "roadmap"},
		TriageLabel:        "needs-triage",
		ReviewLabel:        "needs-review",
		FollowUpLabel:      "follow-up",
	}
}

// QueueItem is one issue of the queue with its derived status.
type QueueItem struct {
	Title     string   `json:"title"`
	Status    Status   `json:"status"`
	Detail    string   `json:"detail"`
	Milestone string   `json:"milestone,omitempty"`
	Blockers  []string `json:"blockers,omitempty"`
	Labels    []string `json:"labels,omitempty"`
	Number    int      `json:"number"`
	Source    int      `json:"source,omitempty"`
	// SourceNamed is true when a marker in the body names Source, and false when Source is only guessed from the first
	// issue that the body refers to. Only a source that is named holds a follow-up back.
	SourceNamed bool `json:"source_named,omitempty"`
}

// BuildQueue derives the status of every issue in the scope of b and returns them in the order muster works them:
// issues of a milestone with a due date first, earliest due date first, then issues of a milestone without one,
// then issues without a milestone; issues that tie are ordered by number.
//
// It is pure: the result depends only on b and rules, never on the order in which the issues were observed.
func BuildQueue(b *Backlog, rules *Rules) []QueueItem {
	m := newMatcher(rules)
	items := make([]QueueItem, 0, len(b.Scope))
	keys := make(map[int]sortKey, len(b.Scope))

	for _, n := range b.Scope {
		t, ok := b.Tasks[n]
		if !ok {
			continue
		}

		items = append(items, buildItem(b, &t, rules, m))
		keys[n] = newSortKey(&t)
	}

	slices.SortStableFunc(items, func(x, y QueueItem) int {
		return keys[x.Number].compare(keys[y.Number])
	})

	return slices.CompactFunc(items, func(x, y QueueItem) bool { return x.Number == y.Number })
}

// buildItem derives the queue item of task t.
func buildItem(b *Backlog, t *TaskObserved, rules *Rules, m *matcher) QueueItem {
	item := QueueItem{
		Number:   t.Number,
		Title:    t.Title,
		Blockers: blockers(b, t),
		Labels:   slices.Clone(t.Labels),
	}

	if t.Milestone != nil {
		item.Milestone = t.Milestone.Title
	}

	if hasLabel(t.Labels, rules.FollowUpLabel) {
		item.Source = FollowUpSource(t.Body, b.Repo, t.Number, item.Blockers)
		item.SourceNamed = NamedSource(t.Body, b.Repo, t.Number) != 0
	}

	item.Status, item.Detail = status(b, t, rules, m, &item)

	return item
}

// status returns the status of task t and its detail, given its item with blockers and source already set.
func status(b *Backlog, t *TaskObserved, rules *Rules, m *matcher, item *QueueItem) (s Status, detail string) {
	if label, ok := m.skipLabel(t.Labels); ok {
		return StatusSkipped, label
	}

	if prs := openPRs(t.ClosingPRs, b.Repo); len(prs) > 0 {
		return StatusHasPR, strings.Join(prs, ",")
	}

	if assignedToOther(t.Assignees, b.Viewer) {
		return StatusAssigned, strings.Join(t.Assignees, ",")
	}

	if t.OpenSubIssues > 0 {
		return StatusTracking, strconv.Itoa(t.OpenSubIssues) + " open sub-issues"
	}

	if m.tracking(t) {
		return StatusTracking, "tracking/epic issue"
	}

	if hasLabel(t.Labels, rules.TriageLabel) {
		return StatusNeedsTriage, route(item)
	}

	if hasLabel(t.Labels, rules.ReviewLabel) {
		return StatusNeedsReview, route(item)
	}

	if len(item.Blockers) > 0 {
		return StatusBlocked, strings.Join(item.Blockers, ",")
	}

	return StatusReady, "-"
}

// route is the detail of an issue waiting for a person: its source and its blockers, or "-".
func route(item *QueueItem) string {
	var parts []string

	if item.Source != 0 {
		parts = append(parts, "follow-up of #"+strconv.Itoa(item.Source))
	}

	if len(item.Blockers) > 0 {
		parts = append(parts, "blocked by "+strings.Join(item.Blockers, ","))
	}

	if len(parts) == 0 {
		return "-"
	}

	return strings.Join(parts, "; ")
}

// blockers returns the open issues blocking t: its open native dependencies and the issues its body names as
// blockers that are open issues of the repository, other than itself. One that was closed as a duplicate is replaced by
// its original. Issues of the same repository come first as "#n" in ascending order, then issues of other repositories
// as "owner/repo#n" in string order.
func blockers(b *Backlog, t *TaskObserved) []string {
	var (
		local []int
		other []string
	)

	for _, ref := range b.blockerRefs(t) {
		chain := b.duplicateChain(ref)
		last := chain[len(chain)-1]

		switch {
		case !last.Open:
		case len(chain) > 1 && last.is(b.Repo, t.Number):
			// The duplicate leads back to t, which never waits for itself.
		case strings.EqualFold(last.Repo, b.Repo):
			local = append(local, last.Number)
		default:
			other = append(other, last.Repo+"#"+strconv.Itoa(last.Number))
		}
	}

	slices.Sort(local)
	slices.Sort(other)

	out := make([]string, 0, len(local)+len(other))

	for _, n := range slices.Compact(local) {
		out = append(out, "#"+strconv.Itoa(n))
	}

	out = append(out, slices.Compact(other)...)

	if len(out) == 0 {
		return nil
	}

	return out
}

// blockerRefs returns the issues that t names as its blockers, open or not: its native dependencies and those in its body
// other than t itself. One of which it was not read what it was closed as counts as open.
func (b *Backlog) blockerRefs(t *TaskObserved) []IssueRef {
	refs := slices.Clone(t.BlockedBy)

	for _, n := range TextBlockers(t.Body) {
		if n != t.Number {
			open := slices.Contains(b.OpenIssues, n) || slices.Contains(b.Unread, n)
			refs = append(refs, IssueRef{Repo: b.Repo, Number: n, Open: open})
		}
	}

	return refs
}

// duplicateChain returns ref and, as long as the last one was closed as a duplicate, the original of that. What ref stands
// for as a blocker is the last issue. Duplicates that lead in a circle end the chain at one of them, which is closed.
func (b *Backlog) duplicateChain(ref IssueRef) []IssueRef {
	chain := []IssueRef{ref}

	// Each duplicate is needed at most once, so a longer chain is a circle.
	for !ref.Open && len(chain) <= len(b.Duplicates) {
		i := slices.IndexFunc(b.Duplicates, func(d ClosedDuplicate) bool { return ref.is(d.Repo, d.Number) })
		if i < 0 {
			break
		}

		ref = b.Duplicates[i].Original
		chain = append(chain, ref)
	}

	return chain
}

// is reports whether r is the issue of repo numbered number.
func (r IssueRef) is(repo string, number int) bool {
	return r.Number == number && strings.EqualFold(r.Repo, repo)
}

// openPRs returns the open pull requests of prs: "#n" in repo, "owner/repo#n" in another repository.
func openPRs(prs []PullRef, repo string) []string {
	var out []string

	for _, pr := range prs {
		switch {
		case !pr.Open:
		case pr.Repo == "" || strings.EqualFold(pr.Repo, repo):
			out = append(out, "#"+strconv.Itoa(pr.Number))
		default:
			out = append(out, pr.Repo+"#"+strconv.Itoa(pr.Number))
		}
	}

	return out
}

// assignedToOther reports whether an issue with assignees is someone else's than viewer's, the user muster acts as.
func assignedToOther(assignees []string, viewer string) bool {
	return len(assignees) > 0 && !containsFold(assignees, viewer)
}

// hasLabel reports whether labels hold label, ignoring case. An empty label is never held.
func hasLabel(labels []string, label string) bool {
	return label != "" && containsFold(labels, label)
}

// containsFold reports whether list holds s, ignoring case.
func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

// matcher holds the regular expressions compiled from Rules.
type matcher struct {
	skip          *regexp.Regexp
	trackingLabel *regexp.Regexp
	trackingTitle *regexp.Regexp
}

// newMatcher compiles rules. A list that is empty matches nothing.
func newMatcher(rules *Rules) *matcher {
	return &matcher{
		skip:          wholeMatch(rules.SkipLabels, true),
		trackingLabel: wholeMatch(rules.TrackingLabels, false),
		trackingTitle: wordMatch(rules.TrackingTitleWords),
	}
}

// skipLabel returns the first of labels that means the issue is not work.
func (m *matcher) skipLabel(labels []string) (string, bool) {
	if m.skip == nil {
		return "", false
	}

	for _, l := range labels {
		if m.skip.MatchString(l) {
			return l, true
		}
	}

	return "", false
}

// tracking reports whether t is a tracking issue by its labels or its title.
func (m *matcher) tracking(t *TaskObserved) bool {
	if m.trackingLabel != nil && slices.ContainsFunc(t.Labels, m.trackingLabel.MatchString) {
		return true
	}

	return m.trackingTitle != nil && m.trackingTitle.MatchString(t.Title)
}

// wholeMatch compiles a case-insensitive expression matching a whole string equal to one of words, or nil when
// words is empty. With dotAny, a '.' in a word matches any one character; otherwise words are literal.
func wholeMatch(words []string, dotAny bool) *regexp.Regexp {
	if len(words) == 0 {
		return nil
	}

	alts := make([]string, 0, len(words))

	for _, w := range words {
		q := regexp.QuoteMeta(w)
		if dotAny {
			q = strings.ReplaceAll(q, `\.`, ".")
		}

		alts = append(alts, q)
	}

	return regexp.MustCompile(`(?i)^(?:` + strings.Join(alts, "|") + `)$`)
}

// wordMatch compiles a case-insensitive expression matching one of words as a whole word, or nil when words is empty.
func wordMatch(words []string) *regexp.Regexp {
	if len(words) == 0 {
		return nil
	}

	alts := make([]string, 0, len(words))

	for _, w := range words {
		alts = append(alts, regexp.QuoteMeta(w))
	}

	return regexp.MustCompile(`(?i)\b(?:` + strings.Join(alts, "|") + `)\b`)
}

// sortKey orders the issues of the queue.
type sortKey struct {
	due    time.Time
	group  int
	number int
}

// Sort groups: a milestone with a due date, a milestone without one, no milestone.
const (
	groupDue = iota
	groupMilestone
	groupNone
)

// newSortKey returns the sort key of t.
func newSortKey(t *TaskObserved) sortKey {
	k := sortKey{group: groupNone, number: t.Number}

	switch {
	case t.Milestone == nil:
	case t.Milestone.DueOn == nil:
		k.group = groupMilestone
	default:
		k.group = groupDue
		k.due = *t.Milestone.DueOn
	}

	return k
}

// compare orders k before o by group, then due date, then number.
func (k sortKey) compare(o sortKey) int {
	return cmp.Or(cmp.Compare(k.group, o.group), k.due.Compare(o.due), cmp.Compare(k.number, o.number))
}
