package github

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// numbered returns n lines, "line 1" to "line n".
func numbered(n int) string {
	var b strings.Builder

	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}

	return b.String()
}

func TestForge_ReadFixContext_Red(t *testing.T) {
	head := call{args: "api repos/o/r/pulls/40", out: `{"head":{"sha":"abc"}}`}
	runs := call{args: "api repos/o/r/commits/abc/check-runs?filter=latest&per_page=100", out: `{"check_runs":[
		{"id":1,"name":"lint","conclusion":"failure","app":{"slug":"github-actions"}},
		{"id":2,"name":"ok","conclusion":"success","app":{"slug":"github-actions"}},
		{"id":3,"name":"external","conclusion":"failure","app":{"slug":"other"}},
		{"id":4,"name":"test\u001b[0m\u202e","conclusion":"timed_out","app":{"slug":"github-actions"}},
		{"id":5,"name":"c","conclusion":"failure","app":{"slug":"github-actions"}},
		{"id":6,"name":"d","conclusion":"failure","app":{"slug":"github-actions"}}]}`}
	log := func(id, out string, err error) call {
		return call{args: "run view --job " + id + " --repo o/r --log-failed", out: out, err: err}
	}

	t.Run("last lines of up to three jobs, cleaned", func(t *testing.T) {
		gh := calls(t, []call{head, runs, log("1", numbered(100), nil), log("4", "a\x1b[31mred\x1b[0m\x07\r\nb\tc\n", nil), log("5", "x\n", nil)})

		got := New(gh).ReadFixContext(t.Context(), "o/r", testPR, core.VerdictRed)

		require.Empty(t, got.JobsErr)
		require.Len(t, got.Jobs, 3)
		assert.Equal(t, "lint", got.Jobs[0].Name)
		lines := strings.Split(got.Jobs[0].Log, "\n")
		assert.Len(t, lines, core.FixLogLines)
		assert.Equal(t, "line 61", lines[0])
		assert.Equal(t, "line 100", lines[len(lines)-1])
		assert.Equal(t, core.FailedJob{Name: "test", Log: "ared\nb c"}, got.Jobs[1])
		assert.Equal(t, core.FailedJob{Name: "c", Log: "x"}, got.Jobs[2])
	})

	t.Run("one log that cannot be read", func(t *testing.T) {
		gh := calls(t, []call{head, runs, log("1", "", errors.New("log expired")),
			log("4", "b\n", nil), log("5", "c\n", nil), log("6", "d\n", nil)})

		got := New(gh).ReadFixContext(t.Context(), "o/r", testPR, core.VerdictRed)

		assert.Contains(t, got.JobsErr, `the log of job "lint": log expired`)
		assert.Len(t, got.Jobs, 3)
	})

	t.Run("pull request that cannot be read", func(t *testing.T) {
		gh := calls(t, []call{{args: "api repos/o/r/pulls/40", err: errors.New("API rate limit exceeded\x1b[0m\nreset")}})

		got := New(gh).ReadFixContext(t.Context(), "o/r", testPR, core.VerdictRed)

		assert.Equal(t, "failed to read from GitHub: API rate limit exceeded reset", got.JobsErr)
		assert.Empty(t, got.Jobs)
		assert.Empty(t, got.ReviewsErr)
	})

	t.Run("answer that makes no sense", func(t *testing.T) {
		got := New(calls(t, []call{{args: "api repos/o/r/pulls/40", out: "nope"}})).ReadFixContext(t.Context(), "o/r", testPR, core.VerdictRed)

		assert.Contains(t, got.JobsErr, ErrBadResponse.Error())
	})

	t.Run("not a pull request", func(t *testing.T) {
		got := New(calls(t, nil)).ReadFixContext(t.Context(), "o/r", "https://example.com/x", core.VerdictRed)

		assert.Contains(t, got.JobsErr, "not the URL of a GitHub pull request")
	})
}

func TestForge_ReadFixContext_Other(t *testing.T) {
	for _, kind := range []core.VerdictKind{core.VerdictConflict, core.VerdictBehind} {
		assert.Equal(t, core.FixContext{}, New(calls(t, nil)).ReadFixContext(t.Context(), "o/r", testPR, kind))
	}
}

