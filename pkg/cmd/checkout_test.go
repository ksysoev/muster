package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFindCheckout(t *testing.T) {
	originRepo(t, "git@gitlab.com:o/r.git")

	main, err := os.Getwd()
	require.NoError(t, err)

	main, err = filepath.EvalSymlinks(main)
	require.NoError(t, err)

	git(t, main, "remote", "add", "upstream", "https://user:token@github.com/O/R.git")
	git(t, main, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "x")

	linked := filepath.Join(t.TempDir(), "linked")

	git(t, main, "worktree", "add", "--quiet", linked)

	sub := filepath.Join(main, "sub")
	require.NoError(t, os.Mkdir(sub, 0o750))

	for name, dir := range map[string]string{"main checkout": main, "subdirectory": sub, "linked worktree": linked} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(dir)

			got, err := findCheckout(t.Context(), "o/r")

			require.NoError(t, err)
			assert.Equal(t, main, got)

			gitDir, err := gitCommonDir(t.Context(), got)

			require.NoError(t, err)
			assert.Equal(t, filepath.Join(main, ".git"), gitDir)
		})
	}

	t.Run("another repository", func(t *testing.T) {
		_, err := findCheckout(t.Context(), "o/other")

		require.ErrorContains(t, err, "run muster from a local clone of o/other")
		assert.NotContains(t, err.Error(), "token")
	})

	t.Run("bare repository", func(t *testing.T) {
		bare := t.TempDir()
		git(t, bare, "init", "--quiet", "--bare")
		t.Chdir(bare)

		_, err := findCheckout(t.Context(), "o/r")

		require.ErrorContains(t, err, "is a bare repository")
	})

	t.Run("no repository", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
		t.Chdir(dir)

		_, err := findCheckout(t.Context(), "o/r")

		require.ErrorContains(t, err, "run muster from a local clone of o/r: git rev-parse")
	})
}

// The list of worktrees names the git directory, not the checkout, when that is kept elsewhere, as for a submodule.
func TestFindCheckout_GitDirElsewhere(t *testing.T) {
	originRepo(t, "git@github.com:o/parent.git")

	parent, err := os.Getwd()
	require.NoError(t, err)

	parent, err = filepath.EvalSymlinks(parent)
	require.NoError(t, err)

	checkout := filepath.Join(parent, "sub")
	git(t, parent, "init", "--quiet", "--separate-git-dir", filepath.Join(parent, ".git", "sub.git"), checkout)
	git(t, checkout, "remote", "add", "origin", "git@github.com:o/r.git")
	t.Chdir(checkout)

	got, err := findCheckout(t.Context(), "o/r")

	require.NoError(t, err)
	assert.Equal(t, checkout, got)

	// From a linked worktree git only names the git directory, which is no place to start workers in.
	linked := filepath.Join(parent, "linked")

	git(t, checkout, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "x")
	git(t, checkout, "worktree", "add", "--quiet", linked)
	t.Chdir(linked)

	_, err = findCheckout(t.Context(), "o/r")

	require.ErrorContains(t, err, "cannot find the main checkout, run muster from there")
}

func TestHasRemote(t *testing.T) {
	tests := []struct {
		remote string
		want   bool
	}{
		{remote: "git@github.com:o/r.git", want: true},
		{remote: "https://github.com/O/R", want: true},
		{remote: "git@github-work:o/r.git", want: true},
		{remote: "gh-work:o/r.git", want: true},
		{remote: "ssh://git@gh-work/o/r", want: true},
		{remote: "ssh://git@gh-work:2222/o/r.git", want: true},
		{remote: "git@github.com-work:o/r.git", want: true},
		{remote: "ssh://git@ssh.GitHub.com:443/o/r.git", want: true},
		{remote: "git@gitlab.com:o/r.git"},
		{remote: "ssh://git@gitlab.com/o/r.git"},
		{remote: "git@github-work:o/other.git"},
		{remote: "git@github-work:group/o/r.git"},
		{remote: "https://gitlab.com/o/r.git"},
		{remote: "git://example.com/o/r.git"},
		{remote: "/srv/o/r.git"},
		{remote: "./dir:o/r"},
	}

	for _, tt := range tests {
		t.Run(tt.remote, func(t *testing.T) {
			assert.Equal(t, tt.want, hasRemote("origin\t"+tt.remote+" (fetch)\n", "o/r"))
		})
	}
}

func TestBindCheckout(t *testing.T) {
	originRepo(t, "git@github.com:o/r.git")

	here, err := os.Getwd()
	require.NoError(t, err)

	gone := filepath.Join(t.TempDir(), "gone")

	t.Run("not recorded yet", func(t *testing.T) {
		got, moved, err := bindCheckout(t.Context(), here, "o/r", "")

		require.NoError(t, err)
		assert.Equal(t, here, got)
		assert.Empty(t, moved)
	})

	t.Run("same checkout", func(t *testing.T) {
		got, moved, err := bindCheckout(t.Context(), here, "o/r", here)

		require.NoError(t, err)
		assert.Equal(t, here, got)
		assert.Empty(t, moved)
	})

	t.Run("gone", func(t *testing.T) {
		got, moved, err := bindCheckout(t.Context(), here, "o/r", gone)

		require.NoError(t, err)
		assert.Equal(t, here, got)
		assert.Equal(t, gone, moved)
	})

	t.Run("a file", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "f")
		require.NoError(t, os.WriteFile(file, nil, 0o600))

		_, _, err := bindCheckout(t.Context(), here, "o/r", file)

		require.NoError(t, err)
	})

	t.Run("another clone that exists", func(t *testing.T) {
		other := t.TempDir()
		git(t, other, "init", "--quiet")
		git(t, other, "remote", "add", "origin", "git@github.com:o/r.git")

		_, _, err := bindCheckout(t.Context(), here, "o/r", other)

		require.ErrorContains(t, err, other)
		require.ErrorContains(t, err, "run muster from there")
	})

	t.Run("interrupted check keeps the binding", func(t *testing.T) {
		other := t.TempDir()
		git(t, other, "init", "--quiet")

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, _, err := bindCheckout(ctx, here, "o/r", other)

		require.ErrorContains(t, err, other)
	})

	t.Run("a subdirectory of a clone is not the checkout", func(t *testing.T) {
		sub := filepath.Join(here, "sub")
		require.NoError(t, os.Mkdir(sub, 0o750))

		_, _, err := bindCheckout(t.Context(), here, "o/r", sub)

		require.NoError(t, err)
	})
}
