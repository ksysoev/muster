package github

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// call is a call of gh that a test expects, and the answer.
type call struct {
	err  error
	args string
	out  string
}

// calls makes gh expect exactly these calls, in this order.
func calls(t *testing.T, expected []call) *MockRunner {
	t.Helper()

	gh := NewMockRunner(t)

	var before *mock.Call

	for _, c := range expected {
		next := gh.EXPECT().Run(mock.Anything, strings.Fields(c.args)).Return([]byte(c.out), c.err).Once()
		if before != nil {
			next.NotBefore(before)
		}

		before = next
	}

	return gh
}

func TestForge_MergePullRequest(t *testing.T) {
	const (
		methods = "repo view o/r --json squashMergeAllowed,mergeCommitAllowed,rebaseMergeAllowed"
		all     = `{"squashMergeAllowed":true,"mergeCommitAllowed":true,"rebaseMergeAllowed":true}`
		squash  = `{"squashMergeAllowed":true}`
	)

	refused := errors.New("gh pr merge failed (exit 1): not mergeable")

	state := func(s string) call {
		return call{args: "pr view 40 --repo o/r --json state,url", out: `{"state":"` + s + `","url":"` + testPR + `"}`}
	}
	base := call{args: "pr view 40 --repo o/r --json baseRefName", out: `{"baseRefName":"main"}`}
	rules := func(out string) call {
		return call{args: "api --paginate --slurp repos/o/r/rules/branches/main", out: out}
	}
	head := func(sha string) call {
		return call{args: "api repos/o/r/pulls/40", out: `{"head":{"sha":"` + sha + `"}}`}
	}
	merge := func(method string, err error) call {
		return call{args: "pr merge 40 --repo o/r --" + method + " --match-head-commit abc", err: err}
	}

	tests := []struct {
		wantErr error
		name    string
		wantMsg string
		want    core.MergeFinished
		calls   []call
	}{
		{
			name: "squash", want: core.MergeFinished{State: core.MergeDone, Method: "squash", Head: testHead},
			calls: []call{state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`), merge("squash", nil), state("MERGED"), head(testHead)},
		},
		{
			name: "squash, head read and not the requested one", want: core.MergeFinished{State: core.MergeDone, Method: "squash", Head: "def"},
			calls: []call{state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`), merge("squash", nil), state("MERGED"), head("def")},
		},
		{
			name: "squash, head not read", want: core.MergeFinished{State: core.MergeDone, Method: "squash"},
			calls: []call{
				state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`), merge("squash", nil), state("MERGED"),
				{args: head("").args, err: errors.New("boom")},
			},
		},
		{
			name: "merge commit", want: core.MergeFinished{State: core.MergeDone, Method: "merge", Head: testHead},
			calls: []call{
				state("OPEN"), {args: methods, out: `{"mergeCommitAllowed":true,"rebaseMergeAllowed":true}`}, base, rules(`[[]]`),
				merge("merge", nil), state("MERGED"), head(testHead),
			},
		},
		{
			name: "rebase", want: core.MergeFinished{State: core.MergeDone, Method: "rebase", Head: testHead},
			calls: []call{
				state("OPEN"), {args: methods, out: `{"rebaseMergeAllowed":true}`}, base, rules(`[[]]`), merge("rebase", nil),
				state("MERGED"), head(testHead),
			},
		},
		{
			name: "queued", want: core.MergeFinished{State: core.MergeQueued, Method: "squash"},
			calls: []call{state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`), merge("squash", nil), state("OPEN")},
		},
		{
			name: "taken, but the outcome cannot be read", want: core.MergeFinished{State: core.MergeQueued, Method: "squash"},
			calls: []call{state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`), merge("squash", nil), {args: state("").args, err: refused}},
		},
		{
			name: "merged already, head read from GitHub", want: core.MergeFinished{State: core.MergeDone, Head: "def"},
			calls: []call{state("MERGED"), head("def")},
		},
		{
			name: "merged already, head not read", want: core.MergeFinished{State: core.MergeDone},
			calls: []call{state("MERGED"), {args: head("").args, err: errors.New("boom")}},
		},
		{
			name: "merged already, no head in the answer", want: core.MergeFinished{State: core.MergeDone},
			calls: []call{state("MERGED"), {args: head("").args, out: `{}`}},
		},
		{name: "closed", wantErr: ErrNotMergeable, calls: []call{state("CLOSED")}},
		{
			name: "refused", wantErr: refused,
			calls: []call{state("OPEN"), {args: methods, out: squash}, base, rules(`[[]]`), merge("squash", refused), state("OPEN")},
		},
		{
			name:  "merged although gh failed, head read and not the requested one",
			want:  core.MergeFinished{State: core.MergeDone, Method: "squash", Head: "def"},
			calls: []call{state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`), merge("squash", refused), state("MERGED"), head("def")},
		},
		{
			name: "merged although gh failed, head not read", want: core.MergeFinished{State: core.MergeDone, Method: "squash"},
			calls: []call{
				state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`), merge("squash", refused), state("MERGED"),
				{args: head("").args, err: errors.New("boom")},
			},
		},
		{
			name: "merge refused, rebase next", want: core.MergeFinished{State: core.MergeDone, Method: "rebase", Head: testHead},
			calls: []call{
				state("OPEN"), {args: methods, out: `{"mergeCommitAllowed":true,"rebaseMergeAllowed":true}`}, base, rules(`[[]]`),
				merge("merge", refused), state("OPEN"), merge("rebase", nil), state("MERGED"), head(testHead),
			},
		},
		{
			name: "all refused", wantErr: refused,
			wantMsg: "failed to merge the pull request: squash: gh pr merge failed (exit 1): not mergeable; merge: boom; rebase: gh pr merge failed (exit 1): not mergeable",
			calls: []call{
				state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`),
				merge("squash", refused), state("OPEN"), merge("merge", errors.New("boom")), state("OPEN"), merge("rebase", refused), state("OPEN"),
			},
		},
		{
			name: "merged despite the error of the first method", want: core.MergeFinished{State: core.MergeDone, Method: "squash", Head: "def"},
			calls: []call{state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`), merge("squash", refused), state("MERGED"), head("def")},
		},
		{
			name: "queued by the second method", want: core.MergeFinished{State: core.MergeQueued, Method: "merge"},
			calls: []call{
				state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`),
				merge("squash", refused), state("OPEN"), merge("merge", nil), state("OPEN"),
			},
		},
		{
			name: "merged by the second method despite its error", want: core.MergeFinished{State: core.MergeDone, Method: "merge", Head: "def"},
			calls: []call{
				state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`),
				merge("squash", refused), state("OPEN"), merge("merge", refused), state("MERGED"), head("def"),
			},
		},
		{
			name: "closed after a failed method", wantErr: refused,
			calls: []call{state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`), merge("squash", refused), state("CLOSED")},
		},
		{
			name: "state not read after a failed method", wantErr: refused,
			calls: []call{
				state("OPEN"), {args: methods, out: all}, base, rules(`[[]]`), merge("squash", refused),
				{args: state("").args, err: errors.New("boom")},
			},
		},
		{name: "no method", wantErr: ErrNoMethod, calls: []call{state("OPEN"), {args: methods, out: `{}`}, base, rules(`[[]]`)}},
		{
			name: "ruleset allows rebase only", want: core.MergeFinished{State: core.MergeDone, Method: "rebase", Head: testHead},
			calls: []call{
				state("OPEN"), {args: methods, out: all}, base,
				rules(`[[{"type":"pull_request","parameters":{"allowed_merge_methods":["rebase"]}}]]`),
				merge("rebase", nil), state("MERGED"), head(testHead),
			},
		},
		{
			name: "linear history excludes merge commits", want: core.MergeFinished{State: core.MergeDone, Method: "rebase", Head: testHead},
			calls: []call{
				state("OPEN"), {args: methods, out: `{"mergeCommitAllowed":true,"rebaseMergeAllowed":true}`}, base,
				rules(`[[{"type":"required_linear_history"}]]`), merge("rebase", nil), state("MERGED"), head(testHead),
			},
		},
		{
			name: "rules and settings share no method", wantErr: ErrNoMethod,
			calls: []call{
				state("OPEN"), {args: methods, out: `{"squashMergeAllowed":true}`}, base,
				rules(`[[{"type":"pull_request","parameters":{"allowed_merge_methods":["merge"]}}]]`),
			},
		},
		{
			name: "rules not read", want: core.MergeFinished{State: core.MergeDone, Method: "squash", Head: testHead},
			calls: []call{
				state("OPEN"), {args: methods, out: all}, base, {args: rules("").args, err: refused}, merge("squash", nil),
				state("MERGED"), head(testHead),
			},
		},
		{
			name: "rule on a later page", want: core.MergeFinished{State: core.MergeDone, Method: "rebase", Head: testHead},
			calls: []call{
				state("OPEN"), {args: methods, out: `{"mergeCommitAllowed":true,"rebaseMergeAllowed":true}`}, base,
				rules(`[[{"type":"creation"}],[{"type":"required_linear_history"}]]`), merge("rebase", nil), state("MERGED"), head(testHead),
			},
		},
		{
			name: "failed page, settings decide", want: core.MergeFinished{State: core.MergeDone, Method: "squash", Head: testHead},
			calls: []call{
				state("OPEN"), {args: methods, out: all}, base, {args: rules("").args, err: errors.New("HTTP 502")},
				merge("squash", nil), state("MERGED"), head(testHead),
			},
		},
		{
			name: "base branch not read, merge refused", wantErr: refused, wantMsg: "the rules of the base branch could not be read: boom",
			calls: []call{
				state("OPEN"), {args: methods, out: squash}, {args: base.args, err: errors.New("boom")}, merge("squash", refused),
				state("OPEN"),
			},
		},
		{
			name: "rules not JSON, merge refused", wantErr: refused, wantMsg: "the rules of base branch main could not be read: ",
			calls: []call{state("OPEN"), {args: methods, out: squash}, base, rules(`oops`), merge("squash", refused), state("OPEN")},
		},
		{
			name: "rules not read, merge refused", wantErr: refused,
			wantMsg: "(squash: gh pr merge failed (exit 1): not mergeable; the rules of base branch main could not be read: HTTP 404)",
			calls: []call{
				state("OPEN"), {args: methods, out: squash}, base, {args: rules("").args, err: errors.New("HTTP 404")},
				merge("squash", refused), state("OPEN"),
			},
		},
		{name: "methods not read", wantErr: refused, calls: []call{state("OPEN"), {args: methods, err: refused}}},
		{name: "methods not JSON", wantErr: ErrBadResponse, calls: []call{state("OPEN"), {args: methods}}},
		{name: "pull request not read", wantErr: refused, calls: []call{{args: state("").args, err: refused}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := New(calls(t, tt.calls)).MergePullRequest(t.Context(),
				core.MergePullRequest{Issue: 7, Repo: "o/r", URL: testPR, Head: testHead})

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.want, got)

			if tt.wantMsg != "" {
				assert.ErrorContains(t, err, tt.wantMsg)
			}
		})
	}
}

