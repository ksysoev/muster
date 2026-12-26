package core

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// closedAs is issue number of o/r, which was closed as a duplicate of original.
func closedAs(number int, original IssueRef) ClosedDuplicate {
	return ClosedDuplicate{Repo: "o/r", Number: number, Original: original}
}

// localIssue is issue number of o/r.
func localIssue(number int, open bool) IssueRef {
	return IssueRef{Repo: "o/r", Number: number, Open: open}
}

func TestBuildQueue_ClosedDuplicateBlocker(t *testing.T) {
	tests := []struct {
		name       string
		duplicates []ClosedDuplicate
		blockers   []string
	}{
		{name: "original open", duplicates: []ClosedDuplicate{closedAs(34, localIssue(12, true))}, blockers: []string{"#12"}},
		{name: "original closed", duplicates: []ClosedDuplicate{closedAs(34, localIssue(12, false))}},
		{name: "no known original"},
		{name: "another issue is a duplicate", duplicates: []ClosedDuplicate{closedAs(35, localIssue(12, true))}},
		{name: "original waits itself", duplicates: []ClosedDuplicate{closedAs(34, localIssue(40, true))}},
		{
			name:       "original elsewhere",
			duplicates: []ClosedDuplicate{closedAs(34, IssueRef{Repo: "a/b", Number: 40, Open: true})}, blockers: []string{"a/b#40"},
		},
		{name: "original elsewhere closed", duplicates: []ClosedDuplicate{closedAs(34, IssueRef{Repo: "a/b", Number: 40})}},
		{
			name: "chain",
			duplicates: []ClosedDuplicate{
				closedAs(32, localIssue(12, true)), closedAs(33, localIssue(32, false)), closedAs(34, localIssue(33, false)),
			},
			blockers: []string{"#12"},
		},
		{
			name:       "chain through another repository, named in another case",
			duplicates: []ClosedDuplicate{{Repo: "A/B", Number: 1, Original: localIssue(12, true)}, closedAs(34, IssueRef{Repo: "a/b", Number: 1})},
			blockers:   []string{"#12"},
		},
		{
			name:       "chain with a closed end",
			duplicates: []ClosedDuplicate{closedAs(33, localIssue(12, false)), closedAs(34, localIssue(33, false))},
		},
		{name: "circle", duplicates: []ClosedDuplicate{closedAs(33, localIssue(34, false)), closedAs(34, localIssue(33, false))}},
		{name: "duplicate of itself", duplicates: []ClosedDuplicate{closedAs(34, localIssue(34, false))}},
	}

	waiting := map[string]TaskObserved{
		"native": {Number: 40, BlockedBy: []IssueRef{localIssue(34, false)}},
		"text":   {Number: 40, Body: "Blocked by: #34"},
		"both":   {Number: 40, Body: "Blocked by: #34", BlockedBy: []IssueRef{localIssue(34, false)}},
	}

	for _, tt := range tests {
		for kind, task := range waiting {
			t.Run(tt.name+", "+kind, func(t *testing.T) {
				rules := DefaultRules()
				b := backlogOf(nil, task)
				b.Duplicates = tt.duplicates

				got := BuildQueue(b, &rules)

				require.Len(t, got, 1)
				assert.Equal(t, tt.blockers, got[0].Blockers)

				if tt.blockers == nil {
					assert.Equal(t, StatusReady, got[0].Status)
				} else {
					assert.Equal(t, StatusBlocked, got[0].Status)
				}
			})
		}
	}
}

// The original and the duplicate may both be named as blockers.
func TestBuildQueue_OriginalIsBlockerToo(t *testing.T) {
	rules := DefaultRules()
	b := backlogOf([]int{12}, TaskObserved{Number: 40, Body: "Blocked by: #34, #12"})
	b.Duplicates = []ClosedDuplicate{closedAs(34, localIssue(12, true))}

	assert.Equal(t, []string{"#12"}, BuildQueue(b, &rules)[0].Blockers)
}

// A blocker blocks while it is not known what it was closed as.
func TestBuildQueue_UnreadBlocker(t *testing.T) {
	rules := DefaultRules()
	b := reduceBacklog(t, []TaskObserved{{Number: 40, Body: "Blocked by: #34, #35"}}, []int{40}, []int{40})
	b.Unread = []int{35}

	got := BuildQueue(b, &rules)[0]
	assert.Equal(t, StatusBlocked, got.Status)
	assert.Equal(t, []string{"#35"}, got.Blockers)
}

// Each read of the backlog replaces what is known of the duplicates, so one that is reopened blocks again.
func TestBacklogObserved_DuplicateReopened(t *testing.T) {
	s := &story{t: t, state: startedState()}
	rules := DefaultRules()

	var unread []int

	read := func(at time.Duration, open []int, duplicates ...ClosedDuplicate) []string {
		s.do(at, EventTaskObserved, TaskObserved{Number: 40, Body: "Blocked by: #34"})
		s.do(at, EventBacklogObserved, BacklogObserved{
			Repo: "o/r", Viewer: "me", OpenIssues: open, Tasks: []int{40}, Duplicates: duplicates, Unread: unread,
		})

		return BuildQueue(&s.state.Backlog, &rules)[0].Blockers
	}

	assert.Equal(t, []string{"#12"}, read(time.Minute, []int{12, 40}, closedAs(34, localIssue(12, true))))
	assert.Equal(t, []string{"#34"}, read(2*time.Minute, []int{12, 34, 40}))
	assert.Empty(t, read(3*time.Minute, []int{12, 40}))

	unread = []int{34}

	assert.Equal(t, []string{"#34"}, read(4*time.Minute, []int{12, 40}))
}

// The merge of the original names what waited for it, before and after the backlog shows the original as closed.
func TestUnblocks_Duplicate(t *testing.T) {
	for _, open := range []bool{true, false} {
		s := queueState(TaskObserved{Number: 40, BlockedBy: []IssueRef{localIssue(34, false)}},
			TaskObserved{Number: 41, Body: "Blocked by: #33"}, TaskObserved{Number: 42})
		s.Backlog.Duplicates = []ClosedDuplicate{
			closedAs(33, localIssue(34, false)), closedAs(34, localIssue(12, open)),
		}

		assert.Equal(t, []int{40, 41}, Unblocks(&s, 12))
		assert.Empty(t, Unblocks(&s, 42))
	}
}

// An issue whose blocker leads back to it does not unblock itself.
func TestUnblocks_DuplicateOfItself(t *testing.T) {
	s := queueState(TaskObserved{Number: 40, Body: "Blocked by: #34"})
	s.Backlog.Duplicates = []ClosedDuplicate{closedAs(34, localIssue(40, true))}

	assert.Empty(t, Unblocks(&s, 40))
}
