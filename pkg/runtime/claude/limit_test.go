package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// failedAnswer is the output of a session of Claude Code 2.1.357 that failed, see docs/runtime-claude.md.
func failedAnswer(t *testing.T, name string) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", "limit", name+".jsonl"))
	require.NoError(t, err)

	return data
}

// The output of real sessions, with the time that the server gave as data.
func TestReadAnswer_Limits(t *testing.T) {
	exit := &CommandError{Args: []string{"-p"}, ExitCode: 1, Message: "the whole output"}

	tests := []struct {
		reset time.Time
		file  string
		want  string // the name of the limit, empty for a failure that is no limit
	}{
		{file: "session", want: "5-hour limit", reset: time.Unix(1798310771, 0)},
		{file: "hour", want: "5-hour limit", reset: time.Unix(1798308000, 0)},
		{file: "weekly", want: "weekly limit", reset: time.Unix(1798703573, 0)},
		{file: "weeklyfar", want: "weekly limit", reset: time.Unix(1800895608, 0)},
		{file: "opus", want: "Opus limit", reset: time.Unix(1798310774, 0)},
		{file: "overage", want: "usage limit", reset: time.Unix(1799203607, 0)},
		{file: "orgcredits", want: "org's monthly spend limit", reset: time.Unix(1798310804, 0)},
		{file: "noreset", want: "5-hour limit"},
		{file: "balance", want: "credit balance"},
		{file: "server"},
		{file: "gateway"},
		{file: "gateway2"},
		{file: "budget"},
	}

	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			_, err := readAnswer(&Output{Stdout: failedAnswer(t, tt.file)}, exit)
			require.ErrorIs(t, err, errTriageSession)

			var limited *core.UsageLimitError
			if tt.want == "" {
				require.NotErrorAs(t, err, &limited)

				return
			}

			require.ErrorAs(t, err, &limited)
			assert.Equal(t, tt.want, limited.Limit.Name)
			assert.True(t, tt.reset.Equal(limited.Limit.ResetsAt), limited.Limit.ResetsAt)
		})
	}
}

// What the caller gets is the error for the limit.
func TestAdvisor_Triage_Limit(t *testing.T) {
	runner := NewMockRunner(t)
	runner.EXPECT().Run(mock.Anything, mock.Anything, mock.Anything).
		Return(Output{Stdout: failedAnswer(t, "session")}, &CommandError{ExitCode: 1}).Once()

	_, err := NewAdvisor(runner, committedRepo(t), "/config", triageSkill(t), filepath.Join(t.TempDir(), "triage")).
		Triage(t.Context(), core.RunTriage{Repo: "o/r"}, &core.TriageFacts{})

	var limited *core.UsageLimitError

	require.ErrorAs(t, err, &limited)
	assert.Equal(t, "the triage session failed: You've hit your 5-hour limit · resets 3:46am (Asia/Tokyo)", core.LastLine(err))
}

