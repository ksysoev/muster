package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
	"github.com/ksysoev/muster/pkg/skills"
)

// skillNamePattern matches a plain skill name, which is the name of a directory and what follows the "/" of its call.
var skillNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// isSkillPath reports whether value, a setting that chooses a skill, is the path of a file and not the name of an
// installed skill: it contains a path separator or ends in ".md".
func isSkillPath(value string) bool {
	return strings.ContainsRune(value, '/') || strings.ContainsRune(value, filepath.Separator) || strings.HasSuffix(value, ".md")
}

// skillSetting returns the value of the setting key that chooses a skill, given as raw: the name of an installed skill,
// or a path, made absolute from the current directory so that it means the same file wherever a run is resumed. It
// returns an error when raw is empty or neither a path nor a plain name. Whether the skill is there is not checked.
func skillSetting(key, raw string) (string, error) {
	value := strings.TrimSpace(raw)

	switch {
	case value == "":
		return "", fmt.Errorf("invalid %s: it is empty, give the name of an installed skill or the path of a file", key)
	case isSkillPath(value):
		path, err := filepath.Abs(value)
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

// chosenSkill returns the skill that value names, the setting key as skillSetting returns it. An empty value means the
// built-in skill, which install writes to disk. It returns an error that names the file when value is a path and there is
// no regular file that can be read. Whether an installed skill is there is for the agent to check.
func chosenSkill(key, value string, install func() (string, error)) (workfiles.Skill, error) {
	switch {
	case value == "":
		path, err := install()

		return workfiles.Skill{File: path}, err
	case isSkillPath(value):
		path, err := skillFile(value)
		if err != nil {
			return workfiles.Skill{}, fmt.Errorf("invalid %s: %w", key, err)
		}

		return workfiles.Skill{File: path}, nil
	default:
		return workfiles.Skill{Name: value}, nil
	}
}

// implementSkill returns the skill that new workers follow, see chosenSkill. The built-in one is written below stateHome.
func implementSkill(value, stateHome string) (workfiles.Skill, error) {
	skill, err := chosenSkill(keyImplementSkill, value, func() (string, error) { return skills.InstallImplement(stateHome) })
	if err != nil {
		return workfiles.Skill{}, fmt.Errorf("nothing was started: %w", err)
	}

	return skill, nil
}

// skillFile returns path without symbolic links, which Claude Code needs in a permission rule. It returns an error that
// names path unless it is a regular file that can be read.
func skillFile(path string) (string, error) {
	// The kind of the file comes first: opening a named pipe would wait for a writer.
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("failed to find the skill file: %w", err)
	}

	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file: give the path of the skill or prompt file itself", path)
	}

	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("failed to read the skill file: %w", err)
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err := errors.Join(err, f.Close()); err != nil {
		return "", fmt.Errorf("failed to read the skill file %s: %w", path, err)
	}

	return resolved, nil
}

// resumedSkill returns the skill that the run's next workers follow, given the run as its log has it. A new run uses
// cfg.ImplementSkill. A started run keeps the skill that its log records, unless one is given now. change is the line that
// says that the skill changes, for the caller to print once the run goes on, and empty when it does not.
func resumedSkill(cfg *runConfig, run *core.Run) (skill, change string) {
	// A skill that is given is never empty.
	given, recorded := cfg.ImplementSkill, run.Config.ImplementSkill

	switch {
	case !run.Started || given == recorded:
		return given, ""
	case given == "":
		return recorded, ""
	default:
		return given, fmt.Sprintf("%s changes from %s to %s.\n", keyImplementSkill, skillText(recorded), skillText(given))
	}
}

// skillText describes the skill that value names, as skillSetting returns it: empty for the built-in one.
func skillText(value string) string {
	if value == "" {
		return "(built-in)"
	}

	return cleanText(value)
}
