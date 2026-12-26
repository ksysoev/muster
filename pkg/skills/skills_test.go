package skills

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInstallImplement(t *testing.T) {
	home := t.TempDir()

	path, err := InstallImplement(home)
	require.NoError(t, err)

	assert.True(t, filepath.IsAbs(path))
	assert.Equal(t, "SKILL.md", filepath.Base(path))

	dir := filepath.Dir(path)
	assert.Regexp(t, `^implement-[0-9a-f]{12}$`, filepath.Base(dir))

	entries, err := files.ReadDir(implementDir)
	require.NoError(t, err)
	require.Len(t, entries, 3)

	for _, entry := range entries {
		want, err := files.ReadFile(implementDir + "/" + entry.Name())
		require.NoError(t, err)

		got, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, err)
		assert.Equal(t, string(want), string(got))
	}

	// The second install changes nothing but a file that is damaged.
	helper := filepath.Join(dir, "manual-testing.md")
	before, err := os.Stat(helper)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("cut sh"), 0o600))

	again, err := InstallImplement(home)
	require.NoError(t, err)
	assert.Equal(t, path, again)

	after, err := os.Stat(helper)
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after), "an intact file is not replaced")

	want, err := files.ReadFile(implementDir + "/SKILL.md")
	require.NoError(t, err)

	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))

	left, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, left, len(entries), "no temporary file is left")
}

// Claude Code gives no access through a path with a symbolic link in it.
func TestInstallImplement_ResolvesLinks(t *testing.T) {
	target, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(target, link))

	path, err := InstallImplement(link)

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(target, "muster", "skills"), filepath.Dir(filepath.Dir(path)))
}

func TestInstallImplement_CannotWrite(t *testing.T) {
	t.Run("a file is in the way of the directory", func(t *testing.T) {
		home := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(home, "muster"), nil, 0o600))

		_, err := InstallImplement(home)

		require.ErrorContains(t, err, "failed to write the built-in skill to "+filepath.Join(home, "muster", "skills", "implement-"))
	})

	t.Run("a directory is in the way of a file", func(t *testing.T) {
		home := t.TempDir()

		path, err := InstallImplement(home)
		require.NoError(t, err)
		require.NoError(t, os.Remove(path))
		require.NoError(t, os.MkdirAll(filepath.Join(path, "x"), 0o750))

		_, err = InstallImplement(home)

		require.ErrorContains(t, err, "failed to write the built-in skill to "+filepath.Join(home, "muster", "skills", "implement-"))

		left, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".tmp-*"))
		require.NoError(t, err)
		assert.Empty(t, left, "no temporary file is left")
	})
}

// Another version of a skill gets another directory, so the files that a worker reads never change.
func TestContentHash(t *testing.T) {
	file := func(data string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(data)} }
	base := fstest.MapFS{"SKILL.md": file("a"), "more.md": file("b")}

	want, err := contentHash(base)
	require.NoError(t, err)

	tests := []struct {
		skill fstest.MapFS
		name  string
		same  bool
	}{
		{name: "same content", skill: fstest.MapFS{"more.md": file("b"), "SKILL.md": file("a")}, same: true},
		{name: "changed skill", skill: fstest.MapFS{"SKILL.md": file("a2"), "more.md": file("b")}},
		{name: "changed helper", skill: fstest.MapFS{"SKILL.md": file("a"), "more.md": file("b2")}},
		{name: "renamed helper", skill: fstest.MapFS{"SKILL.md": file("a"), "less.md": file("b")}},
		{name: "added file", skill: fstest.MapFS{"SKILL.md": file("a"), "more.md": file("b"), "x.md": file("")}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := contentHash(tt.skill)

			require.NoError(t, err)
			assert.Equal(t, tt.same, want == got)
		})
	}
}