// A session that works tells of the limits as well, and may be refused once before that.
func TestReadAnswer_Stream(t *testing.T) {
	const allowed = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1798310771,"rateLimitType":"five_hour"}}`

	refused := strings.Replace(allowed, "allowed", "rejected", 1)
	result := `{"type":"result","is_error":false,"result":"done"}`

	for name, out := range map[string]string{
		"allowed":                      allowed + "\n" + result,
		"refused once":                 refused + "\n" + result,
		"one value over several lines": "{\n\"result\":\n\"done\"}\n",
		"an event that cannot be read": `{"type":"rate_limit_event","rate_limit_info":[]}` + "\n" + result,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := readAnswer(&Output{Stdout: []byte(out)}, nil)
			require.NoError(t, err)
			assert.Equal(t, "done", got)
		})
	}

	// An allowed event says nothing about the limit that was reached, and one without data leaves it to the message.
	_, err := readAnswer(&Output{Stdout: []byte(allowed + `{"type":"result","is_error":true,"api_error":"usage_limit_reached"}`)}, nil)

	var limited *core.UsageLimitError

	require.ErrorAs(t, err, &limited)
	assert.Equal(t, core.UsageLimit{Name: "usage limit"}, limited.Limit)

	for _, out := range []string{`[1]`, `{"type":"result","result":7}`, `{"result":"done"} hello`} {
		_, err := readAnswer(&Output{Stdout: []byte(out)}, nil)
		require.ErrorContains(t, err, "unexpected output of claude -p", out)
	}
}

// The messages that Claude Code documents, at https://code.claude.com/docs/en/errors, and those that were seen.
func TestUsageLimit_Messages(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC) // a Thursday
	at := func(month time.Month, day, hour, minute int) time.Time {
		return time.Date(2026, month, day, hour, minute, 0, 0, time.UTC)
	}
	afternoon := at(time.December, 17, 15, 45)

	tests := []struct {
		reset time.Time
		text  string
		want  string // empty for a failure that is no limit
	}{
		{text: "You've hit your session limit · resets 3:45pm", want: "session limit", reset: afternoon},
		{text: "You’ve hit your session limit · resets 3:45pm", want: "session limit", reset: afternoon},
		{text: "You've hit your weekly limit · resets Mon 12:00am", want: "weekly limit", reset: at(time.December, 21, 0, 0)},
		{text: "You've hit your Opus limit · resets 3:45pm", want: "Opus limit", reset: afternoon},
		{text: "You've hit your Sonnet limit · resets 3:45pm", want: "Sonnet limit", reset: afternoon},
		{text: "You've hit your limit · resets 3:45pm", want: "usage limit", reset: afternoon},
		{text: "You've hit your 5-hour limit", want: "5-hour limit"},
		{text: "You've hit your 5-hour limit · resets soon", want: "5-hour limit"},
		{
			text: "You've hit your monthly spend limit · raise it at https://claude.ai/settings/usage?from=cc_cli_limit_message",
			want: "monthly spend limit",
		},
		{
			text: "You've hit your monthly spend limit · raise it at https://claude.ai/settings/usage · your session limit resets 3:45pm",
			want: "monthly spend limit", reset: afternoon,
		},
		{text: "You've hit your individual spend limit · ask your admin for a higher limit", want: "individual spend limit"},
		{text: "You've hit your org's monthly spend limit · visit https://x.example to raise it", want: "org's monthly spend limit"},
		{text: "You've hit your team's shared budget · ask your admin to raise it at https://x.example", want: "team's shared budget"},
		{text: "You've hit your channel's monthly spend limit · ask your admin", want: "channel's monthly spend limit"},
		{text: "You've hit your individual usage limit", want: "individual usage limit"},
		{text: "You've hit your " + strings.Repeat("x", 80) + " limit", want: strings.Repeat("x", 59) + "…"},
		{text: "spend limit reached · resets Dec 1", want: "spend limit", reset: time.Date(2027, 12, 1, 0, 0, 0, 0, time.UTC)},
		{text: "API Error: spend limit reached · resets Dec 18", want: "spend limit", reset: at(time.December, 18, 0, 0)},
		{
			text: "spend limit reached (daily; resets 2026-12-18 00:00 UTC)", want: "spend limit", reset: at(time.December, 18, 0, 0),
		},
		{
			text: "This request exceeds your group's budget. Ask your organization's admins to raise it, or try again after it resets " +
				"on January 1 at 00:00 UTC.",
			want: "group's budget", reset: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		},
		{text: "Credit balance is too low", want: "credit balance"},
		{text: "Credit balance too low · Add funds: https://x.example", want: "credit balance"},
		{text: "You're out of usage credits", want: "usage credits"},

		{text: "API Error: Server is temporarily limiting requests (not your usage limit) · Please try again later."},
		{text: "API Error: Server is temporarily limiting requests (not your usage limit) · spend limit reached · resets Dec 31"},
		{text: "API Error: Request rejected (429) · this may be a temporary capacity issue."},
		{text: "API Error: Repeated 529 Overloaded errors. The API is at capacity."},
		{text: "API Error: Usage credits required for 1M context · turn on usage credits"},
		{text: "API Error: Rate limit reached"},
		{text: "Context limit reached · /compact or /clear to continue"},
		{text: "The issue says: You've hit your session limit · resets 3:45pm"},
		{text: "Usage limit"},
		{text: ""},
	}

	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			a := answer{result: sessionResult{Result: tt.text, IsError: true}}

			limit, ok := a.usageLimit(now, time.UTC)
			assert.Equal(t, tt.want != "", ok)
			assert.Equal(t, tt.want, limit.Name)
			assert.True(t, tt.reset.Equal(limit.ResetsAt), limit.ResetsAt)
		})
	}
}

// Which of the reset in the events and the one in the message counts.
func TestUsageLimit_Reset(t *testing.T) {
	const spend = "You've hit your monthly spend limit · raise it at https://x.example"

	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	afternoon := time.Date(2026, 12, 17, 15, 45, 0, 0, time.UTC)
	event := func(status, typ, field string, at int64) string {
		return fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":%q,"rateLimitType":%q,%q:%d}}`, status, typ, field, at)
	}
	fiveHours := event("rejected", "five_hour", "resetsAt", now.Add(time.Hour).Unix())
	overage := event("rejected", "overage", "overageResetsAt", now.Add(240*time.Hour).Unix())

	tests := []struct {
		want   time.Time
		name   string
		events string
		text   string
	}{
		{name: "event", events: fiveHours, text: "You've hit your session limit · resets 3:45pm", want: now.Add(time.Hour)},
		{name: "spend limit", events: overage, text: spend, want: now.Add(240 * time.Hour)},
		{name: "spend limit and one of the plan", events: overage, text: spend + " · your session limit resets 3:45pm", want: afternoon},
		{
			name: "spend limit and a time that cannot be read", events: overage,
			text: spend + " · your session limit resets soon", want: now.Add(240 * time.Hour),
		},
		{
			name: "refused earlier", events: fiveHours + event("allowed", "five_hour", "resetsAt", now.Add(time.Hour).Unix()),
			text: "You've hit your weekly limit",
		},
		{name: "credits", events: fiveHours, text: "Credit balance is too low"},
		{
			name: "milliseconds", events: event("rejected", "five_hour", "resetsAt", now.Add(time.Hour).UnixMilli()),
			text: "You've hit your session limit · resets 3:45pm", want: afternoon,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := parseAnswer(fmt.Appendf(nil, `%s{"type":"result","is_error":true,"result":%q}`, tt.events, tt.text))
			require.NoError(t, err)

			limit, ok := a.usageLimit(now, time.UTC)
			require.True(t, ok)
			assert.True(t, tt.want.Equal(limit.ResetsAt), limit.ResetsAt)
		})
	}
}

