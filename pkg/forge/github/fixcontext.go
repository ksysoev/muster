package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ksysoev/muster/pkg/core"
)

// fixTimeout limits the whole read of the logs and reviews that a fix holds.
const fixTimeout = 90 * time.Second

// checkRunsPage is the number of check runs that one read of a commit takes.
const checkRunsPage = 100

// ansiPattern matches the escape sequences that colour a log.
var ansiPattern = regexp.MustCompile("\x1b\\[[0-9;?]*[\\x20-\\x2f]*[\\x40-\\x7e]")

// ReadFixContext reads the failed job logs of the pull request at url for VerdictRed, and its reviews and review
// comments that request changes for VerdictChangesRequested. What cannot be read is told by the Err fields of the
// result.
func (f *Forge) ReadFixContext(ctx context.Context, repo, url string, kind core.VerdictKind) core.FixContext {
	var c core.FixContext

	if kind != core.VerdictRed && kind != core.VerdictChangesRequested {
		return c
	}

	ctx, cancel := context.WithTimeout(ctx, fixTimeout)
	defer cancel()

	fail := func(err error) core.FixContext {
		if kind == core.VerdictRed {
			c.JobsErr = cleanText(err.Error())
		} else {
			c.ReviewsErr = cleanText(err.Error())
		}

		return c
	}

	named, number, err := parsePullRequest(url)
	if err != nil {
		return fail(err)
	}

	if err := checkRepository(repo, named, url); err != nil {
		return fail(err)
	}

	head, err := f.readHead(ctx, repo, number)
	if err != nil {
		return fail(err)
	}

	if kind == core.VerdictRed {
		c.Jobs, err = f.readFailedJobs(ctx, repo, head)
		if err != nil {
			c.JobsErr = cleanText(err.Error())
		}

		return c
	}

	c.Reviews, err = f.readChangesReviews(ctx, repo, number)
	if err == nil {
		c.Comments, err = f.readReviewComments(ctx, repo, number, head)
	}

	if err != nil {
		c.Reviews, c.Comments, c.ReviewsErr = nil, nil, cleanText(err.Error())
	}

	return c
}

// readHead returns the head commit of the pull request.
func (f *Forge) readHead(ctx context.Context, repo, number string) (string, error) {
	var pr struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}

	if err := f.getJSON(ctx, &pr, "api", "repos/"+repo+"/pulls/"+number); err != nil {
		return "", err
	}

	if pr.Head.SHA == "" {
		return "", fmt.Errorf("%w: no head commit", ErrBadResponse)
	}

	return pr.Head.SHA, nil
}

// readFailedJobs returns the logs of the first core.FixLogJobs GitHub Actions jobs of the commit sha that failed.
func (f *Forge) readFailedJobs(ctx context.Context, repo, sha string) ([]core.FailedJob, error) {
	var runs struct {
		CheckRuns []struct {
			App struct {
				Slug string `json:"slug"`
			} `json:"app"`
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
			ID         int64  `json:"id"`
		} `json:"check_runs"`
	}

	if err := f.getJSON(ctx, &runs, "api",
		fmt.Sprintf("repos/%s/commits/%s/check-runs?filter=latest&per_page=%d", repo, sha, checkRunsPage)); err != nil {
		return nil, err
	}

	var (
		jobs []core.FailedJob
		errs []error
	)

	for _, r := range runs.CheckRuns {
		if len(jobs) >= core.FixLogJobs {
			break
		}

		// The id of a check run of GitHub Actions is the id of its job.
		if r.App.Slug != "github-actions" || (r.Conclusion != "failure" && r.Conclusion != "timed_out") {
			continue
		}

		out, err := f.gh.Run(ctx, "run", "view", "--job", strconv.FormatInt(r.ID, 10), "--repo", repo, "--log-failed")
		if err != nil {
			errs = append(errs, fmt.Errorf("the log of job %q: %w", cleanText(r.Name), err))

			continue
		}

		jobs = append(jobs, core.FailedJob{Name: cleanText(r.Name), Log: lastLines(cleanLog(string(out)), core.FixLogLines)})
	}

	if err := errors.Join(errs...); err != nil {
		return jobs, err
	}

	if len(jobs) == 0 && len(runs.CheckRuns) >= checkRunsPage {
		return nil, fmt.Errorf("only the first %d check runs were read, so a failed job may be missing", checkRunsPage)
	}

	return jobs, nil
}

