package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// builtInSkill is the value of a setting that chooses a skill for the one that muster brings.
const builtInSkill = "built-in"

// skillNamePattern matches a plain skill name, which is the name of a directory and what follows the "/" of its call.
var skillNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// isSkillPath reports whether value, a setting that chooses a skill, is the path of a file and not the name of an
// installed skill: it contains a path separator or ends in ".md".
func isSkillPath(value string) bool {
	return strings.ContainsRune(value, '/') || strings.ContainsRune(value, filepath.Separator) || strings.HasSuffix(value, ".md")
}

// skillSetting returns the value of the setting key that chooses a skill, given as raw: the name of an installed skill,
// or a path, made absolute from the current directory so that it means the same file wherever a run is resumed. It is
// empty for "built-in", the skill that muster brings, so an installed skill of that name can only be given by its path.
// It returns an error when raw is empty or neither a path nor a plain name. Whether the skill is there is not checked.
func skillSetting(key, raw string) (string, error) {
	value := strings.TrimSpace(raw)

	switch {
	case value == "":
		return "", fmt.Errorf("invalid %s: it is empty, give the name of an installed skill, the path of a file, or %s for the skill that "+
			"muster brings", key, builtInSkill)
	case value == builtInSkill:
		return "", nil
	case isSkillPath(value):
		path, err := absolutePath(value)
		if err != nil {
			return "", fmt.Errorf("invalid %s %q: %w", key, value, err)
		}

		return path, nil
	case !skillNamePattern.MatchString(value):
		return "", fmt.Errorf("invalid %s %q: a skill name has only letters, digits, '.', '_' and '-', and begins with a letter or "+
			"digit; a path contains a path separator or ends in .md", key, value)
	default:
		return value, nil
	}
}

// absolutePath returns path as an absolute one. A relative path is taken from the current directory without its symbolic
// links, as the checkout of a run is recorded, so that a file of the checkout is known as one.
func absolutePath(path string) (string, error) {
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}

	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to find the current directory: %w", err)
	}

	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", fmt.Errorf("failed to resolve the current directory: %w", err)
	}

	return filepath.Join(dir, path), nil
}

// chosenSkill returns the skill that value names, the setting key as skillSetting returns it. An empty value means the
// built-in skill, which install writes to disk. It returns an error that names the file when value is a path and there is
// no regular file that can be read. Whether an installed skill is there is for the agent to check.
func chosenSkill(key, value string, install func() (string, error)) (workfiles.Skill, error) {
	switch {
	case value == "":
		path, err := install()

		return workfiles.Skill{File: path}, err
	case isSkillPath(value):
		if err := checkSkillFile(value); err != nil {
			return workfiles.Skill{}, fmt.Errorf("invalid %s: %w", key, err)
		}

		return workfiles.Skill{File: value}, nil
	default:
		return workfiles.Skill{Name: value}, nil
	}
}

// preparedSkill returns the skill that value names for the setting key, see chosenSkill. install writes the built-in one
// below stateHome.
func preparedSkill(key, value, stateHome string, install func(stateHome string) (string, error)) (workfiles.Skill, error) {
	skill, err := chosenSkill(key, value, func() (string, error) { return install(stateHome) })
	if err != nil {
		return workfiles.Skill{}, fmt.Errorf("nothing was started: %w", err)
	}

	return skill, nil
}

// checkSkillFile returns an error that names path unless it is a regular file that can be read, or a link to one.
func checkSkillFile(path string) error {
	// The kind of the file comes first: opening a named pipe would wait for a writer.
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("failed to find the skill file: %w", err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file: give the path of the skill or prompt file itself", path)
	}

	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("failed to read the skill file: %w", err)
	}

	if err := f.Close(); err != nil {
		return fmt.Errorf("failed to read the skill file: %w", err)
	}

	return nil
}

// checkoutFile returns the path of a file in checkout, which has no symbolic links, without links in its directory, so
// that it is known as a file of the checkout when the run moves to another one. Any other value is returned as it is.
func checkoutFile(value, checkout string) string {
	if !isSkillPath(value) {
		return value
	}

	dir, err := filepath.EvalSymlinks(filepath.Dir(value))
	if err != nil {
		return value
	}

	resolved := filepath.Join(dir, filepath.Base(value))
	if rel, err := filepath.Rel(checkout, resolved); err != nil || !filepath.IsLocal(rel) {
		return value
	}

	return resolved
}

// resumeSkills settles the skills of cfg with run, the run as its log has it: the one of the next workers and the one of the
// triage. A started run goes on with the recorded one unless one is given now. movedFrom is the checkout that the run was
// moved from, empty when it was not. changes has a line for each skill that changes, for the caller to print once the run
// goes on.
func resumeSkills(cfg *runConfig, run *core.Run, movedFrom string) (changes string) {
	var lines []string

	for _, skill := range []struct {
		value         *string
		key, recorded string
		set           bool
	}{
		{key: keyImplementSkill, value: &cfg.ImplementSkill, set: cfg.ImplementSkillSet, recorded: run.Config.ImplementSkill},
		{key: keyTriageSkill, value: &cfg.TriageSkill, set: cfg.TriageSkillSet, recorded: run.Config.TriageSkill},
	} {
		given := checkoutFile(*skill.value, cfg.Checkout)
		if !run.Started {
			*skill.value = given

			continue
		}

		recorded := movedFile(skill.recorded, movedFrom, cfg.Checkout)
		if !skill.set {
			*skill.value = recorded

			continue
		}

		*skill.value = given
		lines = append(lines, skillChange(skill.key, recorded, given))
	}

	return strings.Join(lines, "")
}

// movedFile returns the path of a file in the checkout from as that file of the checkout to. Any other value, and any when
// from is empty, is returned as it is.
func movedFile(value, from, to string) string {
	if from == "" || !isSkillPath(value) {
		return value
	}

	if rel, err := filepath.Rel(from, value); err == nil && filepath.IsLocal(rel) {
		return filepath.Join(to, rel)
	}

	return value
}

// skillChange returns the line that says that the skill of the setting key changes from recorded to given, and nothing when
// they are the same.
func skillChange(key, recorded, given string) string {
	if given == recorded {
		return ""
	}

	return fmt.Sprintf("%s changes from %s to %s.\n", key, skillText(recorded), skillText(given))
}

// skillText describes the skill that value names, as skillSetting returns it: empty for the built-in one.
func skillText(value string) string {
	if value == "" {
		return "(built-in)"
	}

	return cleanText(value)
}
