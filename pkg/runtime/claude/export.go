package claude

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/ksysoev/muster/pkg/proc"
)

const (
	// maxExportedFile is the size of the largest file that is exported. A larger one is no source code.
	maxExportedFile = 1 << 20
	// maxExported is the size of all exported files together. The files after that are left out.
	maxExported = 200 << 20
)

// errExport is wrapped by the error for an answer of git that is not understood.
var errExport = errors.New("unexpected output of git")

// blob is a committed file.
type blob struct {
	id   string
	path string
	size int64
}

// exportCommitted writes the files of origin's default branch, as last fetched for the repository at dir, to the
// directory dest, which it makes anew. What is not on that branch is not among them, such as a file with secrets that
// git ignores or a commit that was not pushed. Left out are also links, which can lead anywhere, files larger than 1 MiB
// and what is over 200 MiB in all.
//
// The files are written as they are stored: no filter of the repository runs, as one may decrypt them.
func exportCommitted(ctx context.Context, dir, dest string) error {
	if err := os.RemoveAll(dest); err != nil {
		return fmt.Errorf("failed to remove an earlier export of the repository: %w", err)
	}

	if err := os.MkdirAll(dest, 0o700); err != nil {
		return fmt.Errorf("failed to make the directory for the export of the repository: %w", err)
	}

	ref, err := defaultBranch(ctx, dir)
	if err != nil {
		return fmt.Errorf("failed to find the default branch of origin: %w", err)
	}

	blobs, err := listBlobs(ctx, dir, ref)
	if err != nil {
		return fmt.Errorf("failed to list the files of %s: %w", ref, err)
	}

	if err := writeBlobs(ctx, dir, dest, blobs); err != nil {
		return fmt.Errorf("failed to export the files of %s: %w", ref, err)
	}

	return nil
}

// symrefPattern matches the line of "git ls-remote --symref origin HEAD" that names the default branch.
var symrefPattern = regexp.MustCompile(`(?m)^ref: refs/heads/(\S+)\tHEAD$`)

// defaultBranch returns the commit of origin's default branch as last fetched. A repository that was not cloned does
// not know which branch that is, so origin is asked.
func defaultBranch(ctx context.Context, dir string) (string, error) {
	const remote = "refs/remotes/origin/"

	verify := func(name string) (string, error) {
		out, err := git(ctx, dir, nil, "rev-parse", "--verify", "--quiet", remote+name+"^{commit}")

		return strings.TrimSpace(string(out)), err
	}

	if commit, err := verify("HEAD"); err == nil {
		return commit, nil
	}

	out, err := git(ctx, dir, nil, "ls-remote", "--symref", "origin", "HEAD")
	if err != nil {
		return "", err
	}

	m := symrefPattern.FindSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("%w ls-remote: %q", errExport, out)
	}

	return verify(string(m[1]))
}

// listBlobs returns the files of commit that are exported.
func listBlobs(ctx context.Context, dir, commit string) ([]blob, error) {
	out, err := git(ctx, dir, nil, "ls-tree", "-r", "-z", "--long", "--full-tree", commit)
	if err != nil {
		return nil, err
	}

	var (
		blobs []blob
		total int64
	)

	for entry := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		meta, path, _ := strings.Cut(entry, "\t")

		// The mode, the type, the id and the size. The modes of regular files begin with 100, those of links do not.
		fields := strings.Fields(meta)
		if len(fields) != 4 || !strings.HasPrefix(fields[0], "100") {
			continue
		}

		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w ls-tree: %w", errExport, err)
		}

		if size > maxExportedFile || total+size > maxExported {
			continue
		}

		total += size

		blobs = append(blobs, blob{id: fields[2], path: path, size: size})
	}

	return blobs, nil
}

// writeBlobs writes blobs of the repository at dir below the directory dest.
func writeBlobs(ctx context.Context, dir, dest string, blobs []blob) error {
	if len(blobs) == 0 {
		return nil
	}

	var ids bytes.Buffer
	for i := range blobs {
		ids.WriteString(blobs[i].id + "\n")
	}

	out, err := git(ctx, dir, ids.Bytes(), "cat-file", "--batch")
	if err != nil {
		return err
	}

	// Nothing is written outside dest, whatever the paths are.
	root, err := os.OpenRoot(dest)
	if err != nil {
		return fmt.Errorf("failed to open the directory for the export: %w", err)
	}

	defer func() { _ = root.Close() }()

	r := bufio.NewReader(bytes.NewReader(out))

	for i := range blobs {
		if err := writeBlob(root, &blobs[i], r); err != nil {
			return fmt.Errorf("%s: %w", blobs[i].path, err)
		}
	}

	return nil
}

// writeBlob writes b, which is next in r, the output of "git cat-file --batch", to root. One that the file system does not
// take, such as a name that differs from another only in case, is logged and left out.
func writeBlob(root *os.Root, b *blob, r *bufio.Reader) error {
	header, err := r.ReadString('\n')
	if want := fmt.Sprintf("%s blob %d\n", b.id, b.size); err != nil || header != want {
		return fmt.Errorf("%w cat-file: %q", errExport, header)
	}

	// A line break follows the file.
	data := make([]byte, b.size+1)
	if _, err := io.ReadFull(r, data); err != nil {
		return fmt.Errorf("%w cat-file: %w", errExport, err)
	}

	err = root.MkdirAll(filepath.Dir(b.path), 0o700)
	if err == nil {
		err = root.WriteFile(b.path, data[:b.size], 0o600)
	}

	if err != nil {
		slog.Warn("File not exported for the triage", slog.String("file", b.path), slog.Any("error", err))
	}

	return nil
}

// git runs git with args in the directory dir and returns its standard output. stdin is what it reads. A call takes at most
// two minutes, also when ctx has more time.
func git(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, defaultCallTimeout)
	defer cancel()

	out, f := proc.Run(ctx, proc.Command{Path: "git", Dir: dir, Args: args, Stdin: stdin, Group: proc.GroupOwn})
	if f == nil {
		return out.Stdout, nil
	}

	return nil, fmt.Errorf("git %s: %w: %s", args[0], cmp.Or(f.CtxErr, f.Err), strings.TrimSpace(string(out.Stderr)))
}
