package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

func TestReadRules(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	writeFile(t, "x", base, "real", "SKILL.md")
	writeFile(t, "x", base, "store", "abc.md")
	writeFile(t, "x", base, "mine", "review.md")
	writeFile(t, "x", base, "store", "docs", "a.md")
	writeFile(t, "x", base, "each", "sub", "own.md")
	require.NoError(t, os.Symlink(filepath.Join(base, "real", "SKILL.md"), filepath.Join(base, "each", "SKILL.md")))
	require.NoError(t, os.Symlink(filepath.Join(base, "store", "abc.md"), filepath.Join(base, "each", "sub", "review.md")))
	require.NoError(t, os.Symlink(filepath.Join(base, "store", "docs"), filepath.Join(base, "each", "sub", "z")))
	require.NoError(t, os.Symlink("own.md", filepath.Join(base, "each", "sub", "inside.md")))
	require.NoError(t, os.Symlink(filepath.Join(base, "gone"), filepath.Join(base, "each", "sub", "dangling")))
	require.NoError(t, os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "link")))
	require.NoError(t, os.Symlink(filepath.Join(base, "store", "abc.md"), filepath.Join(base, "mine", "SKILL.md")))
	require.NoError(t, os.Symlink(filepath.Join(base, "store", "abc.md"), filepath.Join(base, "prompt.md")))

	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "skill directory", path: base + "/real/SKILL.md", want: "Read(/" + base + "/real/**)"},
		{name: "linked directory", path: base + "/link/SKILL.md", want: "Read(/" + base + "/link/**),Read(/" + base + "/real/**)"},
		{name: "linked skill file", path: base + "/mine/SKILL.md", want: "Read(/" + base + "/mine/**),Read(/" + base + "/store/abc.md)"},
		{
			name: "every file linked", path: base + "/each/SKILL.md",
			want: "Read(/" + base + "/each/**),Read(/" + base + "/real/SKILL.md),Read(/" + base + "/store/abc.md),Read(/" + base + "/store/docs/**)",
		},
		{name: "file alone", path: base + "/store/abc.md", want: "Read(/" + base + "/store/abc.md)"},
		{name: "linked file", path: base + "/prompt.md", want: "Read(/" + base + "/prompt.md),Read(/" + base + "/store/abc.md)"},
		{name: "pattern characters", path: "/gone/[a]*?/x.md", want: `Read(//gone/\[a\]\*\?/x.md)`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, readRules(tt.path))
		})
	}
}

// The user's skill is the one that Claude Code runs when the checkout has one of the same name.
func TestRuntime_skillPath(t *testing.T) {
	r, _ := newTestRuntime(t)
	r.skill = workfiles.Skill{Name: "my-skill"}
	assert.Empty(t, r.skillPath())

	writeFile(t, "x", r.dir, ".claude", "skills", "my-skill", "SKILL.md")
	assert.Equal(t, filepath.Join(r.dir, ".claude", "skills", "my-skill", "SKILL.md"), r.skillPath())

	writeFile(t, "x", r.configDir, "skills", "my-skill", "SKILL.md")
	assert.Equal(t, filepath.Join(r.configDir, "skills", "my-skill", "SKILL.md"), r.skillPath())
}
