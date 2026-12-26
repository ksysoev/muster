package claude

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/ksysoev/muster/pkg/runtime/workfiles"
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

// readableSkill returns the path of the skill file at path for a session that can read whole directories only, and none of
// their links that lead elsewhere. The directory of the path returned holds nothing but the skill.
//
// That is the file itself when it is named SKILL.md, and so has a directory of its own, without such links and without a git
// directory. Any other file may be next to files that have nothing to do with it, which the session must not see. Then the
// skill is copied to the directory dest, which is made anew. A skill with the directory checkout in it is refused, see
// exposes.
func readableSkill(path, checkout, dest string) (string, error) {
	dir, name := resolvePath(filepath.Dir(path)), filepath.Base(path)
	whole := name == workfiles.SkillFile

	if whole {
		if exposes(dir, checkout) {
			return "", fmt.Errorf("%w: %s", errSkillExposes, path)
		}

		if selfContained(dir) {
			return filepath.Join(dir, name), nil
		}
	}

	if err := os.RemoveAll(dest); err != nil {
		return "", fmt.Errorf("failed to remove the skill of an earlier triage: %w", err)
	}

	if err := os.MkdirAll(dest, 0o700); err != nil {
		return "", fmt.Errorf("failed to make the directory for the triage skill: %w", err)
	}

	// The skill cannot do without its own file, unlike the others.
	if err := copyFile(filepath.Join(dir, name), filepath.Join(dest, name)); err != nil {
		return "", fmt.Errorf("failed to copy the triage skill: %w", err)
	}

	if whole {
		left := maxSkillEntries
		if err := copyDir(dir, dest, checkout, &left); err != nil {
			return "", err
		}
	}

	return filepath.Join(resolvePath(dest), name), nil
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

	for path := resolvePath(checkout); ; path = filepath.Dir(path) {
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

		leadsOut := err == nil && entry.Type()&fs.ModeSymlink != 0 && len(linkRule(dir, path)) > 0
		if seen > maxSkillEntries || leadsOut || filepath.Base(path) == gitDir {
			contained = false

			return fs.SkipAll
		}

		return nil
	})

	return contained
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
		if entry.Name() == gitDir || !isGone(to) {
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
		return copyFile(from, to)
	}

	if exposes(from, checkout) {
		return fmt.Errorf("%w: %s", errSkillExposes, from)
	}

	if err := os.Mkdir(to, 0o700); err != nil {
		return fmt.Errorf("failed to make the directory for the copy: %w", err)
	}

	return copyDir(from, to, checkout, left)
}

// copyFile copies the regular file at src, or the one that a link there leads to, to dest.
func copyFile(src, dest string) error {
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
