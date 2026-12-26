package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadableSkill(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	link := func(target string, elem ...string) {
		require.NoError(t, os.Symlink(target, filepath.Join(append([]string{base}, elem...)...)))
	}

	writeFile(t, "whole", base, "whole", "SKILL.md")
	link("SKILL.md", "whole", "inside.md")
	link(filepath.Join(base, "whole"), "link")

	writeFile(t, "stored", base, "store", "abc.md")
	writeFile(t, "guide", base, "store", "docs", "guide.md")
	writeFile(t, "private", base, "store", "private.md")
	writeFile(t, "own", base, "linked", "sub", "own.md")
	writeFile(t, strings.Repeat("x", maxExportedFile+1), base, "linked", "large.bin")
	link(filepath.Join(base, "store", "abc.md"), "linked", "SKILL.md")
	link(filepath.Join(base, "store", "docs"), "linked", "docs")
	link(filepath.Join(base, "gone"), "linked", "dangling")

	// A circle, which comes before the skill file in the directory.
	writeFile(t, "circle", base, "circle", "SKILL.md")
	link(filepath.Join(base, "store", "docs"), "circle", "Z")
	link(filepath.Join(base, "circle"), "circle", "A")

	dest := filepath.Join(base, "work", "skill")
	writeFile(t, "old", dest, "old.md")

	for path, want := range map[string]string{
		"whole/SKILL.md": filepath.Join(base, "whole", "SKILL.md"),
		"link/SKILL.md":  filepath.Join(base, "whole", "SKILL.md"),
	} {
		got, err := readableSkill(filepath.Join(base, path), dest)
		require.NoError(t, err)
		assert.Equal(t, want, got, "it is read where it is")
	}

	got, err := readableSkill(filepath.Join(base, "linked", "SKILL.md"), dest)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dest, "SKILL.md"), got)
	assert.Equal(t, "stored", readAll(t, got))
	assert.Equal(t, "guide", readAll(t, dest, "docs", "guide.md"))
	assert.Equal(t, "own", readAll(t, dest, "sub", "own.md"))
	assert.Empty(t, linkRules(dest), "no link is left")

	for _, name := range []string{"old.md", "private.md", "large.bin", "dangling"} {
		assert.NoFileExists(t, filepath.Join(dest, name))
	}

	got, err = readableSkill(filepath.Join(base, "store", "abc.md"), dest)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dest, "abc.md"), got)

	entries, err := os.ReadDir(dest)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "a file that is not named SKILL.md comes alone")

	got, err = readableSkill(filepath.Join(base, "circle", "SKILL.md"), dest)
	require.NoError(t, err, "a circle of links ends")
	assert.Equal(t, "circle", readAll(t, got))
}

func TestReadableSkill_Fails(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, strings.Repeat("x", maxExportedFile+1), dir, "large.md")
	writeFile(t, "x", dir, "x.md")

	_, err := readableSkill(filepath.Join(dir, "large.md"), filepath.Join(dir, "work"))
	require.ErrorIs(t, err, errSkillFile)

	_, err = readableSkill(dir, filepath.Join(dir, "work"))
	require.ErrorIs(t, err, errSkillFile)

	_, err = readableSkill(filepath.Join(dir, "gone.md"), filepath.Join(dir, "work"))
	require.ErrorIs(t, err, os.ErrNotExist)

	_, err = readableSkill(filepath.Join(dir, "x.md"), filepath.Join(dir, "x.md", "work"))
	require.Error(t, err, "no copy can be written")
}
