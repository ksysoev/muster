// Package skills holds the skills that muster brings for its workers and for triage, and writes them to disk, where an agent can read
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
	"strings"
)

const (
	// implementSkill is the name of the implementation skill.
	implementSkill = "implement-issue"
	// triageSkill is the name of the triage skill.
	triageSkill = "triage-issues"
)

// skillFile is the file of a skill that an agent is told to read. It names the others, which are next to it.
const skillFile = "SKILL.md"

// files holds each skill in a directory with the name of the skill.
//
//go:embed */*.md
var files embed.FS

// Skill describes a skill that muster brings.
type Skill struct {
	// Name is what the skill is called, also in its front matter.
	Name string
	// Description says on one line what the skill does and when to use it.
	Description string
}

// List returns the skills that muster brings, in the order of their names.
func List() ([]Skill, error) {
	entries, err := files.ReadDir(".")
	if err != nil {
		return nil, fmt.Errorf("failed to list the built-in skills: %w", err)
	}

	list := make([]Skill, 0, len(entries))

	for _, entry := range entries {
		data, err := files.ReadFile(entry.Name() + "/" + skillFile)
		if err != nil {
			return nil, fmt.Errorf("failed to read the built-in skill %s: %w", entry.Name(), err)
		}

		list = append(list, Skill{Name: entry.Name(), Description: description(string(data))})
	}

	return list, nil
}

// description returns the description in the front matter of a skill file, which is on one line. It is empty when there
// is none.
func description(text string) string {
	text, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return ""
	}

	frontMatter, _, _ := strings.Cut(text, "\n---\n")

	for line := range strings.Lines(frontMatter) {
		if value, ok := strings.CutPrefix(line, "description:"); ok {
			return strings.TrimSpace(value)
		}
	}

	return ""
}

// Export writes the skill called name to a new directory of that name in dir, and returns the path of its SKILL.md
// there. The files are those that muster writes for its own sessions. dir is made when it is missing.
//
// It returns an error, and writes nothing, when muster brings no skill of that name or when dir already has something
// of that name, whatever it is.
func Export(name, dir string) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}

	skill, err := fs.Sub(files, name)
	if err != nil {
		return "", fmt.Errorf("failed to read the built-in skill: %w", err)
	}

	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("failed to make the directory: %w", err)
	}

	target := filepath.Join(dir, name)

	// Mkdir fails on anything that is there, a link that leads nowhere too.
	err = os.Mkdir(target, 0o750)
	if errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("%s already exists and was not changed: remove it or choose another directory", target)
	}

	if err != nil {
		return "", fmt.Errorf("failed to make the directory: %w", err)
	}

	if err := writeFiles(skill, target); err != nil {
		// A part of a skill is of no use, and would be in the way of the next try.
		return "", errors.Join(fmt.Errorf("failed to write the skill to %s: %w", target, err), os.RemoveAll(target))
	}

	return filepath.Join(target, skillFile), nil
}

// checkName returns an error that lists the valid names when muster brings no skill called name.
func checkName(name string) error {
	list, err := List()
	if err != nil {
		return err
	}

	names := make([]string, 0, len(list))

	for _, skill := range list {
		if skill.Name == name {
			return nil
		}

		names = append(names, skill.Name)
	}

	return fmt.Errorf("unknown skill %q: must be one of %s", name, strings.Join(names, ", "))
}

// InstallImplement writes the implementation skill below stateHome, the base directory of muster's state, and returns
// the absolute path of its SKILL.md, see installSkill.
func InstallImplement(stateHome string) (string, error) {
	return installSkill(stateHome, implementSkill)
}

// InstallTriage writes the triage skill below stateHome like InstallImplement.
func InstallTriage(stateHome string) (string, error) { return installSkill(stateHome, triageSkill) }

// installSkill writes the skill called name below stateHome and returns the absolute path of its SKILL.md, without
// symbolic links. The other files of the skill are next to it.
//
// The directory is named after the content of the skill, so another version of muster writes another directory and
// never changes the files that a running worker reads. Files that are there already are left as they are, unless their
// content is another one: then they are replaced in one step. An error names the directory.
func installSkill(stateHome, name string) (string, error) {
	skill, err := fs.Sub(files, name)
	if err != nil {
		return "", fmt.Errorf("failed to read the built-in skill: %w", err)
	}

	hash, err := contentHash(skill)
	if err != nil {
		return "", err
	}

	dir := filepath.Join(stateHome, "muster", "skills", name+"-"+hash)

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

	if err := writeFiles(skill, dir); err != nil {
		return "", err
	}

	// Claude Code compares paths with their links resolved, so a permission for a path with a link in it has no effect.
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("failed to resolve the directory: %w", err)
	}

	return filepath.Join(resolved, skillFile), nil
}

// writeFiles writes the files of skill to the directory dir, which exists.
func writeFiles(skill fs.FS, dir string) error {
	return eachFile(skill, func(name string, data []byte) error {
		return ensureFile(filepath.Join(dir, name), data)
	})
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