func TestForge_ReadFixContext_ChangesRequested(t *testing.T) {
	head := call{args: "api repos/o/r/pulls/40", out: `{"head":{"sha":"abc"}}`}
	reviewsCall := func(out string) call {
		return call{args: "api --paginate repos/o/r/pulls/40/reviews?per_page=100", out: out}
	}
	commentsCall := func(out string) call {
		return call{args: "api --paginate repos/o/r/pulls/40/comments?per_page=100", out: out}
	}

	t.Run("latest review of each reviewer that requests changes", func(t *testing.T) {
		reviews := `[
			{"user":{"login":"ann"},"state":"CHANGES_REQUESTED","submitted_at":"2026-01-01T10:00:00Z","body":"old"},
			{"user":{"login":"bob"},"state":"CHANGES_REQUESTED","submitted_at":"2026-01-01T11:00:00Z","body":"fix\u0007 this\r\nplease"},
			{"user":{"login":"bob"},"state":"COMMENTED","submitted_at":"2026-01-01T12:00:00Z","body":"just a comment"},
			{"user":{"login":"cat"},"state":"PENDING","submitted_at":"2026-01-01T12:00:00Z","body":"draft"},
			{"user":{"login":"dan"},"state":"APPROVED","submitted_at":"2026-01-01T09:00:00Z","body":""}]
			[{"user":{"login":"ann"},"state":"APPROVED","submitted_at":"2026-01-01T13:00:00Z","body":"fine now"},
			{"user":{"login":"eve"},"state":"CHANGES_REQUESTED","submitted_at":"2026-01-01T14:00:00Z","body":""}]`
		gh := calls(t, []call{head, reviewsCall(reviews), commentsCall(`[]`)})

		got := New(gh).ReadFixContext(t.Context(), "o/r", testPR, core.VerdictChangesRequested)

		require.Empty(t, got.ReviewsErr)
		assert.Equal(t, []core.ChangesReview{
			{Author: "bob", At: time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC), Body: "fix this\nplease"},
			{Author: "eve", At: time.Date(2026, 1, 1, 14, 0, 0, 0, time.UTC)},
		}, got.Reviews)
		assert.Empty(t, got.Comments)
	})

	t.Run("comments on the head commit", func(t *testing.T) {
		comments := `[
			{"user":{"login":"a"},"commit_id":"old","path":"x.go","line":3,"created_at":"2026-01-01T10:00:00Z","body":"before"},
			{"user":{"login":"a"},"commit_id":"abc","path":"y.go","line":null,"original_line":7,` +
			`"created_at":"2026-01-01T12:00:00Z","body":"b\u001b[0m"},
			{"user":{"login":"b"},"commit_id":"abc","path":"z.go","line":9,"created_at":"2026-01-01T11:00:00Z","body":"a"}]`
		gh := calls(t, []call{head, reviewsCall(`[]`), commentsCall(comments)})

		got := New(gh).ReadFixContext(t.Context(), "o/r", testPR, core.VerdictChangesRequested)

		assert.Equal(t, []core.ReviewComment{
			{Author: "b", Path: "z.go", Line: 9, Body: "a"}, {Author: "a", Path: "y.go", Line: 7, Body: "b"},
		}, got.Comments)
	})

	t.Run("newest comments when none is on the head commit", func(t *testing.T) {
		items := make([]string, 0, 25)

		for i := range 25 {
			items = append(items, fmt.Sprintf(
				`{"user":{"login":"a"},"commit_id":"old","path":"f.go","line":%d,"created_at":"2026-01-01T10:%02d:00Z","body":"c%d"}`, i+1, i, i))
		}

		gh := calls(t, []call{head, reviewsCall(`[]`), commentsCall("[" + strings.Join(items, ",") + "]")})

		got := New(gh).ReadFixContext(t.Context(), "o/r", testPR, core.VerdictChangesRequested)

		require.Len(t, got.Comments, core.FixComments)
		assert.Equal(t, 6, got.Comments[0].Line)
		assert.Equal(t, 25, got.Comments[core.FixComments-1].Line)
	})

	t.Run("reviews that cannot be read", func(t *testing.T) {
		gh := calls(t, []call{head, reviewsCall(""), {args: "api --paginate repos/o/r/pulls/40/comments?per_page=100", err: errors.New("boom")}})

		got := New(gh).ReadFixContext(t.Context(), "o/r", testPR, core.VerdictChangesRequested)

		assert.Equal(t, "failed to read from GitHub: boom", got.ReviewsErr)
		assert.Empty(t, got.Reviews)
		assert.Empty(t, got.Comments)
		assert.Empty(t, got.JobsErr)
	})
}