// readChangesReviews returns the latest review of each reviewer that requests changes, oldest first. Plain comments and
// pending reviews do not count as a reviewer's latest.
func (f *Forge) readChangesReviews(ctx context.Context, repo, number string) ([]core.ChangesReview, error) {
	var reviews []struct {
		SubmittedAt time.Time `json:"submitted_at"`
		User        struct {
			Login string `json:"login"`
		} `json:"user"`
		State string `json:"state"`
		Body  string `json:"body"`
	}

	if err := f.getPages(ctx, &reviews, "repos/"+repo+"/pulls/"+number+"/reviews"); err != nil {
		return nil, err
	}

	latest := make(map[string]int)

	for i := range reviews {
		r := &reviews[i]
		if r.State == "COMMENTED" || r.State == "PENDING" || r.User.Login == "" {
			continue
		}

		if j, ok := latest[r.User.Login]; !ok || !r.SubmittedAt.Before(reviews[j].SubmittedAt) {
			latest[r.User.Login] = i
		}
	}

	var out []core.ChangesReview

	for i := range reviews {
		if r := &reviews[i]; r.State == "CHANGES_REQUESTED" && latest[r.User.Login] == i {
			out = append(out, core.ChangesReview{Author: cleanText(r.User.Login), At: r.SubmittedAt, Body: cleanLog(r.Body)})
		}
	}

	return out, nil
}

// apiComment is an inline review comment in GitHub's answer.
type apiComment struct {
	CreatedAt time.Time `json:"created_at"`
	Line      *int      `json:"line"`
	Original  *int      `json:"original_line"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
	CommitID string `json:"commit_id"`
	Path     string `json:"path"`
	Body     string `json:"body"`
}

// readReviewComments returns the inline review comments made on the commit head, oldest first, or the newest
// core.FixComments when there are none.
func (f *Forge) readReviewComments(ctx context.Context, repo, number, head string) ([]core.ReviewComment, error) {
	var comments []apiComment

	if err := f.getPages(ctx, &comments, "repos/"+repo+"/pulls/"+number+"/comments"); err != nil {
		return nil, err
	}

	slices.SortStableFunc(comments, func(a, b apiComment) int {
		return a.CreatedAt.Compare(b.CreatedAt)
	})

	onHead := slices.ContainsFunc(comments, func(c apiComment) bool {
		return c.CommitID == head
	})

	var out []core.ReviewComment

	for i := range comments {
		c := &comments[i]
		if onHead && c.CommitID != head {
			continue
		}

		line := 0

		switch {
		case c.Line != nil:
			line = *c.Line
		case c.Original != nil:
			line = *c.Original
		}

		out = append(out, core.ReviewComment{Author: cleanText(c.User.Login), Path: cleanText(c.Path), Line: line, Body: cleanLog(c.Body)})
	}

	if !onHead && len(out) > core.FixComments {
		out = out[len(out)-core.FixComments:]
	}

	return out, nil
}

// getJSON runs gh with args and decodes its answer into v.
func (f *Forge) getJSON(ctx context.Context, v any, args ...string) error {
	out, err := f.gh.Run(ctx, args...)
	if err != nil {
		return fmt.Errorf("failed to read from GitHub: %w", err)
	}

	if err := json.Unmarshal(out, v); err != nil {
		return fmt.Errorf("%w: %w", ErrBadResponse, err)
	}

	return nil
}

// getPages reads all pages of the list at path into v, which points to a slice. gh joins the pages of a list as separate
// JSON arrays.
func (f *Forge) getPages(ctx context.Context, v any, path string) error {
	out, err := f.gh.Run(ctx, "api", "--paginate", path+"?per_page=100")
	if err != nil {
		return fmt.Errorf("failed to read from GitHub: %w", err)
	}

	dec := json.NewDecoder(bytes.NewReader(out))

	var pages []json.RawMessage

	for {
		var page json.RawMessage
		if err := dec.Decode(&page); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("%w: %w", ErrBadResponse, err)
		}

		pages = append(pages, page)
	}

	joined := "[" + string(bytes.Join(rawArrays(pages), []byte(","))) + "]"

	if err := json.Unmarshal([]byte(joined), v); err != nil {
		return fmt.Errorf("%w: %w", ErrBadResponse, err)
	}

	return nil
}

// rawArrays returns the elements of the JSON arrays pages, without their brackets, leaving out empty ones.
func rawArrays(pages []json.RawMessage) [][]byte {
	var out [][]byte

	for _, p := range pages {
		inner := bytes.TrimSpace(p)
		inner = bytes.TrimSuffix(bytes.TrimPrefix(inner, []byte("[")), []byte("]"))

		if inner = bytes.TrimSpace(inner); len(inner) > 0 {
			out = append(out, inner)
		}
	}

	return out
}

// cleanText returns s without control characters, for text that stays on one line.
func cleanText(s string) string {
	return strings.Join(strings.Fields(cleanLog(s)), " ")
}

// cleanLog returns s without escape sequences and control characters, except line breaks, which stay, and tabs, which
// become spaces. Text from GitHub is untrusted.
func cleanLog(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	s = ansiPattern.ReplaceAllString(s, "")

	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == '\u2028', r == '\u2029':
			return -1
		default:
			return r
		}
	}, s)
}

// lastLines returns the last n lines of s.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")

	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
