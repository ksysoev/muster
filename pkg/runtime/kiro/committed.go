package kiro

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// maxLinks is the most symbolic links that are followed for one file, as many as Linux follows. Links in a circle end there.
const maxLinks = 40

// The mode and the types of the entries of a committed tree.
const (
	linkMode = "120000"
	treeType = "tree"
	blobType = "blob"
)

var (
	// errNotCommitted means that a file is not in a committed tree, and that no link is to blame for it.
	errNotCommitted = errors.New("not committed")
	// errListing is wrapped by the error for an answer of git ls-tree that is not understood.
	errListing = errors.New("unexpected output of git ls-tree")
)

// linkError says that a committed symbolic link leads to nothing that the workers have.
type linkError struct {
	// link is the path of the link in the repository.
	link string
	// target is where it leads, as it is committed.
	target string
	// problem says what is wrong with the target.
	problem string
	// outside says that the target is outside the repository.
	outside bool
}

// Error names the link and its target.
func (e *linkError) Error() string {
	return fmt.Sprintf("the link %q leads to %q, %s", e.link, e.target, e.problem)
}

// gitCall runs git with args in the repository and returns its standard output.
type gitCall func(ctx context.Context, args ...string) (string, error)

// followedLink is a symbolic link that a treeWalk followed.
type followedLink struct {
	path   string
	target string
	// after is how many elements of the path come after the link.
	after int
}

// committedPath is where a file is in a committed tree. The paths have "/" and no links in them.
type committedPath struct {
	// file is the path of the file itself.
	file string
	// dir is the directory that it was looked up in. It is not that of file when the last element was a link.
	dir string
}

// treeWalk is the way to a file in a committed tree.
type treeWalk struct {
	// dir is the directory that was reached, without links. It is empty for the root.
	dir string
	// fileDir is the directory of the last element of the path, once that was reached.
	fileDir string
	// rest are the elements of the path that are still to go.
	rest []string
	// links are the links that were followed.
	links []followedLink
}

// committedFile returns where file, a path with "/", is in the tree of ref. Links are followed as in a worktree of ref. It
// returns a *linkError when a link leads out of the repository or to nothing, and errNotCommitted when there is no such
// file otherwise.
//
// It goes one element at a time: "git cat-file --follow-symlinks" does not tell which link is broken.
func committedFile(ctx context.Context, git gitCall, ref, file string) (committedPath, error) {
	w := treeWalk{rest: strings.Split(file, "/")}

	for {
		name, err := w.take()
		if err != nil {
			return committedPath{}, err
		}

		if name == "" {
			return committedPath{}, w.missing()
		}

		entry, err := findEntry(ctx, git, ref+":"+w.dir, name)
		if err != nil {
			return committedPath{}, err
		}

		next := path.Join(w.dir, name)

		switch {
		case entry.mode == linkMode:
			target, err := git(ctx, "cat-file", blobType, entry.id)
			if err != nil {
				return committedPath{}, err
			}

			if err := w.follow(next, target); err != nil {
				return committedPath{}, err
			}
		case entry.kind == treeType:
			w.dir = next
		case entry.kind == blobType && len(w.rest) == 0:
			return committedPath{file: next, dir: w.fileDir}, nil
		default:
			return committedPath{}, w.missing()
		}
	}
}

// take takes the next name from the rest of the path and returns it, empty when there is none. It goes up for each ".."
// before the name, and returns an error when that leads out of the repository.
func (w *treeWalk) take() (string, error) {
	for len(w.rest) > 0 {
		name := w.rest[0]
		w.rest = w.rest[1:]

		switch name {
		case "", ".":
		case "..":
			if w.dir == "" {
				return "", w.outside()
			}

			w.dir = parentDir(w.dir)
		default:
			// A link as the last element adds others after it, which may be in another directory.
			if _, linked := w.current(); len(w.rest) == 0 && !linked {
				w.fileDir = w.dir
			}

			return name, nil
		}
	}

	return "", nil
}

// parentDir returns the directory that has dir, empty for the root.
func parentDir(dir string) string {
	if parent := path.Dir(dir); parent != "." {
		return parent
	}

	return ""
}

// follow goes on at target, where the link at the path link leads.
func (w *treeWalk) follow(link, target string) error {
	w.links = append(w.links, followedLink{path: link, target: target, after: len(w.rest)})

	if path.IsAbs(target) {
		return w.outside()
	}

	if len(w.links) > maxLinks {
		return &linkError{link: link, target: target, problem: "and the links go in a circle"}
	}

	w.rest = append(strings.Split(target, "/"), w.rest...)

	return nil
}

// current returns the link whose target has the element that was taken last, false when that is one of the path itself.
func (w *treeWalk) current() (followedLink, bool) {
	for _, l := range slices.Backward(w.links) {
		if len(w.rest) >= l.after {
			return l, true
		}
	}

	return followedLink{}, false
}

// outside returns the error for a link that leads out of the repository.
func (w *treeWalk) outside() error {
	l, ok := w.current()
	if !ok {
		return errNotCommitted
	}

	return &linkError{link: l.path, target: l.target, problem: "which is outside the repository", outside: true}
}

// missing returns the error for an element that is not there, or is not what the path needs.
func (w *treeWalk) missing() error {
	l, ok := w.current()
	if !ok {
		return errNotCommitted
	}

	problem := "where no directory is committed"
	if l.after == 0 {
		problem = "where no file is committed"
	}

	return &linkError{link: l.path, target: l.target, problem: problem}
}

// treeEntry is an entry of a committed directory. The zero value is one that is not there.
type treeEntry struct {
	mode string
	kind string
	id   string
}

// findEntry returns the entry called name of the committed directory tree. The names are compared here, as git would take
// some for patterns.
func findEntry(ctx context.Context, git gitCall, tree, name string) (treeEntry, error) {
	out, err := git(ctx, "ls-tree", "-z", "--full-tree", tree)
	if err != nil {
		return treeEntry{}, err
	}

	for line := range strings.SplitSeq(out, "\x00") {
		meta, entry, _ := strings.Cut(line, "\t")
		if entry != name {
			continue
		}

		fields := strings.Fields(meta)
		if len(fields) != 3 {
			return treeEntry{}, fmt.Errorf("%w: %q", errListing, line)
		}

		return treeEntry{mode: fields[0], kind: fields[1], id: fields[2]}, nil
	}

	return treeEntry{}, nil
}
