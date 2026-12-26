package claude

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

const (
	// apiErrorUsageLimit is what a result has as api_error when a limit of the user's plan was reached.
	apiErrorUsageLimit = "usage_limit_reached"
	// limitRejected is the status of a rate_limit_event for a request that was refused.
	limitRejected = "rejected"
	// limitOverage is the type of the limit on usage beyond the plan, whose reset has a field of its own.
	limitOverage = "overage"
	// anyLimit is the name of a limit that Claude Code gives no name.
	anyLimit = "usage limit"
	// creditBalance and usageCredits are the names of credits that are used up.
	creditBalance = "credit balance"
	usageCredits  = "usage credits"
	// maxLimitName is the most characters of the name of a limit that are kept.
	maxLimitName = 60
	// maxReset is the longest until a reset that is believed. A number of another unit than seconds is far above it.
	maxReset = 366 * 24 * time.Hour
	// pastReset is how long ago a time of day may be to count as the reset that just was, and not as that of the next day:
	// messages leave out the seconds, clocks differ, and a session takes a while to fail.
	pastReset = 5 * time.Minute
)

var (
	// hitLimit matches the message for a limit of the plan or of an organization, from its beginning. A message of the API
	// that only mentions a limit, such as the one for a server that is busy, does not begin like this.
	hitLimit = regexp.MustCompile(`^You['’]ve hit your ((?:[^·.(\n]*? )?(?:limit|budget))\b`)
	// reachedLimit matches the message of a gateway for a spend limit, and the like. It names the kinds of limits, as Claude
	// Code also says that a rate limit or the limit of the context is reached.
	reachedLimit = regexp.MustCompile(`^(?:API Error: )?((?:[^·.(\n]*? )?(?:spend|usage|session|weekly|5-hour|Opus|Sonnet) limit) reached\b`)
	// exceededBudget matches the message of a gateway for a group's budget.
	exceededBudget = regexp.MustCompile(`^(?:API Error: )?This request exceeds your ([^·.(\n]*budget)\.`)
	// noBalance matches the message for an account without prepaid credits.
	noBalance = regexp.MustCompile(`^Credit balance (?:is )?too low\b`)
	// noCredits matches the message for a plan whose usage credits are used up.
	noCredits = regexp.MustCompile(`^You['’]re out of usage credits\b`)
	// windowReset matches the end of the message for a spend limit that says when a limit of the plan resets.
	windowReset = regexp.MustCompile(` · your [^·\n]*\blimit resets [^·\n]+$`)
	// resetsAt matches the reset in the last part of a message: the time, and the zone when it is in parentheses.
	resetsAt = regexp.MustCompile(`\bresets (?:on )?([^()]+?)(?: \(([^()]+)\))?[.)]*$`)
)

// rateLimitInfo is what a rate_limit_event of claude -p says about a limit.
type rateLimitInfo struct {
	Status          string `json:"status"`
	RateLimitType   string `json:"rateLimitType"`
	ResetsAt        int64  `json:"resetsAt"`
	OverageResetsAt int64  `json:"overageResetsAt"`
}

// reset returns when the limit resets, or the zero time when i does not say or that cannot be true at the time now.
func (i *rateLimitInfo) reset(now time.Time) time.Time {
	at := i.ResetsAt
	if i.RateLimitType == limitOverage {
		at = i.OverageResetsAt
	}

	if at <= 0 || at > now.Add(maxReset).Unix() {
		return time.Time{}
	}

	return time.Unix(at, 0).UTC()
}

// usageLimit returns the usage limit that the session of a failed at, or false when it failed for another reason. now is
// when the session ended, and local is the time zone of a time that names none.
func (a *answer) usageLimit(now time.Time, local *time.Location) (core.UsageLimit, bool) {
	name, limited := limitName(a.result.Result)
	if !limited && a.result.APIError != apiErrorUsageLimit {
		return core.UsageLimit{}, false
	}

	limit := core.UsageLimit{Name: name}
	if !limited {
		limit.Name = anyLimit
	}

	written := resetTime(a.result.Result, now, local)

	switch {
	case a.limit.RateLimitType == limitOverage && !written.IsZero() && windowReset.MatchString(a.result.Result):
		// The event has the reset of the spend limit, and there is access again before that.
		limit.ResetsAt = written
	case limit.Name == creditBalance || limit.Name == usageCredits:
		// Prepaid credits do not reset, whatever an event said about the plan.
		limit.ResetsAt = written
	default:
		limit.ResetsAt = a.limit.reset(now)
		if limit.ResetsAt.IsZero() {
			limit.ResetsAt = written
		}
	}

	return limit, true
}

// limitName returns the name of the usage limit that text, the message of a failed session, is about, or false when it is
// about something else.
func limitName(text string) (string, bool) {
	switch {
	case noBalance.MatchString(text):
		return creditBalance, true
	case noCredits.MatchString(text):
		return usageCredits, true
	}

	for _, message := range []*regexp.Regexp{hitLimit, reachedLimit, exceededBudget} {
		m := message.FindStringSubmatch(text)
		if m == nil {
			continue
		}

		if m[1] == "limit" {
			return anyLimit, true
		}

		if runes := []rune(m[1]); len(runes) > maxLimitName {
			return string(runes[:maxLimitName-1]) + "…", true
		}

		return m[1], true
	}

	return "", false
}

