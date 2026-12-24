package workfiles

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// MoveResult renames the ResultFile in the directory dir to aside, so that the worker counts as working again until it
// writes a new one. Something at aside already is set aside first, see SetAside, with the time now. A missing
// ResultFile was moved before, which is fine: it makes MoveResult safe to repeat.
func MoveResult(dir, aside string, now time.Time) error {
	src, dest := filepath.Join(dir, ResultFile), filepath.Join(dir, aside)

	if _, err := os.Lstat(src); errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if _, err := SetAside(dest, now); err != nil {
		return err
	}

	if err := os.Rename(src, dest); err != nil {
		return fmt.Errorf("failed to set the result aside: %w", err)
	}

	return SyncDir(dir)
}

// WriteFileAtomic writes data to the file at path through a file next to it, so that path is never half written.
func WriteFileAtomic(path, data string) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-")
	if err != nil {
		return fmt.Errorf("failed to make a temporary file: %w", err)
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

	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("failed to move the temporary file into place: %w", err)
	}

	return nil
}
