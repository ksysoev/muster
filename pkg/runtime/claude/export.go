package claude

import (
	"archive/tar"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ksysoev/muster/pkg/proc"
)

// maxExported is the size of the largest file that is exported. A larger one is no source code.
const maxExported = 1 << 20

// exportCommitted writes the files that are committed in the repository at dir to the directory dest, which it makes
// anew: those of origin's default branch as last fetched, or else those of the current commit. What is not committed,
// such as a file with secrets that git ignores, is not among them, and neither are links, which can lead anywhere, and
// files larger than 1 MiB.
func exportCommitted(ctx context.Context, dir, dest string) (err error) {
	if err := os.RemoveAll(dest); err != nil {
		return fmt.Errorf("failed to remove an earlier export of the repository: %w", err)
	}

	if err := os.MkdirAll(dest, 0o700); err != nil {
		return fmt.Errorf("failed to make the directory for the export of the repository: %w", err)
	}

	archive := dest + ".tar"

	defer func() { err = errors.Join(err, removeFile(archive)) }()

	ref := "refs/remotes/origin/HEAD"
	if git(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}") != nil {
		ref = "HEAD"
	}

	if err := git(ctx, dir, "archive", "--format=tar", "--output="+archive, ref); err != nil {
		return fmt.Errorf("failed to export the committed files of the repository: %w", err)
	}

	return unpack(archive, dest)
}

// removeFile removes the file at path, if it is there.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to remove the export of the repository: %w", err)
	}

	return nil
}

// git runs git with args in the directory dir.
func git(ctx context.Context, dir string, args ...string) error {
	out, f := proc.Run(ctx, proc.Command{Path: "git", Dir: dir, Args: args, Timeout: defaultCallTimeout, Group: proc.GroupOwn})
	if f == nil {
		return nil
	}

	return fmt.Errorf("git %s: %w: %s", args[0], cmp.Or(f.CtxErr, f.Err), strings.TrimSpace(string(out.Stderr)))
}

// unpack writes the regular files in the tar file archive below the directory dest.
func unpack(archive, dest string) (err error) {
	f, err := os.Open(archive)
	if err != nil {
		return fmt.Errorf("failed to read the export of the repository: %w", err)
	}

	defer func() { _ = f.Close() }()

	// Nothing is written outside dest, whatever the names in the archive are.
	root, err := os.OpenRoot(dest)
	if err != nil {
		return fmt.Errorf("failed to open the directory for the export of the repository: %w", err)
	}

	defer func() { _ = root.Close() }()

	for r := tar.NewReader(f); ; {
		header, err := r.Next()

		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return fmt.Errorf("failed to read the export of the repository: %w", err)
		case header.Typeflag != tar.TypeReg || header.Size > maxExported:
			continue
		}

		if err := unpackFile(root, header.Name, r); err != nil {
			return fmt.Errorf("failed to write the export of the repository: %w", err)
		}
	}
}

// unpackFile writes what r has to the file name in root.
func unpackFile(root *os.Root, name string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err //nolint:wrapcheck // unpack says what failed
	}

	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err //nolint:wrapcheck // unpack says what failed
	}

	return root.WriteFile(name, data, 0o600) //nolint:wrapcheck // unpack says what failed
}
