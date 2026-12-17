package claude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"

	"github.com/ksysoev/muster/pkg/core"
)

// ErrCopyDiffers is wrapped by the error for a copy of notes that is not the same as the notes.
var ErrCopyDiffers = errors.New("the copy differs")

// SplitNotesError is returned for a worker that left notes in both places of its job directory. Keeping one of them
// would lose the other, and which one counts is for the user to say.
type SplitNotesError struct {
	// First and Second are the two directories.
	First, Second string
}

// newSplitNotesError returns a *SplitNotesError for the directories first and second.
func newSplitNotesError(first, second string) *SplitNotesError {
	return &SplitNotesError{First: first, Second: second}
}

// Error returns the message, naming both directories.
func (e *SplitNotesError) Error() string {
	return "notes split between " + e.First + " and " + e.Second
}

// KeepNotes copies the notes of a worker from its job directory, which claude rm deletes, to the git directory of the
// checkout. The copy is made next to its final place, compared with the notes and only then put there, so a failure
// leaves nothing half done. Notes of an earlier worker that are in the way are renamed to
// <issue>.prev-<timestamp>. It returns a *SplitNotesError when the worker left notes in two places.
func (r *Runtime) KeepNotes(_ context.Context, cmd core.KeepNotes) (core.NotesKept, error) {
	kept := core.NotesKept{Issue: cmd.Issue, ID: cmd.ID}

	places, err := r.jobNotes(cmd.Issue, cmd.ID)
	if err != nil {
		return core.NotesKept{}, err
	}

	if len(places) > 1 {
		return core.NotesKept{}, newSplitNotesError(places[0], places[1])
	}

	src, err := r.notesDir(cmd.Issue, cmd.ID)
	if err != nil {
		return core.NotesKept{}, err
	}

	if src == "" {
		kept.Outcome = core.NotesNone

		return kept, nil
	}

	dest := r.keptNotes(cmd.Issue)
	kept.Dir = dest

	// The job directory is left as it is, so a repeated call finds the notes there again.
	same := src == dest
	if !same {
		// A destination that cannot be read is like one with other notes: it is renamed, not replaced.
		same = sameTree(src, dest) == nil
	}

	if same {
		kept.Outcome = core.NotesAlreadyKept

		return kept, nil
	}

	if err := r.copyNotes(src, dest); err != nil {
		return core.NotesKept{}, err
	}

	kept.Outcome, kept.From = core.NotesCopied, src

	return kept, nil
}

// copyNotes copies the directory src to dest and checks the copy. What is at dest is renamed.
func (r *Runtime) copyNotes(src, dest string) (err error) {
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
		return fmt.Errorf("failed to copy %s: %w", src, err)
	}

	if err := sameTree(src, tmp); err != nil {
		return fmt.Errorf("failed to check the copy of %s: %w", src, err)
	}

	prev, err := r.setAside(dest)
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

	return nil
}

// setAside renames what is at dest to a name that is free and returns it, or "" when nothing or only an empty directory
// was there.
func (r *Runtime) setAside(dest string) (string, error) {
	info, err := os.Lstat(dest)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}

	// Remove fails on a directory that is not empty.
	if err == nil && info.IsDir() && os.Remove(dest) == nil {
		return "", nil
	}

	base := dest + ".prev-" + r.now().UTC().Format("20060102T150405Z")
	prev := base

	for k := 2; !isGone(prev); k++ {
		prev = base + "-" + strconv.Itoa(k)
	}

	if err := os.Rename(dest, prev); err != nil {
		return "", fmt.Errorf("failed to move the earlier notes aside: %w", err)
	}

	return prev, nil
}

// copyTree copies the files, directories and symbolic links in the directory src to the existing directory dest. Files
// keep their modification time, which tells the result of one worker from that of the next.
func copyTree(src, dest string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}

		to := filepath.Join(dest, rel)

		switch {
		case d.IsDir():
			return os.Mkdir(to, 0o750)
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}

			return os.Symlink(target, to) //nolint:gosec // G122: the link is made in a directory of muster's own
		case d.Type().IsRegular():
			return copyFile(path, to)
		default:
			return fmt.Errorf("%s is not a file, directory or symbolic link", path)
		}
	})
}

// copyFile copies the file src to the new file dest and returns once the copy is on disk.
func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}

	defer func() { _ = in.Close() }()

	info, err := in.Stat()
	if err != nil {
		return err
	}

	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm()|0o600)
	if err != nil {
		return err
	}

	if _, err := io.Copy(out, in); err != nil {
		return errors.Join(err, out.Close())
	}

	if err := errors.Join(out.Sync(), out.Close()); err != nil {
		return err
	}

	return os.Chtimes(dest, info.ModTime(), info.ModTime())
}

// sameTree returns nil when the directories a and b hold the same files with the same contents, and an error that
// wraps ErrCopyDiffers or says what cannot be read otherwise.
func sameTree(a, b string) error {
	inA, err := listTree(a)
	if err != nil {
		return err
	}

	inB, err := listTree(b)
	if err != nil {
		return err
	}

	if !maps.Equal(inA, inB) {
		return fmt.Errorf("%w: not the same files", ErrCopyDiffers)
	}

	for rel, entry := range inA {
		if !entry.typ.IsRegular() {
			continue
		}

		dataA, err := os.ReadFile(filepath.Join(a, rel))
		if err != nil {
			return err
		}

		dataB, err := os.ReadFile(filepath.Join(b, rel))
		if err != nil {
			return err
		}

		if !bytes.Equal(dataA, dataB) {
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
			return err
		}

		entry := treeEntry{typ: d.Type()}

		if entry.typ&fs.ModeSymlink != 0 {
			if entry.target, err = os.Readlink(path); err != nil {
				return err
			}
		}

		entries[rel] = entry

		return nil
	})

	return entries, err
}
