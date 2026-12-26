package github

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/ksysoev/muster/pkg/core"
)

// blockerFields are what is read of an issue that may block another one, and of its original when it is a duplicate.
const blockerFields = `number state stateReason repository { nameWithOwner }
          duplicateOf { number state stateReason repository { nameWithOwner } }`

// reasonDuplicate is the GraphQL state reason of an issue that was closed as a duplicate.
const reasonDuplicate = "DUPLICATE"

// maxBlockers is how many issues one query for blockers reads at most.
const maxBlockers = 100

// maxNamedBlockers is how many closed blockers that one body names are read at most, as many as native ones. Anyone may write
// a body that names thousands, which would hold up every read and use up the rate limit.
const maxNamedBlockers = 50

// blockerNode is an issue as blockerFields returns it.
type blockerNode struct {
	// DuplicateOf is the original, nil when GitHub knows none. A reopened issue may still have one.
	DuplicateOf *blockerNode `json:"duplicateOf"`
	Repository  struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	State       string `json:"state"`
	StateReason string `json:"stateReason"`
	Number      int    `json:"number"`
}

// issueID names an issue.
type issueID struct {
	repo   string
	number int
}

// id returns the name of the issue.
func (n *blockerNode) id() issueID {
	return issueID{repo: n.Repository.NameWithOwner, number: n.Number}
}

// ref maps the issue to the facts core records.
func (n *blockerNode) ref() core.IssueRef {
	return core.IssueRef{Repo: n.Repository.NameWithOwner, Number: n.Number, Open: n.State == stateOpen}
}

// duplicate reports whether the issue is closed as a duplicate.
func (n *blockerNode) duplicate() bool {
	return n.State != stateOpen && n.StateReason == reasonDuplicate
}

// readDuplicates sets in backlog the closed duplicates among the blockers of issues, those that a body names included, and
// among the originals of these, sorted. backlog has the open issues, in order, and the repository's name. Of the closed
// blockers that a body names only the first ones are read. The next one is set as unread, which keeps the issue blocked.
//
// The native blockers and their originals are known from issues. Only closed blockers that a body names and originals
// that are closed duplicates themselves are read, all that are known at a time with one query for each 100 of them.
func (r *repoQuery) readDuplicates(ctx context.Context, issues []issueNode, backlog *core.BacklogObserved) error {
	// A nil node is an issue that is not there.
	known := make(map[issueID]*blockerNode)

	var ask, left []issueID

	for i := range issues {
		for j := range issues[i].BlockedBy.Nodes {
			node := &issues[i].BlockedBy.Nodes[j]
			known[node.id()] = node
		}

		named := closedNamed(issues[i].Body, backlog)
		first := min(len(named), maxNamedBlockers)
		ask = append(ask, named[:first]...)
		left = append(left, named[first:min(len(named), first+1)]...)
	}

	for ask = unknown(known, ask); len(ask) > 0; ask = unknown(known, nil) {
		for ids := range slices.Chunk(ask, maxBlockers) {
			if err := r.readBlockers(ctx, ids, known); err != nil {
				return err
			}
		}
	}

	// Another issue may have had it read.
	for _, id := range unknown(known, left) {
		backlog.Unread = append(backlog.Unread, id.number)
	}

	var err error

	backlog.Duplicates, err = closedDuplicates(known)

	return err
}

// closedNamed returns the blockers that body names and that are not open, by number.
func closedNamed(body string, backlog *core.BacklogObserved) []issueID {
	var ids []issueID

	for _, n := range core.TextBlockers(body) {
		// GitHub has no number above MaxInt32, which a text may well have.
		if _, open := slices.BinarySearch(backlog.OpenIssues, n); open || n <= 0 || n > math.MaxInt32 {
			continue
		}

		ids = append(ids, issueID{repo: backlog.Repo, number: n})
	}

	return ids
}

// unknown returns, each once, those of ask and of the originals in known that are closed as a duplicate which are not in
// known.
func unknown(known map[issueID]*blockerNode, ask []issueID) []issueID {
	for _, node := range known {
		if node != nil && node.duplicate() && node.DuplicateOf != nil && node.DuplicateOf.duplicate() {
			ask = append(ask, node.DuplicateOf.id())
		}
	}

	ask = slices.DeleteFunc(ask, func(id issueID) bool {
		_, ok := known[id]

		return ok
	})

	slices.SortFunc(ask, issueID.compare)

	return slices.Compact(ask)
}

// compare orders issues by repository and number.
func (i issueID) compare(o issueID) int {
	return cmp.Or(cmp.Compare(i.repo, o.repo), cmp.Compare(i.number, o.number))
}

// closedDuplicates returns the duplicates in known whose original GitHub knows. An original that was read itself is open
// when either read says so. It returns an error when the original is a duplicate that could not be read.
func closedDuplicates(known map[issueID]*blockerNode) ([]core.ClosedDuplicate, error) {
	var out []core.ClosedDuplicate

	for id, node := range known {
		if node == nil || !node.duplicate() || node.DuplicateOf == nil {
			continue
		}

		original := node.DuplicateOf.ref()

		if read, ok := known[node.DuplicateOf.id()]; ok {
			if read == nil {
				return nil, fmt.Errorf("%w: no answer for issue %s#%d", ErrGraphQL, original.Repo, original.Number)
			}

			original.Open = original.Open || read.State == stateOpen
		}

		out = append(out, core.ClosedDuplicate{Repo: id.repo, Number: id.number, Original: original})
	}

	slices.SortFunc(out, func(a, b core.ClosedDuplicate) int {
		return cmp.Or(cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Number, b.Number))
	})

	return out, nil
}

// readBlockers reads the issues ids with one query and adds them to known under the names they were asked for, as an issue
// that was transferred has another one now. An issue that is not there is added as nil.
func (r *repoQuery) readBlockers(ctx context.Context, ids []issueID, known map[issueID]*blockerNode) error {
	var query strings.Builder

	query.WriteString("query {\n")

	// Unlike issue(number:), which fails the whole query, resource is null for an issue that is not there. It takes the
	// number of a pull request as well, which is never closed as a duplicate.
	for i, id := range ids {
		fmt.Fprintf(&query, "  %s: resource(url: %q) { ... on Issue { %s } }\n",
			blockerAlias(i), "https://github.com/"+id.repo+"/issues/"+strconv.Itoa(id.number), blockerFields)
	}

	query.WriteString("}")

	nodes, err := runQuery[map[string]*blockerNode](ctx, r, graphQLArgs(query.String()))
	if err != nil {
		return err
	}

	for i, id := range ids {
		node, ok := (*nodes)[blockerAlias(i)]
		if !ok {
			return fmt.Errorf("%w: no answer for issue %s#%d", ErrGraphQL, id.repo, id.number)
		}

		known[id] = node
	}

	return nil
}

// blockerAlias returns the name that the i-th issue has in a query for blockers.
func blockerAlias(i int) string {
	return "issue" + strconv.Itoa(i)
}
