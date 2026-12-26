package workfiles

import (
	"bufio"
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testGit runs git as the runtimes do.
func testGit(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Stdin = dir, bytes.NewReader(stdin)

	return cmd.Output()
}

// runGit runs git with args in dir, as an author of its own.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()

	identity := []string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}
	_, err := testGit(t.Context(), dir, nil, append(identity, args...)...)
	require.NoError(t, err)
}

// committedRepo returns a clone with files that are on origin's default branch and some that are not.
func committedRepo(t *testing.T) string {
	t.Helper()

	origin, dir := t.TempDir(), t.TempDir()

	runGit(t, origin, "init", "--quiet", "--initial-branch=trunk")
	writeFile(t, "package main\n", origin, "cmd", "main.go")
	writeFile(t, ".env", origin, ".gitignore")
	writeFile(t, "docs export-ignore\nkey filter=crypt\n", origin, ".gitattributes")
	writeFile(t, "Goals", origin, "docs", "goals ä.md")
	writeFile(t, "ENCRYPTED", origin, "key")
	writeFile(t, "", origin, "empty")
	writeFile(t, strings.Repeat("x", maxExportedFile+1), origin, "large.bin")
	require.NoError(t, os.Symlink("/etc/hosts", filepath.Join(origin, "link")))
	runGit(t, origin, "add", ".")
	runGit(t, origin, "commit", "--quiet", "-m", "first")

	runGit(t, dir, "clone", "--quiet", origin, ".")
	runGit(t, dir, "config", "filter.crypt.smudge", "sed s/ENCRYPTED/decrypted/")
	writeFile(t, "TOKEN=secret", dir, ".env")
	writeFile(t, "draft", dir, "untracked.txt")
	writeFile(t, "private", dir, "unpushed.txt")
	runGit(t, dir, "add", "unpushed.txt")
	runGit(t, dir, "commit", "--quiet", "-m", "not pushed")

	return dir
}

func TestExportCommitted(t *testing.T) {
	dir, dest := committedRepo(t), filepath.Join(t.TempDir(), "repo")
	exported := func() map[string]string {
		commit, err := ExportCommitted(t.Context(), testGit, dir, dest)
		require.NoError(t, err)
		assert.Regexp(t, "^[0-9a-f]{40,}$", commit)

		found := make(map[string]string)

		files := os.DirFS(dest)
		require.NoError(t, fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}

			data, err := fs.ReadFile(files, path)
			found[path] = string(data)

			return err
		}))

		return found
	}

	// Nothing that was not pushed, no link, no large file, and nothing decrypted.
	want := map[string]string{
		".gitignore": ".env", ".gitattributes": "docs export-ignore\nkey filter=crypt\n", "cmd/main.go": "package main\n",
		"docs/goals ä.md": "Goals", "empty": "", "key": "ENCRYPTED",
	}
	assert.Equal(t, want, exported())

	// A repository that was not cloned does not know the default branch.
	runGit(t, dir, "remote", "set-head", "origin", "--delete")
	assert.Equal(t, want, exported())

	runGit(t, dir, "update-ref", "-d", "refs/remotes/origin/trunk")
	_, err := ExportCommitted(t.Context(), testGit, dir, dest)
	require.Error(t, err, "never what is not known to be pushed")

	_, err = ExportCommitted(t.Context(), testGit, t.TempDir(), dest)
	require.Error(t, err, "no repository")
}

// A file that cannot be written is left out, and the next ones are still read right.
func TestWriteBlob_NotWritten(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)

	defer func() { _ = root.Close() }()

	r := bufio.NewReader(strings.NewReader("a blob 1\nA\nb blob 1\nB\nc blob 1\nC\nd blob 9\n"))
	require.NoError(t, writeBlob(root, &blob{id: "a", path: "x", size: 1}, r))
	require.NoError(t, writeBlob(root, &blob{id: "b", path: "x/y", size: 1}, r), "x is a file")
	require.NoError(t, writeBlob(root, &blob{id: "c", path: "z", size: 1}, r))
	assert.Equal(t, "C", readAll(t, dir, "z"))
	require.ErrorIs(t, writeBlob(root, &blob{id: "d", path: "d", size: 1}, r), errExport, "another size than was listed")
}

func readAll(t *testing.T, elem ...string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(elem...))
	require.NoError(t, err)

	return string(data)
}
