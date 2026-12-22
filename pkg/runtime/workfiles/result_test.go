package workfiles

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ksysoev/muster/pkg/core"
)

func TestParseResult(t *testing.T) {
	failed := func(line string) core.WorkerFinished {
		return core.WorkerFinished{Status: core.ResultFailed, Reason: "cannot read the first line of result.md: " + line}
	}

	tests := []struct {
		name  string
		data  string
		want  core.WorkerFinished
		blank bool
	}{
		{
			name: "pr-open", data: "status: pr-open https://github.com/o/r/pull/9 ci=pending\nfollow-ups: #1\n",
			want: core.WorkerFinished{Status: core.ResultPROpen, PRURL: "https://github.com/o/r/pull/9", CI: "pending"},
		},
		{
			name: "pr-open without ci", data: "status: pr-open http://github.com/o/r/pull/9",
			want: core.WorkerFinished{Status: core.ResultPROpen, PRURL: "http://github.com/o/r/pull/9"},
		},
		{
			name: "stopped", data: "status: stopped needs a decision: a or b\r\nmore",
			want: core.WorkerFinished{Status: core.ResultStopped, Reason: "needs a decision: a or b"},
		},
		{
			name: "failed", data: "status: failed no network",
			want: core.WorkerFinished{Status: core.ResultFailed, Reason: "no network"},
		},
		{name: "blank", data: " \n\n", blank: true},
		{name: "pr-open without a URL", data: "status: pr-open", want: failed(`"status: pr-open"`)},
		{name: "pr-open with a bad URL", data: "status: pr-open javascript:x", want: failed(`"status: pr-open javascript:x"`)},
		{
			name: "pr-open with more text", data: "status: pr-open https://x/1 (draft), ci=pending, ci=later: slow",
			want: core.WorkerFinished{Status: core.ResultPROpen, PRURL: "https://x/1", CI: "pending"},
		},
		{
			name: "pr-open with other text only", data: "status: pr-open https://x/1 - fancy=1",
			want: core.WorkerFinished{Status: core.ResultPROpen, PRURL: "https://x/1"},
		},
		{
			name: "pr-open with punctuation", data: "**status: pr-open: <https://x/1>, ci=green**",
			want: core.WorkerFinished{Status: core.ResultPROpen, PRURL: "https://x/1", CI: "green"},
		},
		{
			name: "stopped with punctuation", data: "status: stopped: too big",
			want: core.WorkerFinished{Status: core.ResultStopped, Reason: "too big"},
		},
		{
			name: "stopped without a reason", data: "status: stopped\nmore",
			want: core.WorkerFinished{Status: core.ResultStopped, Reason: "no reason given"},
		},
		{
			name: "failed without a reason", data: "status: failed ",
			want: core.WorkerFinished{Status: core.ResultFailed, Reason: "no reason given"},
		},
		{name: "another word", data: "status: stoppedish", want: failed(`"status: stoppedish"`)},
		{name: "something else", data: "# Report", want: failed(`"# Report"`)},
		{name: "a long line", data: strings.Repeat("é", 300), want: failed(`"` + strings.Repeat("é", 200) + `..."`)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseResult(tt.data)

			assert.Equal(t, !tt.blank, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}
