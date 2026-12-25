package claude

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHints(t *testing.T) {
	var h Hints

	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "attach", got: h.Attach("aaaa0001", "issue-7"), want: "claude attach aaaa0001"},
		{name: "remove", got: h.Remove("aaaa0001", "issue-7"), want: "claude rm aaaa0001"},
		{name: "sessions", got: h.Sessions(), want: "claude agents"},
		{name: "inspect sessions", got: h.InspectSessions(), want: "claude agents --json"},
		{name: "worktree", got: h.Worktree("issue-7"), want: ".claude/worktrees/issue-7"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.got)
		})
	}
}
