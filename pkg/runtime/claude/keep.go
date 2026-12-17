package claude

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/ksysoev/muster/pkg/core"
)

// Errors wrapped by the errors KeepNotes returns.
var (
	// ErrCopyDiffers means a copy of the notes does not have all that is in the notes.
	ErrCopyDiffers = errors.New("the copy differs")
	// ErrLinkOutside means the notes have a symbolic link to something that is not in them and may go with the worker.
	ErrLinkOutside = errors.New("symbolic link to something outside the notes")
	// ErrStillWorking means the session goes on after its result, so its notes may not be complete.
	ErrStillWorking = errors.New("the worker is still working")
	// ErrAsksQuestion means the session ended its turn with a question to the user.
	ErrAsksQuestion = errors.New("the worker asks a question")
	// ErrOtherCheckout means the worker belongs to another checkout of the repository than the one muster runs in.
	ErrOtherCheckout = errors.New("the worker belongs to another checkout, run muster there")
)

// turnTimeout is how long KeepNotes waits for a session to end its turn. The result is the last thing a worker writes,
// so little is left to do then.
const turnTimeout = 2 * time.Minute

// missingGrace is how long a session that has a job directory must be missing from the list to be over. The list can
// lack sessions while Claude's daemon restarts.
const missingGrace = 30 * time.Second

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
// <issue>.prev-<timestamp>.
//
// It first waits until the session has ended its turn. It returns a *SplitNotesError when the worker left notes in two
// places, and errors wrapping ErrStillWorking, ErrAsksQuestion, ErrOtherCheckout, ErrLinkOutside or ErrCopyDiffers.
func (r *Runtime) KeepNotes(ctx context.Context, cmd core.KeepNotes) (core.NotesKept, error) {
	kept := core.NotesKept{Issue: cmd.Issue, ID: cmd.ID}

	if err := r.awaitTurnEnd(ctx, cmd.ID); err != nil {
		return core.NotesKept{}, err
	}

	places, err := r.jobNotes(cmd.Issue, cmd.ID)
	if err != nil {
		return core.NotesKept{}, err
	}

	if len(places) > 1 {
		return core.NotesKept{}, newSplitNotesError(places[0], places[1])
	}

	src, err := r.notesDir(cmd.Issue, cmd.ID, cmd.RequestedAt)
	if err != nil {
		return core.NotesKept{}, err
	}

	if src == "" {
		kept.Outcome = core.NotesNone

		return kept, nil
	}

	dest := r.keptNotes(cmd.Issue)
	kept.Dir = dest

	// The job directory is left as it is, so a repeated call finds the notes there again, or only some of them when
	// claude rm was cut short. A destination that cannot be read is like one with other notes: it is renamed.
	if src == dest || holdsTree(dest, src) == nil {
		kept.Outcome = core.NotesAlreadyKept

		return kept, nil
	}

	if err := r.copyNotes(src, dest); err != nil {
		return core.NotesKept{}, err
	}

	kept.Outcome, kept.From = core.NotesCopied, src

	return kept, nil
}

// awaitTurnEnd waits until session id has ended its turn. A session is over when its job directory is gone, or when it
// is not listed, or listed without a state, for missingGrace. Until the time is up a list that cannot be read is read again.
func (r *Runtime) awaitTurnEnd(ctx context.Context, id string) error {
	var missingSince time.Time

	for until := r.now().Add(turnTimeout); ; {
		agents, err := r.agents(ctx)
		i := slices.IndexFunc(agents, func(a agent) bool { return a.ID == id && a.State != "" })

		switch {
		case err != nil:
		case i < 0 && isGone(r.jobDir(id)):
			return nil
		case i < 0 && missingSince.IsZero():
			missingSince = r.now()
		case i < 0:
			if r.now().Sub(missingSince) >= missingGrace {
				return nil
			}
		default:
			missingSince = time.Time{}

			if cwd := agents[i].Cwd; cwd != "" && !isWithin(r.dir, cwd) {
				return fmt.Errorf("%w: %s", ErrOtherCheckout, cwd)
			}

			if agents[i].turnEnded() {
				return r.checkNoQuestion(agents[i].SessionID)
			}
		}

		if !r.now().Before(until) {
			return cmp.Or(err, ErrStillWorking)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.sessionPoll):
		}
	}
}

// checkNoQuestion returns an error wrapping ErrAsksQuestion when the last message of the session asks the user something.
func (r *Runtime) checkNoQuestion(sessionID string) error {
	last, err := r.lastMessage(sessionID)
	if err != nil {
		return err
	}

	if last.isQuestion() {
		return ErrAsksQuestion
	}

	return nil
}

// isWithin reports whether path is the directory dir or in it.
func isWithin(dir, path string) bool {
	rel, err := filepath.Rel(resolvePath(dir), resolvePath(path))

	return err == nil && filepath.IsLocal(rel)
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

	if err := holdsTree(tmp, src); err != nil {
		return fmt.Errorf("failed to check the copy of %s: %w", src, err)
	}

	if err := syncDirs(tmp); err != nil {
		return fmt.Errorf("failed to write the copy to disk: %w", err)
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

	// The notes are deleted elsewhere next, so the rename must be on disk. The copy is complete and stays if it is not.
	// The parent may be new as well.
	if err := errors.Join(syncDir(parent), syncDir(filepath.Dir(parent))); err != nil {
		return fmt.Errorf("failed to write the copy to disk: %w", err)
	}

	return nil
}

// syncDirs flushes the directory dir and those in it to disk.
func syncDirs(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}

		return syncDir(path)
	})
}

// syncDir flushes the entries of the directory dir to disk.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}

	return errors.Join(f.Sync(), f.Close())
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
// keep their modification time, which tells the result of one worker from that of the next. It returns an error wrapping
// ErrLinkOutside for a link that would lose what it points to when src is deleted.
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

			inside := !filepath.IsAbs(target) && filepath.IsLocal(filepath.Join(filepath.Dir(rel), target))
			if _, err := os.Stat(path); err == nil && !inside {
				return fmt.Errorf("%w: %s", ErrLinkOutside, path)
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

// holdsTree returns nil when the directory dir has everything that is in the directory src, with the same contents, and
// an error that wraps ErrCopyDiffers or says what cannot be read otherwise.
func holdsTree(dir, src string) error {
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
			return err
		}

		gotData, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			return err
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