func TestForge_DeleteBranch(t *testing.T) {
	const (
		view   = "pr view 40 --repo o/r --json state,headRefName,headRefOid,isCrossRepository"
		read   = "api repos/o/r/git/ref/heads/feat/1%23a --jq .object.sha"
		based  = "pr list --repo o/r --state open --base feat/1#a --json number,isCrossRepository"
		heads  = "pr list --repo o/r --state open --head feat/1#a --json number,isCrossRepository"
		remove = "api --method DELETE repos/o/r/git/refs/heads/feat/1%23a"
		merged = `{"state":"MERGED","headRefName":"feat/1#a","headRefOid":"abc"}`
	)

	broken := errors.New("gh broke")
	notFound := errors.New("gh api failed (exit 1): gh: Not Found (HTTP 404)")

	tests := []struct {
		wantErr error
		name    string
		calls   []call
	}{
		{
			name: "deleted",
			calls: []call{
				{args: view, out: merged}, {args: read, out: "abc\n"}, {args: based, out: "[]"}, {args: heads, out: "[]"},
				{args: remove},
			},
		},
		{
			name: "base of other pull requests", wantErr: ErrBranchInUse,
			calls: []call{
				{args: view, out: merged}, {args: read, out: "abc\n"}, {args: based, out: `[{"number":41},{"number":42}]`},
				{args: heads, out: "[]"},
			},
		},
		{
			name: "head of another pull request", wantErr: ErrBranchInUse,
			calls: []call{{args: view, out: merged}, {args: read, out: "abc\n"}, {args: based, out: "[]"}, {args: heads, out: `[{"number":41}]`}},
		},
		{
			name: "a branch of the same name in a fork",
			calls: []call{
				{args: view, out: merged}, {args: read, out: "abc\n"}, {args: based, out: "[]"},
				{args: heads, out: `[{"number":41,"isCrossRepository":true}]`}, {args: remove},
			},
		},
		{
			name: "others not read", wantErr: broken,
			calls: []call{{args: view, out: merged}, {args: read, out: "abc\n"}, {args: based, err: broken}},
		},
		{
			name: "others not JSON", wantErr: ErrBadResponse,
			calls: []call{{args: view, out: merged}, {args: read, out: "abc\n"}, {args: based}},
		},
		{name: "gone already", calls: []call{{args: view, out: merged}, {args: read, err: notFound}}},
		{
			name: "gone in the meantime",
			calls: []call{
				{args: view, out: merged}, {args: read, out: "abc\n"}, {args: based, out: "[]"}, {args: heads, out: "[]"},
				{args: remove, err: errors.New("gh: Reference does not exist (HTTP 422)")},
			},
		},
		{name: "not merged", wantErr: ErrNotMerged, calls: []call{{args: view, out: `{"state":"OPEN","headRefName":"a","headRefOid":"abc"}`}}},
		{
			name: "a fork", wantErr: ErrFork,
			calls: []call{{args: view, out: `{"state":"MERGED","headRefName":"main","headRefOid":"abc","isCrossRepository":true}`}},
		},
		{name: "new commits", wantErr: ErrBranchMoved, calls: []call{{args: view, out: merged}, {args: read, out: "def\n"}}},
		{name: "no branch", wantErr: ErrBadResponse, calls: []call{{args: view, out: `{}`}}},
		{name: "not JSON", wantErr: ErrBadResponse, calls: []call{{args: view}}},
		{name: "not read", wantErr: broken, calls: []call{{args: view, err: broken}}},
		{name: "branch not read", wantErr: broken, calls: []call{{args: view, out: merged}, {args: read, err: broken}}},
		{
			name: "refused", wantErr: broken,
			calls: []call{
				{args: view, out: merged}, {args: read, out: "abc"}, {args: based, out: "[]"}, {args: heads, out: "[]"},
				{args: remove, err: broken},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := New(calls(t, tt.calls)).DeleteBranch(t.Context(), core.DeleteBranch{Issue: 7, Repo: "o/r", URL: testPR})

			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}
