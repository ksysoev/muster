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
	assert.Regexp(t, `^implement-issue-[0-9a-f]{12}$`, filepath.Base(dir))

	entries, err := files.ReadDir(implementSkill)
	require.NoError(t, err)
	require.Len(t, entries, 3)

	for _, entry := range entries {
		want, err := files.ReadFile(implementSkill + "/" + entry.Name())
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

	want, err := files.ReadFile(implementSkill + "/SKILL.md")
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

		require.ErrorContains(t, err, "failed to write the built-in skill to "+filepath.Join(home, "muster", "skills", "implement-issue-"))
	})

	t.Run("a directory is in the way of a file", func(t *testing.T) {
		home := t.TempDir()

		path, err := InstallImplement(home)
		require.NoError(t, err)
		require.NoError(t, os.Remove(path))
		require.NoError(t, os.MkdirAll(filepath.Join(path, "x"), 0o750))

		_, err = InstallImplement(home)

		require.ErrorContains(t, err, "failed to write the built-in skill to "+filepath.Join(home, "muster", "skills", "implement-issue-"))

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

func TestList(t *testing.T) {
	list, err := List()
	require.NoError(t, err)

	dirs, err := files.ReadDir(".")
	require.NoError(t, err)
	require.Len(t, list, len(dirs))

	names := make([]string, 0, len(list))

	for _, skill := range list {
		names = append(names, skill.Name)

		assert.NotEmpty(t, skill.Description, skill.Name)
		assert.NotContains(t, skill.Description, "\n", skill.Name)
	}

	assert.Contains(t, names, implementSkill)
}

func TestDescription(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "front matter", text: "---\nname: x\ndescription: Does it.\n---\n# X\n", want: "Does it."},
		{name: "none in the front matter", text: "---\nname: x\n---\ndescription: no\n"},
		{name: "no front matter", text: "# X\n\ndescription: no\n"},
		{name: "empty file"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, description(tt.text))
		})
	}
}

// readDir returns the content of each file in dir by its name.
func readDir(t *testing.T, dir string) map[string]string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	content := map[string]string{}

	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, err)

		content[entry.Name()] = string(data)
	}

	return content
}

// The user gets what a worker gets.
func TestExport(t *testing.T) {
	installed, err := InstallImplement(t.TempDir())
	require.NoError(t, err)

	dir := filepath.Join(t.TempDir(), "missing", "skills")

	path, err := Export(implementSkill, dir)

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "implement-issue", "SKILL.md"), path)
	assert.Equal(t, readDir(t, filepath.Dir(installed)), readDir(t, filepath.Dir(path)))
}

func TestExport_Exists(t *testing.T) {
	tests := []struct {
		make func(t *testing.T, target string)
		name string
	}{
		{name: "directory", make: func(t *testing.T, target string) {
			t.Helper()
			require.NoError(t, os.Mkdir(target, 0o750))
		}},
		{name: "file", make: func(t *testing.T, target string) {
			t.Helper()
			require.NoError(t, os.WriteFile(target, []byte("mine"), 0o600))
		}},
		{name: "link that leads nowhere", make: func(t *testing.T, target string) {
			t.Helper()
			require.NoError(t, os.Symlink(target+"-gone", target))
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, implementSkill)
			tt.make(t, target)

			before, err := os.Lstat(target)
			require.NoError(t, err)

			_, err = Export(implementSkill, dir)

			require.EqualError(t, err, target+" already exists and was not changed: remove it or choose another directory")

			after, err := os.Lstat(target)
			require.NoError(t, err)
			assert.Equal(t, before, after)

			left, err := os.ReadDir(dir)
			require.NoError(t, err)
			assert.Len(t, left, 1)
		})
	}
}

func TestExport_UnknownName(t *testing.T) {
	for _, name := range []string{"nope", "", ".", "../skills", "implement-issue/SKILL.md"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "skills")

			_, err := Export(name, dir)

			require.ErrorContains(t, err, "unknown skill ")
			require.ErrorContains(t, err, "must be one of implement-issue")
			assert.NoDirExists(t, dir)
		})
	}
}

func TestExport_CannotWrite(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))

	_, err := Export(implementSkill, file)

	require.ErrorContains(t, err, "failed to make the directory: ")
}
