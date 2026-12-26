package workfiles

import (
	"os"
	"path/filepath"
	"strconv"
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

	writeFile(t, "cloned", base, "cloned", "SKILL.md")
	writeFile(t, "token", base, "cloned", "vendor", "rules", ".git", "config")
	writeFile(t, "rules", base, "cloned", "vendor", "rules", "x.md")

	checkout, dest := filepath.Join(base, "repo"), filepath.Join(base, "work", "skill")
	writeFile(t, "old", dest, "old.md")

	for path, want := range map[string]string{
		"whole/SKILL.md": filepath.Join(base, "whole", "SKILL.md"),
		"link/SKILL.md":  filepath.Join(base, "whole", "SKILL.md"),
	} {
		got, err := ReadableSkill(filepath.Join(base, path), checkout, dest)
		require.NoError(t, err)
		assert.Equal(t, want, got, "it is read where it is")
	}

	got, err := ReadableSkill(filepath.Join(base, "linked", "SKILL.md"), checkout, dest)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dest, "SKILL.md"), got)
	assert.Equal(t, "stored", readAll(t, got))
	assert.Equal(t, "guide", readAll(t, dest, "docs", "guide.md"))
	assert.Equal(t, "own", readAll(t, dest, "sub", "own.md"))
	assert.True(t, selfContained(dest), "no link is left")

	for _, name := range []string{"old.md", "private.md", "large.bin", "dangling"} {
		assert.NoFileExists(t, filepath.Join(dest, name))
	}

	got, err = ReadableSkill(filepath.Join(base, "store", "abc.md"), checkout, dest)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dest, "abc.md"), got)

	entries, err := os.ReadDir(dest)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "a file that is not named SKILL.md comes alone")

	got, err = ReadableSkill(filepath.Join(base, "cloned", "SKILL.md"), checkout, dest)
	require.NoError(t, err)
	assert.Equal(t, "cloned", readAll(t, got))
	assert.Equal(t, "rules", readAll(t, dest, "vendor", "rules", "x.md"))
	assert.NoDirExists(t, filepath.Join(dest, "vendor", "rules", ".git"), "it may hold a token")
}

func TestReadableSkill_Fails(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, strings.Repeat("x", maxExportedFile+1), dir, "large.md")
	writeFile(t, "x", dir, "x.md")

	_, err := ReadableSkill(filepath.Join(dir, "large.md"), dir+"/repo", filepath.Join(dir, "work"))
	require.ErrorIs(t, err, errSkillFile)

	_, err = ReadableSkill(dir, dir+"/repo", filepath.Join(dir, "work"))
	require.ErrorIs(t, err, errSkillFile)

	_, err = ReadableSkill(filepath.Join(dir, "gone.md"), dir+"/repo", filepath.Join(dir, "work"))
	require.ErrorIs(t, err, os.ErrNotExist)

	_, err = ReadableSkill(filepath.Join(dir, "x.md"), dir+"/repo", filepath.Join(dir, "x.md", "work"))
	require.Error(t, err, "no copy can be written")

	// Links that lead in circles, and more files than are looked at for links.
	writeFile(t, "x", dir, "circle", "SKILL.md")
	writeFile(t, "x", dir, "ring", "x.md")
	require.NoError(t, os.Symlink(filepath.Join(dir, "ring"), filepath.Join(dir, "ring", "B")))
	require.NoError(t, os.Symlink(filepath.Join(dir, "ring"), filepath.Join(dir, "ring", "C")))
	require.NoError(t, os.Symlink(filepath.Join(dir, "ring"), filepath.Join(dir, "circle", "A")))

	for i := range maxSkillFiles {
		writeFile(t, "", dir, "many", "a", strconv.Itoa(i))
	}

	require.NoError(t, os.Symlink(filepath.Join(dir, "x.md"), filepath.Join(dir, "many", "SKILL.md")))

	for _, name := range []string{"circle", "many"} {
		_, err = ReadableSkill(filepath.Join(dir, name, "SKILL.md"), dir+"/repo", t.TempDir())
		require.ErrorIs(t, err, errSkillTooMany, name)
	}

	// The checkout is next to the skill file, or below that.
	for _, checkout := range []string{"circle", "circle/deep/repo"} {
		_, err = ReadableSkill(filepath.Join(dir, "circle", "SKILL.md"), filepath.Join(dir, checkout), t.TempDir())
		require.ErrorIs(t, err, errSkillExposes, checkout)
	}
}

// The files of a checkout reach no session, however the skill comes by them.
func TestReadableSkill_Exposes(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	checkout := filepath.Join(base, "Src", "repo")
	writeFile(t, "x", checkout, "SKILL.md")
	writeFile(t, "x", checkout, "skills", "x", "SKILL.md")
	writeFile(t, "x", base, "Src", "SKILL.md")
	writeFile(t, "x", base, "worktree", "SKILL.md")
	writeFile(t, "gitdir: "+checkout+"/.git/worktrees/wt\n", base, "worktree", ".git")
	writeFile(t, "x", base, "submodule", "SKILL.md")
	writeFile(t, "gitdir: ../.git/modules/skill\n", base, "submodule", ".git")

	for name, target := range map[string]string{
		"linked": checkout, "above": filepath.Dir(checkout), "inside": filepath.Join(checkout, "skills"),
	} {
		writeFile(t, "x", base, name, "SKILL.md")
		require.NoError(t, os.Symlink(target, filepath.Join(base, name, "z")))
	}

	tests := map[string]bool{
		"Src/repo": true, "Src": true, "worktree": true, "linked": true, "above": true,
		"inside": false, "submodule": false, "Src/repo/skills/x": false,
	}

	// Where the file system ignores case, a path may be typed in another one.
	if _, err := os.Stat(filepath.Join(base, "src", "REPO")); err == nil {
		tests["src/REPO"] = true
	}

	for dir, exposed := range tests {
		_, err := ReadableSkill(filepath.Join(base, dir, "SKILL.md"), checkout, filepath.Join(t.TempDir(), "skill"))
		if exposed {
			require.ErrorIs(t, err, errSkillExposes, dir)
		} else {
			require.NoError(t, err, dir)
		}
	}
}

// A copy is made also of a skill that a session could read where it is.
func TestCopySkill(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	writeFile(t, "x", dir, "mine", "SKILL.md")
	writeFile(t, "guide", dir, "mine", "docs", "guide.md")

	got, err := CopySkill(filepath.Join(dir, "mine", "SKILL.md"), filepath.Join(dir, "repo"), filepath.Join(dir, "copy"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "copy", "SKILL.md"), got)
	assert.Equal(t, "guide", readAll(t, dir, "copy", "docs", "guide.md"))

	_, err = CopySkill(filepath.Join(dir, "mine", "SKILL.md"), filepath.Join(dir, "mine"), filepath.Join(dir, "copy"))
	require.ErrorIs(t, err, errSkillExposes)
}
