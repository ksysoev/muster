// Package skills holds the skills that muster brings for its workers and writes them to disk, where an agent can read
// them. A skill is plain Markdown that any agent can follow: what one agent only needs is said by its runtime.
package skills

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// implementDir is the directory of the implementation skill in files.
const implementDir = "implement"

// skillFile is the file of a skill that an agent is told to read. It names the others, which are next to it.
const skillFile = "SKILL.md"

//go:embed implement/*.md
var files embed.FS

// InstallImplement writes the implementation skill below stateHome, the base directory of muster's state, and returns
// the absolute path of its SKILL.md, without symbolic links. The other files of the skill are next to it.
//
// The directory is named after the content of the skill, so another version of muster writes another directory and
// never changes the files that a running worker reads. Files that are there already are left as they are, unless their
// content is another one: then they are replaced in one step. An error names the directory.
func InstallImplement(stateHome string) (string, error) {
	skill, err := fs.Sub(files, implementDir)
	if err != nil {
		return "", fmt.Errorf("failed to read the built-in skill: %w", err)
	}

	hash, err := contentHash(skill)
	if err != nil {
		return "", err
	}

	dir := filepath.Join(stateHome, "muster", "skills", implementDir+"-"+hash)

	path, err := install(skill, dir)
	if err != nil {
		return "", fmt.Errorf("failed to write the built-in skill to %s: %w", dir, err)
	}

	return path, nil
}

// contentHash returns the first 12 hex digits of a hash of the names and contents of the files in skill.
func contentHash(skill fs.FS) (string, error) {
	sum := sha256.New()

	err := eachFile(skill, func(name string, data []byte) error {
		_, err := fmt.Fprintf(sum, "%s\x00%d\x00%s", name, len(data), data)

		return err //nolint:wrapcheck // a hash never fails to take data
	})
	if err != nil {
		return "", err
	}

	return hex.EncodeToString(sum.Sum(nil))[:12], nil
}

// install writes the files of skill to dir and returns the path of its skillFile.
func install(skill fs.FS, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("failed to make the directory: %w", err)
	}

	err := eachFile(skill, func(name string, data []byte) error {
		return ensureFile(filepath.Join(dir, name), data)
	})
	if err != nil {
		return "", err
	}

	// Claude Code compares paths with their links resolved, so a permission for a path with a link in it has no effect.
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("failed to resolve the directory: %w", err)
	}

	return filepath.Join(resolved, skillFile), nil
}

// eachFile calls do with the name and content of every file in skill, in the order of their names.
func eachFile(skill fs.FS, do func(name string, data []byte) error) error {
	entries, err := fs.ReadDir(skill, ".")
	if err != nil {
		return fmt.Errorf("failed to list the built-in skill: %w", err)
	}

	for _, entry := range entries {
		data, err := fs.ReadFile(skill, entry.Name())
		if err != nil {
			return fmt.Errorf("failed to read %s of the built-in skill: %w", entry.Name(), err)
		}

		if err := do(entry.Name(), data); err != nil {
			return err
		}
	}

	return nil
}

// ensureFile makes data the content of the file at path. A reader sees the file as it was or as it is then, never a
// part of it: a file with other content is replaced by a rename.
func ensureFile(path string, data []byte) (err error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return fmt.Errorf("failed to make a temporary file: %w", err)
	}

	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()

	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return fmt.Errorf("failed to write %s: %w", filepath.Base(path), err)
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("failed to replace %s: %w", filepath.Base(path), err)
	}

	return nil
}
