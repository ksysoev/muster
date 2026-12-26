package claude

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// ErrNoSkill is wrapped by the error of CheckSkill: Claude Code does not offer a skill to the workers.
var ErrNoSkill = errors.New("skill not found for Claude Code")

// skillRoots returns the directories where Claude Code finds skills, each in a directory named after it: the user's,
// which come first, and those of the checkout. Skills of plugins are not among them.
func (r *Runtime) skillRoots() []string {
	return []string{filepath.Join(r.configDir, "skills"), filepath.Join(r.dir, ".claude", "skills")}
}

// CheckSkill returns an error wrapping ErrNoSkill, which names the places it looked in, unless the skill called name is
// installed for the user or in the checkout. A session in a worktree finds a skill that is in the checkout only, too.
func (r *Runtime) CheckSkill(_ context.Context, name string) error {
	roots := r.skillRoots()
	for _, root := range roots {
		if workfiles.HasSkill(root, name) {
			return nil
		}
	}

	return fmt.Errorf("%w: there is no %s in %s", ErrNoSkill, filepath.Join(name, workfiles.SkillFile), strings.Join(roots, " or "))
}

// skillPath returns the path of the file of the skill that new workers follow, empty when it is not there.
func (r *Runtime) skillPath() string {
	if r.skill.Name == "" {
		return r.skill.File
	}

	for _, root := range r.skillRoots() {
		if workfiles.HasSkill(root, r.skill.Name) {
			return filepath.Join(root, r.skill.Name, workfiles.SkillFile)
		}
	}

	return ""
}

// readRules returns the permission rules, separated by commas, that let a worker read the skill whose file is at path
// without asking, in every permission mode: it is outside its worktree. A file named SKILL.md has a directory of its
// own, whose other files the rules cover too. Any other file may be next to files that have nothing to do with it, so
// the rules are for it alone. Claude Code wants a rule for the path as it is named and for what its links lead to.
func readRules(path string) string {
	paths := []string{path}
	if filepath.Base(path) == workfiles.SkillFile {
		paths = []string{filepath.Dir(path), path}
	}

	var rules []string

	for i, p := range paths {
		suffix := ""
		if i < len(paths)-1 {
			suffix = "/**"
		}

		for _, target := range []string{p, resolvePath(p)} {
			// The rule of a directory covers the file in it.
			covered := slices.ContainsFunc(rules, func(rule string) bool { return rule == readRule(filepath.Dir(target), "/**") })
			if rule := readRule(target, suffix); !covered && !slices.Contains(rules, rule) {
				rules = append(rules, rule)
			}
		}
	}

	return strings.Join(rules, ",")
}

// readRule returns the rule for reading path, followed by the pattern suffix. A path in a rule is absolute when it
// begins with two slashes, and it is a pattern, so the characters of path that mean something there are escaped.
func readRule(path, suffix string) string {
	escape := strings.NewReplacer("*", `\*`, "?", `\?`, "[", `\[`, "]", `\]`)

	return "Read(/" + escape.Replace(filepath.ToSlash(path)) + suffix + ")"
}
