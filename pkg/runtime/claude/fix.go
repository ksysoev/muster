package claude

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/ksysoev/muster/pkg/core"
	"github.com/ksysoev/muster/pkg/runtime/workfiles"
)

// PrepareFix writes the details of a fix to the notes of a finished worker and sets its result.md aside, so that the
// worker counts as working again until it writes a new one. The notes are those that the result is read from; a worker
// without notes gets the directory of the implement-issue skill in its job directory. It returns the absolute path of
// the details. A worker whose job directory is gone gets nothing. It first waits, for up to 2 minutes, until the session
// has ended its turn, as one that still works may not get the message; nothing is written before. A session that is
// not listed is not waited for: it cannot be sent the message. It is safe to repeat: a result that is not there any
// more was set aside before. Its errors wrap core.ErrNotSent; also core.ErrWorkerGone and ErrNotListed for a session
// that is not listed, core.ErrWorkerGone for one whose job directory is gone, and ErrBusy when the turn did not end in
// time.
func (r *Runtime) PrepareFix(ctx context.Context, cmd core.PrepareFix) (string, error) {
	missing := false
	over, err := r.awaitRow(ctx, cmd.ID, turnTimeout, func(a *agent) bool {
		missing = a == nil || a.State == ""

		return missing || a.turnEnded()
	})

	switch {
	case missing:
		return "", fmt.Errorf("%w: %w: %w: session %s", core.ErrNotSent, core.ErrWorkerGone, ErrNotListed, cmd.ID)
	case !over:
		return "", fmt.Errorf("%w: %w", core.ErrNotSent, errors.Join(fmt.Errorf("%w: session %s", ErrBusy, cmd.ID), err))
	}

	path, err := r.prepareFix(&cmd)
	if err != nil {
		return "", fmt.Errorf("%w: %w", core.ErrNotSent, err)
	}

	return path, nil
}

// prepareFix does the work of PrepareFix.
func (r *Runtime) prepareFix(cmd *core.PrepareFix) (string, error) {
	for _, name := range []string{cmd.File, cmd.Aside} {
		if name == "" || name == resultFile || filepath.Base(name) != name || !filepath.IsLocal(name) {
			return "", fmt.Errorf("invalid file name %q", name)
		}
	}

	_, err := os.Lstat(r.jobDir(cmd.ID))

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("%w: no job directory of session %s: %w", core.ErrWorkerGone, cmd.ID, err)
	case err != nil:
		return "", fmt.Errorf("failed to find the job directory of session %s: %w", cmd.ID, err)
	}

	dirs, err := r.jobNotes(cmd.Issue, cmd.ID)
	if err != nil {
		return "", err
	}

	dir := filepath.Join(r.jobDir(cmd.ID), "tmp", skillNotes, strconv.Itoa(cmd.Issue))
	if len(dirs) > 0 {
		dir = dirs[0]
	}

	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("failed to make the directory for the notes: %w", err)
	}

	path := filepath.Join(dir, cmd.File)
	if err := writeFileAtomic(path, cmd.Details); err != nil {
		return "", fmt.Errorf("failed to write %s: %w", path, err)
	}

	if err := r.moveResult(dir, cmd.Aside); err != nil {
		return "", err
	}

	return path, nil
}

// moveResult renames result.md in dir to aside. Something at aside already is set aside first. A missing result.md was
// moved before.
func (r *Runtime) moveResult(dir, aside string) error {
	src, dest := filepath.Join(dir, resultFile), filepath.Join(dir, aside)

	if _, err := os.Lstat(src); errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if _, err := workfiles.SetAside(dest, r.now()); err != nil {
		return err
	}

	if err := os.Rename(src, dest); err != nil {
		return fmt.Errorf("failed to set the result aside: %w", err)
	}

	return workfiles.SyncDir(dir)
}

// writeFileAtomic writes data to the file at path through a file next to it, so that path is never half written.
func writeFileAtomic(path, data string) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-")
	if err != nil {
		return err
	}

	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()

	if _, err := f.WriteString(data); err != nil {
		return errors.Join(err, f.Close())
	}

	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}

	return os.Rename(f.Name(), path)
}
