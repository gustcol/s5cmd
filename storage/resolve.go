package storage

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// LocalResolver tells which file a name below a local directory really is.
// What is listed, what is written and what is deleted have to be compared as
// files, not as spellings: a symlinked directory gives one file two names.
//
// It is not safe for concurrent use.
type LocalResolver struct {
	root         string
	resolvedRoot string
	dirs         map[string]string
}

// NewLocalResolver returns a resolver for names below the directory root.
func NewLocalResolver(root string) *LocalResolver {
	return &LocalResolver{root: root, dirs: map[string]string{}}
}

// Name returns name, which is slash separated and relative to the root, as
// the file system resolves it, relative to the resolved root. Symbolic links
// in the directories above the file are followed. The last element is kept,
// since a download replaces it and a deletion removes it, link or not.
//
// An error means that where the name leads cannot be known.
func (r *LocalResolver) Name(name string) (string, error) {
	if r.resolvedRoot == "" {
		root, err := filepath.Abs(r.root)
		if err != nil {
			return "", err
		}
		resolved, err := r.dir(root)
		if err != nil {
			return "", err
		}
		r.root, r.resolvedRoot = root, resolved
	}

	full := filepath.Join(r.root, filepath.FromSlash(name))
	parent, err := r.dir(filepath.Dir(full))
	if err != nil {
		return "", err
	}

	rel, err := filepath.Rel(r.resolvedRoot, filepath.Join(parent, filepath.Base(full)))
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

// dir resolves the links in the name of a directory. The part of it that does
// not exist yet is kept as it is: it will be made of plain directories.
func (r *LocalResolver) dir(dir string) (string, error) {
	if resolved, ok := r.dirs[dir]; ok {
		return resolved, nil
	}

	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		if !isMissing(err) {
			return "", err
		}

		// a link that leads nowhere yet may lead somewhere once more files
		// have been written.
		if info, lerr := os.Lstat(dir); lerr == nil && info.Mode()&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("symbolic link %q does not resolve: %w", dir, err)
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return dir, nil
		}
		resolvedParent, err := r.dir(parent)
		if err != nil {
			return "", err
		}
		// not remembered, it may be created later.
		return filepath.Join(resolvedParent, filepath.Base(dir)), nil
	}

	r.dirs[dir] = resolved
	return resolved, nil
}

// isMissing reports whether err says that there is nothing with that name.
func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// IgnoresCase reports whether the file system that holds the existing
// directory dir treats names that differ only in case as one. When that
// cannot be found out, it reports true.
func IgnoresCase(dir string) bool {
	f, err := os.CreateTemp(dir, ".s5cmd-case-*.tmp")
	if err != nil {
		return true
	}
	name := f.Name()
	f.Close()
	defer os.Remove(name)

	_, err = os.Lstat(filepath.Join(filepath.Dir(name), strings.ToUpper(filepath.Base(name))))
	return !errors.Is(err, fs.ErrNotExist)
}
