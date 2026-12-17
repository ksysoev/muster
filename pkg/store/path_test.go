package store

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStateHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	tests := []struct {
		name string
		xdg  string
		want string
	}{
		{name: "absolute", xdg: "/var/state", want: "/var/state"},
		{name: "unset", xdg: "", want: filepath.Join(home, ".local", "state")},
		{name: "relative is ignored", xdg: "state", want: filepath.Join(home, ".local", "state")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", tt.xdg)

			got, err := StateHome()

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRunDir_Format(t *testing.T) {
	tests := []struct {
		name      string
		repo      string
		milestone string
		want      string
	}{
		{name: "repo only", repo: "ksysoev/muster", want: `^/s/muster/ksysoev-muster-[0-9a-f]{8}$`},
		{
			name: "with milestone", repo: "ksysoev/muster", milestone: "Muster: 1 - Local orchestrator",
			want: `^/s/muster/ksysoev-muster-muster-1-local-orchestrator-[0-9a-f]{8}$`,
		},
		{name: "milestone without letters", repo: "o/r", milestone: "!!!", want: `^/s/muster/o-r-[0-9a-f]{8}$`},
		{name: "dots and underscores", repo: "My_Org/my.repo", want: `^/s/muster/my-org-my-repo-[0-9a-f]{8}$`},
		{
			name: "long milestone is cut", repo: "o/r", milestone: strings.Repeat("a", 300),
			want: `^/s/muster/o-r-a{64}-[0-9a-f]{8}$`,
		},
		{
			name: "cut does not end in a dash", repo: "o/r", milestone: strings.Repeat("a", 63) + " b",
			want: `^/s/muster/o-r-a{63}-[0-9a-f]{8}$`,
		},
		{
			name: "long repo and milestone", repo: strings.Repeat("o", 100) + "/" + strings.Repeat("r", 100),
			milestone: strings.Repeat("Milestone ", 100), want: `^/s/muster/o{64}-(milestone-){6}mile-[0-9a-f]{8}$`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := RunDir("/s", tt.repo, tt.milestone)

			assert.Regexp(t, tt.want, dir)
			assert.LessOrEqual(t, len(filepath.Base(dir)), 255)
		})
	}
}

func TestRunDir_SameRun(t *testing.T) {
	tests := []struct {
		name              string
		repoA, milestoneA string
		repoB, milestoneB string
	}{
		{name: "identical", repoA: "o/r", milestoneA: "v1", repoB: "o/r", milestoneB: "v1"},
		{name: "repo case", repoA: "KSysoev/Muster", milestoneA: "v1", repoB: "ksysoev/muster", milestoneB: "v1"},
		{name: "milestone spaces", repoA: "o/r", milestoneA: " v1 ", repoB: "o/r", milestoneB: "v1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, RunDir("/s", tt.repoA, tt.milestoneA), RunDir("/s", tt.repoB, tt.milestoneB))
		})
	}
}

func TestRunDir_DifferentRuns(t *testing.T) {
	tests := []struct {
		name              string
		repoA, milestoneA string
		repoB, milestoneB string
	}{
		{name: "slug collision in repo", repoA: "a-b/c", repoB: "a/b-c"},
		{name: "slug collision in milestone", repoA: "o/r", milestoneA: "v1.0", repoB: "o/r", milestoneB: "v1-0"},
		{name: "milestone case", repoA: "o/r", milestoneA: "V1", repoB: "o/r", milestoneB: "v1"},
		{name: "no milestone vs milestone", repoA: "o/r", repoB: "o/r", milestoneB: "v1"},
		{name: "milestone in repo", repoA: "o/r-v1", repoB: "o/r", milestoneB: "v1"},
		{name: "other repo", repoA: "o/r", repoB: "o/s"},
		{
			name: "milestones that differ after the cut", repoA: "o/r", milestoneA: strings.Repeat("a", 100) + "1",
			repoB: "o/r", milestoneB: strings.Repeat("a", 100) + "2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.NotEqual(t, RunDir("/s", tt.repoA, tt.milestoneA), RunDir("/s", tt.repoB, tt.milestoneB))
		})
	}
}
