package claude

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// ErrNoSkill is wrapped by the error of CheckSkill: Claude Code does not offer a skill to the workers.
var ErrNoSkill = errors.New("skill not found for Claude Code")

// skillRoots returns the directories where Claude Code finds skills, each in a directory named after it: the user's in
// configDir, which come first, and those of the checkout dir. Skills of plugins are not among them.
func skillRoots(configDir, dir string) []string {
	return []string{filepath.Join(configDir, "skills"), filepath.Join(dir, ".claude", "skills")}
}

// skillFile returns the path of the file of skill, empty when it is the name of a skill that is in none of roots.
func skillFile(skill workfiles.Skill, roots []string) string {
	if skill.Name == "" {
		return skill.File
	}

	for _, root := range roots {
		if workfiles.HasSkill(root, skill.Name) {
			return filepath.Join(root, skill.Name, workfiles.SkillFile)
		}
	}

	return ""
}

// noSkillError returns the error, wrapping ErrNoSkill, for a skill called name that is in none of roots.
func noSkillError(name string, roots []string) error {
	return fmt.Errorf("%w: there is no %s in %s", ErrNoSkill, filepath.Join(name, workfiles.SkillFile), strings.Join(roots, " or "))
}

// CheckSkill returns an error wrapping ErrNoSkill, which names the places it looked in, unless the skill called name is
// installed for the user or in the checkout. A session in a worktree finds a skill that is in the checkout only, too.
func (r *Runtime) CheckSkill(_ context.Context, name string) error {
	roots := skillRoots(r.configDir, r.dir)
	if skillFile(workfiles.Skill{Name: name}, roots) == "" {
		return noSkillError(name, roots)
	}

	return nil
}

// skillPath returns the path of the file of the skill that new workers follow, empty when it is not there.
func (r *Runtime) skillPath() string { return skillFile(r.skill, skillRoots(r.configDir, r.dir)) }

// maxSkillEntries limits how many files and directories of a skill are looked at for links.
const maxSkillEntries = 1000

// readRules returns the permission rules, separated by commas, that let a worker read the skill whose file is at path
// without asking, in every permission mode: it is outside its worktree. A file named SKILL.md has a directory of its
// own, whose other files the rules cover too. Any other file may be next to files that have nothing to do with it, so
// the rules are for it alone. Claude Code wants a rule for the path as it is named and for what its links lead to.
func readRules(path string) string {
	rules := []string{readRule(path, ""), readRule(resolvePath(path), "")}

	if filepath.Base(path) == workfiles.SkillFile {
		dir := filepath.Dir(path)
		links, _ := linkRules(resolvePath(dir))
		rules = append([]string{readRule(dir, "/**"), readRule(resolvePath(dir), "/**")}, links...)
	}

	var unique []string

	for _, rule := range rules {
		if !slices.Contains(unique, rule) {
			unique = append(unique, rule)
		}
	}

	return strings.Join(unique, ",")
}

// linkRules returns the rules for what the links in the skill directory dir lead to outside it, as when a dotfiles
// manager links every file of a skill. What cannot be read is skipped: the worker has to ask for it. whole is false when
// dir has more than maxSkillEntries files and directories, so that not all were looked at.
func linkRules(dir string) (rules []string, whole bool) {
	seen := 0

	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		seen++
		if seen > maxSkillEntries {
			return fs.SkipAll
		}

		if err == nil && entry.Type()&fs.ModeSymlink != 0 {
			rules = append(rules, linkRule(dir, path)...)
		}

		return nil
	})

	return rules, seen <= maxSkillEntries
}

// linkRule returns the rule for what the link at path leads to, or none when that is in the directory dir or is not there.
func linkRule(dir, path string) []string {
	target := resolvePath(path)
	if rel, err := filepath.Rel(dir, target); err == nil && filepath.IsLocal(rel) {
		return nil
	}

	info, err := os.Stat(target)

	switch {
	case err != nil:
		return nil
	case info.IsDir():
		return []string{readRule(target, "/**")}
	default:
		return []string{readRule(target, "")}
	}
}

// readRule returns the rule for reading path, followed by the pattern suffix. A path in a rule is absolute when it
// begins with two slashes, and it is a pattern, so the characters of path that mean something there are escaped.
func readRule(path, suffix string) string {
	escape := strings.NewReplacer("*", `\*`, "?", `\?`, "[", `\[`, "]", `\]`)

	return "Read(/" + escape.Replace(filepath.ToSlash(path)) + suffix + ")"
}
