package claude

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// loginWarning is how long before the login expires the user is warned. Workers stop when it does.
const loginWarning = 48 * time.Hour

// usageReminder is printed when a new run starts.
const usageReminder = "Reminder: all sessions and their subagents share your plan's 5-hour and weekly limits, see /usage in claude."

// Billing says who pays for the workers at the time now: how Claude Code is logged in and what would make the
// workers bill metered usage. It returns an error when the workers have neither a valid login nor an API key, and
// ctx.Err() when ctx is canceled.
func (r *Runtime) Billing(ctx context.Context, now time.Time) (core.Billing, error) {
	auth, err := r.Auth(ctx)
	keys := r.MeteredSources(auth)

	if ctx.Err() != nil {
		return core.Billing{}, ctx.Err()
	}

	return billing(auth, err, keys, now)
}

// billing decides what to tell the user about who pays for the workers, given the login auth, the error authErr of
// reading it, the places keys that make the workers bill metered usage, and the time now.
func billing(auth Auth, authErr error, keys []string, now time.Time) (core.Billing, error) {
	b := core.Billing{Reminder: usageReminder}

	switch {
	case authErr != nil:
		b.Warnings = append(b.Warnings, fmt.Sprintf("cannot check the Claude Code login: %v", authErr))
	case !auth.LoggedIn && len(keys) == 0:
		//nolint:staticcheck // ST1005: Claude Code is a name
		return core.Billing{}, errors.New("Claude Code is not logged in: run `claude auth login`")
	case !auth.LoggedIn || auth.LoginExpiresAt.IsZero():
	case !auth.LoginExpiresAt.After(now) && len(keys) == 0:
		return core.Billing{}, fmt.Errorf("the Claude Code login expired at %s: run `claude auth login`", formatTime(auth.LoginExpiresAt))
	case !auth.LoginExpiresAt.After(now):
		b.Warnings = append(b.Warnings,
			fmt.Sprintf("the Claude Code login expired at %s, run `claude auth login` to renew it", formatTime(auth.LoginExpiresAt)))
	case !auth.LoginExpiresAt.After(now.Add(loginWarning)):
		b.Warnings = append(b.Warnings,
			fmt.Sprintf("the Claude Code login expires at %s, run `claude auth login` to renew it: workers that use it stop then",
				formatTime(auth.LoginExpiresAt)))
	}

	if len(keys) > 0 {
		b.Warnings = append(b.Warnings, "the workers would bill metered usage instead of your subscription: "+strings.Join(keys, ", "))
		b.Metered = true
	}

	return b, nil
}

// formatTime formats t as RFC 3339 in UTC, to the second, as muster prints times.
func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