func TestResetTime(t *testing.T) {
	zone := func(name string) *time.Location {
		loc, err := time.LoadLocation(name)
		require.NoError(t, err)

		return loc
	}

	utc := func(value string) time.Time {
		at, err := time.Parse("2006-01-02 15:04:05", value)
		require.NoError(t, err)

		return at
	}

	newYork, tokyo := zone("America/New_York"), zone("Asia/Tokyo")

	tests := []struct {
		local *time.Location
		name  string
		now   string // in UTC, as want
		text  string
		want  string // empty when the time is not known
	}{
		{name: "today", now: "2026-12-17 10:00:00", text: "resets 3:45pm", want: "2026-12-17 15:45:00"},
		{name: "in the local zone", local: tokyo, now: "2026-12-17 06:00:00", text: "resets 3:45pm", want: "2026-12-17 06:45:00"},
		{
			name: "the named zone wins", local: newYork, now: "2026-12-17 08:00:00", text: "resets 5:45pm (Asia/Tokyo)",
			want: "2026-12-17 08:45:00",
		},
		{name: "across midnight", now: "2026-12-17 23:00:00", text: "resets 1am", want: "2026-12-18 01:00:00"},
		{
			name: "across midnight in the named zone", now: "2026-12-26 16:46:00", text: "resets 3:46am (Asia/Tokyo)",
			want: "2026-12-26 18:46:00",
		},
		{name: "across the end of the year", now: "2026-12-31 23:00:00", text: "resets 12:30am", want: "2027-01-01 00:30:00"},
		{name: "just past", now: "2026-12-17 15:50:00", text: "resets 3:45pm", want: "2026-12-17 15:45:00"},
		{name: "past for longer", now: "2026-12-17 15:50:01", text: "resets 3:45pm", want: "2026-12-18 15:45:00"},
		{name: "24 hours", now: "2026-12-17 10:00:00", text: "resets 15:45", want: "2026-12-17 15:45:00"},

		{name: "weekday", now: "2026-12-17 10:00:00", text: "resets Mon 12:00am", want: "2026-12-21 00:00:00"},
		{name: "weekday in full", now: "2026-12-17 10:00:00", text: "resets Monday 3pm", want: "2026-12-21 15:00:00"},
		{name: "this weekday later", now: "2026-12-17 10:00:00", text: "resets Thu 3pm", want: "2026-12-17 15:00:00"},
		{name: "this weekday earlier", now: "2026-12-17 10:00:00", text: "resets Thu 9am", want: "2026-12-24 09:00:00"},
		{
			name: "weekday of the zone", local: tokyo, now: "2026-12-20 17:00:00", text: "resets Mon 3am", want: "2026-12-20 18:00:00",
		},

		{
			name: "date", now: "2026-12-26 16:46:00", text: "resets Dec 31 at 4:52pm (Asia/Tokyo)", want: "2026-12-31 07:52:00",
		},
		{
			name: "date with a year", now: "2026-12-26 16:46:00", text: "resets Jan 6, 2027 at 11:46am (Asia/Tokyo)", want: "2027-01-06 02:46:00",
		},
		{name: "date of the next year", now: "2026-12-26 16:46:00", text: "resets January 2 at 9am", want: "2027-01-02 09:00:00"},
		{name: "date alone is UTC", local: newYork, now: "2026-12-26 16:46:00", text: "resets Jan 1", want: "2027-01-01 00:00:00"},
		{name: "date with a year that is past", now: "2026-12-26 16:46:00", text: "resets 2026-08-09 00:00 UTC", want: "2026-08-09 00:00:00"},
		{
			name: "the last part counts", now: "2026-12-17 10:00:00", text: "resets Jan 1 · your session limit resets 3pm",
			want: "2026-12-17 15:00:00",
		},

		// The clocks went forward on 2026-03-08 at 2am and back on 2026-11-01 at 2am.
		{name: "clocks go forward", local: newYork, now: "2026-03-08 04:00:00", text: "resets 3:30am", want: "2026-03-08 07:30:00"},
		{name: "clocks go back", local: newYork, now: "2026-11-01 04:00:00", text: "resets 3:30am", want: "2026-11-01 08:30:00"},
		{name: "a time that is left out", local: newYork, now: "2026-03-08 04:00:00", text: "resets Sun 2:30am"},
		{name: "a time that comes twice", local: newYork, now: "2026-11-01 04:00:00", text: "resets 1:30am", want: "2026-11-01 05:30:00"},
		{name: "the second one", local: newYork, now: "2026-11-01 05:45:00", text: "resets 1:30am", want: "2026-11-01 06:30:00"},

		{name: "no reset", now: "2026-12-17 10:00:00", text: "ask your admin"},
		{name: "no such zone", now: "2026-12-17 10:00:00", text: "resets 3:45pm (Mars/Base)"},
		{name: "no such date", now: "2026-12-17 10:00:00", text: "resets Feb 31 at 3pm"},
		{name: "no such hour", now: "2026-12-17 10:00:00", text: "resets 25:00"},
		{name: "no such weekday", now: "2026-12-17 10:00:00", text: "resets Moon 3pm"},
		{name: "weekday alone", now: "2026-12-17 10:00:00", text: "resets Mon"},
		{name: "a duration", now: "2026-12-17 10:00:00", text: "resets in 3 hours"},
		{name: "the last part is unreadable", now: "2026-12-17 10:00:00", text: "resets 3pm · your session limit resets soon"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local := tt.local
			if local == nil {
				local = time.UTC
			}

			var want time.Time
			if tt.want != "" {
				want = utc(tt.want)
			}

			assert.Equal(t, want, resetTime("You've hit your limit · "+tt.text, utc(tt.now), local))
		})
	}
}