// resetTime returns when the limit that text is about resets, as the last part of text that names a reset says, or the
// zero time when there is none or it cannot be read. A time of day is the next one after now, in the zone that text names
// or else in local. A date without a time is midnight UTC.
func resetTime(text string, now time.Time, local *time.Location) time.Time {
	for _, part := range slices.Backward(strings.Split(text, " · ")) {
		m := resetsAt.FindStringSubmatch(strings.TrimSpace(part))
		if m == nil {
			if strings.Contains(part, "resets ") {
				return time.Time{}
			}

			continue
		}

		value, zone := m[1], m[2]
		if v, utc := strings.CutSuffix(value, " UTC"); utc && zone == "" {
			value, zone = v, "UTC"
		}

		w, ok := parseWallTime(value)
		if !ok {
			return time.Time{}
		}

		loc, ok := zoneOf(&w, zone, local)
		if !ok {
			return time.Time{}
		}

		return w.next(now, loc)
	}

	return time.Time{}
}

// zoneOf returns the time zone of w, for which a message names zone or nothing, or false when there is no such zone.
func zoneOf(w *wallTime, zone string, local *time.Location) (*time.Location, bool) {
	switch {
	case zone == "" && w.dateOnly:
		return time.UTC, true
	case zone == "":
		return local, true
	}

	loc, err := time.LoadLocation(zone)

	return loc, err == nil
}

// wallTime is a time as a message gives it: a time of day, with a weekday or a date or without.
type wallTime struct {
	// weekday is the day of the week, or nil.
	weekday *time.Weekday
	// at has the time of day and, when dated, the month and the day, and the year unless that is 0.
	at time.Time
	// dated is true when there is a date.
	dated bool
	// dateOnly is true when there is a date and no time of day.
	dateOnly bool
}

// parseWallTime reads value, such as "3:45pm", "Mon 12:00am", "Dec 31 at 2:52pm" or "2026-08-09 00:00".
func parseWallTime(value string) (wallTime, bool) {
	clocks := []string{"3:04pm", "3pm", "15:04"}

	var w wallTime

	clock := value
	if day, rest, found := strings.Cut(value, " "); found {
		if w.weekday = parseWeekday(day); w.weekday != nil {
			clock = rest
		}
	}

	for _, layout := range clocks {
		if at, err := time.Parse(layout, clock); err == nil {
			w.at = at

			return w, true
		}
	}

	if w.weekday != nil {
		return wallTime{}, false
	}

	for _, date := range []string{"Jan 2", "January 2", "Jan 2, 2006", "January 2, 2006", "2006-01-02"} {
		if at, err := time.Parse(date, value); err == nil {
			return wallTime{at: at, dated: true, dateOnly: true}, true
		}

		for _, layout := range clocks {
			for _, between := range []string{" at ", " "} {
				if at, err := time.Parse(date+between+layout, value); err == nil {
					return wallTime{at: at, dated: true}, true
				}
			}
		}
	}

	return wallTime{}, false
}

// parseWeekday returns the day of the week called name, in full or by its first three letters, or nil.
func parseWeekday(name string) *time.Weekday {
	for day := time.Sunday; day <= time.Saturday; day++ {
		if full := day.String(); name == full || name == full[:3] {
			return &day
		}
	}

	return nil
}

// next returns the next time at which a clock in loc shows w, or the zero time when there is none. One that is up to
// pastReset before now counts. A date with a year is returned also when it is past.
func (w *wallTime) next(now time.Time, loc *time.Location) time.Time {
	from := now.Add(-pastReset)
	today := from.In(loc)

	if w.dated {
		if w.at.Year() != 0 {
			return w.on(w.at.Year(), w.at.Month(), w.at.Day(), loc, from, true)
		}

		for year := today.Year(); year <= today.Year()+1; year++ {
			if at := w.on(year, w.at.Month(), w.at.Day(), loc, from, false); !at.IsZero() {
				return at
			}
		}

		return time.Time{}
	}

	days := 1
	if w.weekday != nil {
		days = 7
	}

	for i := 0; i <= days; i++ {
		// Noon is there on every day, whatever the clocks do at night.
		day := time.Date(today.Year(), today.Month(), today.Day()+i, 12, 0, 0, 0, loc)
		if w.weekday != nil && day.Weekday() != *w.weekday {
			continue
		}

		if at := w.on(day.Year(), day.Month(), day.Day(), loc, from, false); !at.IsZero() {
			return at
		}
	}

	return time.Time{}
}

// on returns when a clock in loc shows the time of day of w on a day, the first time that is not before from. When the
// clocks are set back it does so twice, and when they are set forward it may not do so at all: then, and when from is
// later and past is false, it returns the zero time.
func (w *wallTime) on(year int, month time.Month, day int, loc *time.Location, from time.Time, past bool) time.Time {
	guess := time.Date(year, month, day, w.at.Hour(), w.at.Minute(), 0, 0, loc)

	var last time.Time

	for _, shift := range []time.Duration{-time.Hour, 0, time.Hour} {
		at := guess.Add(shift)
		if at.Day() != day || at.Month() != month || at.Hour() != w.at.Hour() || at.Minute() != w.at.Minute() {
			continue
		}

		if !at.Before(from) {
			return at.UTC()
		}

		last = at.UTC()
	}

	if past {
		return last
	}

	return time.Time{}
}
