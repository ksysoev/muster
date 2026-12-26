package workfiles

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

// Errors wrapped by the errors CopyNotes returns.
var (
	// ErrCopyDiffers means a copy of the notes does not have all that is in the notes.
	ErrCopyDiffers = errors.New("the copy differs")
	// ErrLinkOutside means the notes have a symbolic link to something that is not in them and may go with the worker.
	ErrLinkOutside = errors.New("symbolic link to something outside the notes")
)

// KeptNotes returns the directory in the git directory gitDir that the notes about issue are kept in, once their worker
// is removed.
func KeptNotes(gitDir string, issue int) string {
	return filepath.Join(gitDir, SkillNotes, strconv.Itoa(issue))
}

// IsGone reports whether there is surely nothing at path.
func IsGone(path string) bool {
	_, err := os.Lstat(path)

	return errors.Is(err, fs.ErrNotExist)
}

// isFile reports whether path is a regular file, or a link to one.
func isFile(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.Mode().IsRegular()
}

// HasSkill reports whether the skill called name is in the directory root: its SkillFile in a directory of exactly that
// name, also on a file system that does not tell upper from lower case, since the agents do.
func HasSkill(root, name string) bool {
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}

	named := func(entry fs.DirEntry) bool { return entry.Name() == name }

	return slices.ContainsFunc(entries, named) && isFile(filepath.Join(root, name, SkillFile))
}

// HasFiles reports whether dir has a file at any depth that was not written before since. A missing dir has none.
func HasFiles(dir string, since time.Time) (bool, error) {
	found := false

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !d.Type().IsRegular() {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("failed to read the time of %s: %w", path, err)
		}

		if info.ModTime().Before(since) {
			return nil
		}

		found = true

		return fs.SkipAll
	})
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("failed to look for files in %s: %w", dir, err)
	}

	return found, nil
}

// CopyNotes copies the directory src to dest and checks the copy. The copy is made next to dest, compared with src and
// only then put there, so a failure leaves nothing half done. What is at dest is renamed by SetAside, with now as its
// time. It returns errors wrapping ErrLinkOutside or ErrCopyDiffers when the copy would not hold all of src.
func CopyNotes(src, dest string, now time.Time) (err error) {
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0o750); err != nil {
		return fmt.Errorf("failed to make the directory for the notes: %w", err)
	}

	tmp, err := os.MkdirTemp(parent, ".keep-"+filepath.Base(dest)+"-")
	if err != nil {
		return fmt.Errorf("failed to make a directory for the copy: %w", err)
	}

	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(tmp))
		}
	}()

	if err := copyTree(src, tmp); err != nil {
		return err
	}

	if err := HoldsTree(tmp, src); err != nil {
		return fmt.Errorf("failed to check the copy of %s: %w", src, err)
	}

	if err := SyncDirs(tmp); err != nil {
		return fmt.Errorf("failed to write the copy to disk: %w", err)
	}

	prev, err := SetAside(dest, now)
	if err != nil {
		return err
	}

	if err := os.Rename(tmp, dest); err != nil {
		err = fmt.Errorf("failed to move the copy to %s: %w", dest, err)

		if prev == "" {
			return err
		}

		if berr := os.Rename(prev, dest); berr != nil {
			return errors.Join(err, fmt.Errorf("the earlier notes are left in %s: %w", prev, berr))
		}

		return err
	}

	// The notes are deleted elsewhere next, so the rename must be on disk. The copy is complete and stays if it is not.
	// The parent may be new as well.
	if err := errors.Join(SyncDir(parent), SyncDir(filepath.Dir(parent))); err != nil {
		return fmt.Errorf("failed to write the copy to disk: %w", err)
	}

	return nil
}

// SyncDirs flushes the directory dir and those in it to disk.
func SyncDirs(dir string) error {
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}

		return SyncDir(path)
	})
	if err != nil {
		return fmt.Errorf("failed to sync the directories in %s: %w", dir, err)
	}

	return nil
}

// SyncDir flushes the entries of the directory dir to disk.
func SyncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("failed to open the directory: %w", err)
	}

	return errors.Join(f.Sync(), f.Close())
}

// SetAside renames what is at dest to a name that is free, <dest>.prev-<now in UTC>, and returns it, or "" when nothing
// or only an empty directory was there. Nothing is ever deleted.
func SetAside(dest string, now time.Time) (string, error) {
	info, err := os.Lstat(dest)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}

	// Remove fails on a directory that is not empty.
	if err == nil && info.IsDir() && os.Remove(dest) == nil {
		return "", nil
	}

	base := dest + ".prev-" + now.UTC().Format("20060102T150405Z")
	prev := base

	for k := 2; !IsGone(prev); k++ {
		prev = base + "-" + strconv.Itoa(k)
	}

	if err := os.Rename(dest, prev); err != nil {
		return "", fmt.Errorf("failed to move the earlier notes aside: %w", err)
	}

	return prev, nil
}

