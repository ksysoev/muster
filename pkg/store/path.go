package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// File names inside a run directory.
const (
	// LogFile is the name of the event log.
	LogFile = "events.jsonl"
	// LockFile is the name of the file that guards the log against a second writer. It holds the writer's PID.
	LockFile = "lock"
)

// maxSlugLen is the most bytes a slug in a run directory name may have. With two slugs, the dashes and the hash the
// name stays well under the 255-byte limit of common file systems.
const maxSlugLen = 64

// StateHome returns the base directory for muster's state: $XDG_STATE_HOME when it is set to an absolute path,
// otherwise ~/.local/state, as the XDG Base Directory specification says.
// It returns an error if the home directory cannot be determined.
func StateHome() (string, error) {
	if dir := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(dir) {
		return dir, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to find the state directory: %w", err)
	}

	return filepath.Join(home, ".local", "state"), nil
}

// RunDir returns the directory of the run of repo ("owner/repo") limited to milestone (empty for none), under
// stateHome: stateHome/muster/<slug(repo)>[-<slug(milestone)>]-<hash8>.
//
// The slugs keep the name readable; each is cut to its first 64 bytes so that long milestone titles still make a valid
// file name. hash8, the first 8 hex digits of the SHA-256 of the lower-cased repo and the full milestone, keeps the
// name unique where slugs collide, as "a-b/c" and "a/b-c" do, or are cut to the same prefix. GitHub names are case-insensitive,
// so the repo is compared ignoring case; the milestone is compared exactly after trimming spaces.
func RunDir(stateHome, repo, milestone string) string {
	repo = strings.ToLower(strings.TrimSpace(repo))
	milestone = strings.TrimSpace(milestone)

	sum := sha256.Sum256([]byte(repo + "\x00" + milestone))
	hash := hex.EncodeToString(sum[:])[:8]

	name := slug(repo)
	if s := slug(milestone); s != "" {
		name += "-" + s
	}

	if name != "" {
		name += "-"
	}

	return filepath.Join(stateHome, "muster", name+hash)
}

// slug lower-cases s, turns every run of characters other than a-z and 0-9 into a single "-", trims "-" from both
// ends and cuts the result to maxSlugLen bytes, without a trailing "-".
func slug(s string) string {
	var b strings.Builder

	dash := false

	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}

			b.WriteRune(r)

			dash = false

			continue
		}

		dash = true
	}

	out := b.String()
	if len(out) > maxSlugLen {
		out = strings.TrimRight(out[:maxSlugLen], "-")
	}

	return out
}
