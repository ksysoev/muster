package workfiles

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// The errors for a triage skill that a session cannot be given.
var (
	errSkillFile    = errors.New("not a regular file of at most 1 MiB")
	errSkillTooMany = errors.New("the directory of the skill has more than 1000 files, put the skill in a directory of its own")
	errSkillExposes = errors.New("the triage session can read everything next to a SKILL.md and what links there lead to, " +
		"and that would be the checkout or another working tree: put the skill in a directory of its own")
)

// gitDir is the entry of a clone that holds its git directory, or says where that is.
const gitDir = ".git"

// maxSkillFiles is the most files and directories next to the SKILL.md of a skill.
const maxSkillFiles = 1000

// ReadableSkill returns the path of the skill file at path for a session that can read whole directories only, and none of
// their links that lead elsewhere. The directory of the path returned holds nothing but the skill. That is the file itself
// when it is named SKILL.md, and so has a directory of its own, without such links and without a git directory, and else
// the copy that CopySkill makes in dest, with the same errors.
func ReadableSkill(path, checkout, dest string) (string, error) {
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", fmt.Errorf("failed to find the skill: %w", err)
	}

	if filepath.Base(path) == SkillFile && !exposes(dir, checkout) && selfContained(dir) {
		return filepath.Join(dir, SkillFile), nil
	}

	return CopySkill(path, checkout, dest)
}

// CopySkill copies the skill whose file is at path to the directory dest, which is made anew, and returns the path of the
// file there without symbolic links. A file named SKILL.md has a directory of its own, which is copied with what its links
// lead to and without git directories. Any other file may be next to files that have nothing to do with it, so it is copied
// alone. It returns an error when the skill is too large, and for one with the directory checkout or a linked worktree in
// it, as what is copied is for a session whose answer is published.
func CopySkill(path, checkout, dest string) (string, error) {
	dir, name := filepath.Dir(path), filepath.Base(path)
	whole := name == SkillFile

	if whole && exposes(dir, checkout) {
		return "", fmt.Errorf("%w: %s", errSkillExposes, path)
	}

	if err := os.RemoveAll(dest); err != nil {
		return "", fmt.Errorf("failed to remove the skill of an earlier triage: %w", err)
	}

	if err := os.MkdirAll(dest, 0o700); err != nil {
		return "", fmt.Errorf("failed to make the directory for the triage skill: %w", err)
	}

	// The skill cannot do without its own file, unlike the others.
	if err := copySkillFile(path, filepath.Join(dest, name)); err != nil {
		return "", fmt.Errorf("failed to copy the triage skill: %w", err)
	}

	if whole {
		left := maxSkillFiles
		if err := copyDir(dir, dest, checkout, &left); err != nil {
			return "", err
		}
	}

	resolved, err := filepath.EvalSymlinks(dest)
	if err != nil {
		return "", fmt.Errorf("failed to resolve the directory for the triage skill: %w", err)
	}

	return filepath.Join(resolved, name), nil
}

// exposes reports whether a session that can read the directory dir sees files that nobody may see: those of the directory
// checkout, when dir is that or one above it, or of a linked worktree. Directories are compared as such and not by their
// paths, which may differ in case.
func exposes(dir, checkout string) bool {
	// In a linked worktree .git is a file with the path of <git directory>/worktrees/<name>.
	if data, err := os.ReadFile(filepath.Join(dir, gitDir)); err == nil &&
		filepath.Base(filepath.Dir(strings.TrimSpace(string(data)))) == "worktrees" {
		return true
	}

	info, err := os.Stat(dir)
	if err != nil {
		return false
	}

	if resolved, err := filepath.EvalSymlinks(checkout); err == nil {
		checkout = resolved
	}

	for path := checkout; ; path = filepath.Dir(path) {
		if other, err := os.Stat(path); err == nil && os.SameFile(info, other) {
			return true
		}

		if path == filepath.Dir(path) {
			return false
		}
	}
}

// selfContained reports whether a session can be given the skill directory dir as it is: there is no git directory in it,
// whose configuration may hold a token, and no link that leads out of it. It is false when dir is too large to tell.
func selfContained(dir string) bool {
	contained, seen := true, 0

	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		seen++

		if seen > maxSkillFiles || err == nil && entry.Type()&fs.ModeSymlink != 0 && leadsOut(dir, path) || filepath.Base(path) == gitDir {
			contained = false

			return fs.SkipAll
		}

		return nil
	})

	return contained
}

// leadsOut reports whether the link at path leads to something that is not in the directory dir, which has no links in its
// path. A link to nothing does not.
func leadsOut(dir, path string) bool {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}

	rel, err := filepath.Rel(dir, target)

	return err != nil || !filepath.IsLocal(rel)
}

// copyDir copies the files in src that are not in dest yet, at any depth, to dest, and what links lead to in place of the
// links, but no git directory. left is how many more files and directories may be copied. When there are more, as in a circle
// of links, it returns errSkillTooMany, and errSkillExposes when one of the directories exposes the directory checkout. The
// skill may do without a file that cannot be copied, so that is only logged.
func copyDir(src, dest, checkout string, left *int) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("failed to read the directory: %w", err)
	}

	for _, entry := range entries {
		from, to := filepath.Join(src, entry.Name()), filepath.Join(dest, entry.Name())
		if entry.Name() == gitDir || exists(to) {
			continue
		}

		if *left <= 0 {
			return fmt.Errorf("%w: %s", errSkillTooMany, src)
		}

		*left--

		err := copyEntry(from, to, checkout, left)
		if errors.Is(err, errSkillTooMany) || errors.Is(err, errSkillExposes) {
			return err
		}

		if err != nil {
			slog.Warn("Part of the triage skill not copied", slog.String("path", from), slog.Any("error", err))
		}
	}

	return nil
}

// copyEntry copies the file or directory from, or what a link there leads to, to the path to, for copyDir.
func copyEntry(from, to, checkout string, left *int) error {
	info, err := os.Stat(from)
	if err != nil {
		return fmt.Errorf("failed to find the file: %w", err)
	}

	if !info.IsDir() {
		return copySkillFile(from, to)
	}

	if exposes(from, checkout) {
		return fmt.Errorf("%w: %s", errSkillExposes, from)
	}

	if err := os.Mkdir(to, 0o700); err != nil {
		return fmt.Errorf("failed to make the directory for the copy: %w", err)
	}

	return copyDir(from, to, checkout, left)
}

// exists reports whether there is something at path, also a link to nothing.
func exists(path string) bool {
	_, err := os.Lstat(path)

	return err == nil
}

// copySkillFile copies the regular file at src, or the one that a link there leads to, to dest.
func copySkillFile(src, dest string) error {
	// The kind of the file comes first: opening a named pipe would wait for a writer.
	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("failed to find the file: %w", err)
	}

	if !info.Mode().IsRegular() || info.Size() > maxExportedFile {
		return fmt.Errorf("%w: %s", errSkillFile, src)
	}

	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("failed to open the file: %w", err)
	}

	defer func() { _ = in.Close() }()

	data, err := io.ReadAll(io.LimitReader(in, maxExportedFile))
	if err != nil {
		return fmt.Errorf("failed to read the file: %w", err)
	}

	if err := os.WriteFile(dest, data, 0o600); err != nil {
		return fmt.Errorf("failed to write the copy: %w", err)
	}

	return nil
}