// copyTree copies the files, directories and symbolic links in the directory src to the existing directory dest. Files
// keep their modification time, which tells the result of one worker from that of the next. It returns an error wrapping
// ErrLinkOutside for a link that would lose what it points to when src is deleted.
func copyTree(src, dest string) error {
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(src, path)
		if err != nil {
			return fmt.Errorf("failed to find the place of %s in the copy: %w", path, err)
		}

		if rel == "." {
			return nil
		}

		to := filepath.Join(dest, rel)

		switch {
		case d.IsDir():
			return makeDir(to)
		case d.Type()&fs.ModeSymlink != 0:
			return copyLink(path, to, rel)
		case d.Type().IsRegular():
			return copyFile(path, to)
		default:
			return fmt.Errorf("%s is not a file, directory or symbolic link", path)
		}
	})
	if err != nil {
		return fmt.Errorf("failed to copy %s: %w", src, err)
	}

	return nil
}

// makeDir makes the directory dir, whose parent exists.
func makeDir(dir string) error {
	if err := os.Mkdir(dir, 0o750); err != nil {
		return fmt.Errorf("failed to make a directory of the copy: %w", err)
	}

	return nil
}

// copyLink makes the symbolic link dest with the target of the link src, which is at rel in the tree that is copied. It
// returns an error wrapping ErrLinkOutside for a link to something that exists outside the tree.
func copyLink(src, dest, rel string) error {
	target, err := os.Readlink(src)
	if err != nil {
		return fmt.Errorf("failed to read a symbolic link: %w", err)
	}

	inside := !filepath.IsAbs(target) && filepath.IsLocal(filepath.Join(filepath.Dir(rel), target))
	if _, err := os.Stat(src); err == nil && !inside {
		return fmt.Errorf("%w: %s", ErrLinkOutside, src)
	}

	if err := os.Symlink(target, dest); err != nil {
		return fmt.Errorf("failed to make a symbolic link of the copy: %w", err)
	}

	return nil
}

// copyFile copies the file src to the new file dest and returns once the copy is on disk.
func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("failed to open the file to copy: %w", err)
	}

	defer func() { _ = in.Close() }()

	info, err := in.Stat()
	if err != nil {
		return fmt.Errorf("failed to read the mode of the file to copy: %w", err)
	}

	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm()|0o600)
	if err != nil {
		return fmt.Errorf("failed to make the copy: %w", err)
	}

	if _, err := io.Copy(out, in); err != nil {
		return errors.Join(err, out.Close())
	}

	if err := errors.Join(out.Sync(), out.Close()); err != nil {
		return err
	}

	if err := os.Chtimes(dest, info.ModTime(), info.ModTime()); err != nil {
		return fmt.Errorf("failed to set the time of the copy: %w", err)
	}

	return nil
}

// HoldsTree returns nil when the directory dir has everything that is in the directory src, with the same contents, and
// an error that wraps ErrCopyDiffers or says what cannot be read otherwise.
func HoldsTree(dir, src string) error {
	want, err := listTree(src)
	if err != nil {
		return err
	}

	got, err := listTree(dir)
	if err != nil {
		return err
	}

	for rel, entry := range want {
		if other, ok := got[rel]; !ok || other != entry {
			return fmt.Errorf("%w: %s", ErrCopyDiffers, rel)
		}

		if !entry.typ.IsRegular() {
			continue
		}

		wantData, err := os.ReadFile(filepath.Join(src, rel))
		if err != nil {
			return fmt.Errorf("failed to read the original: %w", err)
		}

		gotData, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			return fmt.Errorf("failed to read the copy: %w", err)
		}

		if !bytes.Equal(wantData, gotData) {
			return fmt.Errorf("%w: %s", ErrCopyDiffers, rel)
		}
	}

	return nil
}

// treeEntry is one entry of a directory tree.
type treeEntry struct {
	// target is where a symbolic link points.
	target string
	typ    fs.FileMode
}

// listTree returns every entry below dir by its path relative to dir.
func listTree(dir string) (map[string]treeEntry, error) {
	entries := make(map[string]treeEntry)

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return fmt.Errorf("failed to find the place of %s in the tree: %w", path, err)
		}

		entry := treeEntry{typ: d.Type()}

		if entry.typ&fs.ModeSymlink != 0 {
			if entry.target, err = os.Readlink(path); err != nil {
				return fmt.Errorf("failed to read a symbolic link: %w", err)
			}
		}

		entries[rel] = entry

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list %s: %w", dir, err)
	}

	return entries, nil
}
