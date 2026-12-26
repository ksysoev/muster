package claude

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// The errors for a triage skill that a session cannot be given.
var (
	errSkillFile    = errors.New("not a regular file of at most 1 MiB")
	errSkillTooMany = errors.New("the directory of the skill has more than 1000 files, put the skill in a directory of its own")
	errSkillExposes = errors.New("the triage session can read everything next to a SKILL.md, and next to this one is the checkout: " +
		"put the skill in a directory of its own")
)

// gitDir is the entry of a clone that holds its git directory, or says where that is.
const gitDir = ".git"

// readableSkill returns the path of the skill file at path for a session that can read whole directories only, and none of
// their links that lead elsewhere. The directory of the path returned holds nothing but the skill.
//
// That is the file itself when it is named SKILL.md, and so has a directory of its own, without such links and without a git
// directory. Any other file may be next to files that have nothing to do with it, which the session must not see. Then the
// skill is copied to the directory dest, which is made anew. A SKILL.md whose directory has the directory checkout in it is
// refused, as the session must not see that.
func readableSkill(path, checkout, dest string) (string, error) {
	dir, name := resolvePath(filepath.Dir(path)), filepath.Base(path)
	whole := name == workfiles.SkillFile

	if whole {
		if rel, err := filepath.Rel(dir, resolvePath(checkout)); err == nil && filepath.IsLocal(rel) {
			return "", fmt.Errorf("%w: %s", errSkillExposes, path)
		}

		if links, all := linkRules(dir); all && len(links) == 0 && isGone(filepath.Join(dir, gitDir)) {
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
		if err := copyDir(dir, dest, &left); err != nil {
			return "", err
		}
	}

	return filepath.Join(resolvePath(dest), name), nil
}

// copyDir copies the files in src that are not in dest yet, at any depth, to dest, and what links lead to in place of the
// links, but no git directory. left is how many more files and directories may be copied. When there are more, as in a circle
// of links, it returns errSkillTooMany. The skill may do without a file that cannot be copied, so that is only logged.
func copyDir(src, dest string, left *int) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		slog.Warn("Directory of the triage skill not copied", slog.String("path", src), slog.Any("error", err))

		return nil
	}

	for _, entry := range entries {
		if entry.Name() == gitDir {
			continue
		}

		if *left <= 0 {
			return fmt.Errorf("%w: %s", errSkillTooMany, src)
		}

		*left--

		from, to := filepath.Join(src, entry.Name()), filepath.Join(dest, entry.Name())
		if _, err := os.Lstat(to); err == nil {
			continue
		}

		info, err := os.Stat(from)

		switch {
		case err == nil && info.IsDir():
			if err = os.Mkdir(to, 0o700); err != nil {
				break
			}

			if err := copyDir(from, to, left); err != nil {
				return err
			}
		case err == nil:
			err = copyFile(from, to)
		}

		if err != nil {
			slog.Warn("File of the triage skill not copied", slog.String("path", from), slog.Any("error", err))
		}
	}

	return nil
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
