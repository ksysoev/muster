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

// errSkillFile is wrapped by the error for a skill file that cannot be copied for a triage session.
var errSkillFile = errors.New("not a regular file of at most 1 MiB")

// readableSkill returns the path of the skill file at path for a session that can read whole directories only, and none of
// their links that lead elsewhere. The directory of the path returned holds nothing but the skill.
//
// That is the file itself when it is named SKILL.md, and so has a directory of its own, without such links. Any other file
// may be next to files that have nothing to do with it, which the session must not see. Then the skill is copied to
// the directory dest, which is made anew.
func readableSkill(path, dest string) (string, error) {
	dir, name := resolvePath(filepath.Dir(path)), filepath.Base(path)
	whole := name == workfiles.SkillFile

	if whole && len(linkRules(dir)) == 0 {
		return filepath.Join(dir, name), nil
	}

	if err := os.RemoveAll(dest); err != nil {
		return "", fmt.Errorf("failed to remove the skill of an earlier triage: %w", err)
	}

	if err := os.MkdirAll(dest, 0o700); err != nil {
		return "", fmt.Errorf("failed to make the directory for the triage skill: %w", err)
	}

	// The skill file comes first, so that the limit on the others never leaves it out.
	if err := copyFile(filepath.Join(dir, name), filepath.Join(dest, name)); err != nil {
		return "", fmt.Errorf("failed to copy the triage skill: %w", err)
	}

	if whole {
		left := maxSkillEntries
		copyDir(dir, dest, &left)
	}

	return filepath.Join(resolvePath(dest), name), nil
}

// copyDir copies the files in src that are not in dest yet, at any depth, to dest, and what links lead to in place of the
// links. left is how many more files and directories are copied, which also ends a circle of links. The skill may do
// without a file that cannot be copied, so that is only logged.
func copyDir(src, dest string, left *int) {
	entries, err := os.ReadDir(src)
	if err != nil {
		slog.Warn("Directory of the triage skill not copied", slog.String("path", src), slog.Any("error", err))

		return
	}

	for _, entry := range entries {
		if *left <= 0 {
			slog.Warn("Triage skill not copied as a whole, it has too many files", slog.String("path", src))

			return
		}

		*left--

		from, to := filepath.Join(src, entry.Name()), filepath.Join(dest, entry.Name())
		if _, err := os.Lstat(to); err == nil {
			continue
		}

		info, err := os.Stat(from)

		switch {
		case err == nil && info.IsDir():
			if err = os.Mkdir(to, 0o700); err == nil {
				copyDir(from, to, left)
			}
		case err == nil:
			err = copyFile(from, to)
		}

		if err != nil {
			slog.Warn("File of the triage skill not copied", slog.String("path", from), slog.Any("error", err))
		}
	}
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
