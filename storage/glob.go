package storage

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/hashicorp/go-multierror"
)

// glob returns the files and directories that match pattern. It is
// filepath.Glob with "*" and "?" as the only wildcards, which is what s5cmd
// documents. filepath.Glob also reads "[" and, except on Windows, "\" as
// pattern syntax, so that "a[1]/*" would return the files in "a1".
//
// Also unlike filepath.Glob, what cannot be read is an error, returned
// together with what did match: a listing that silently leaves files out
// would make sync --delete remove their copies.
func glob(pattern string) ([]string, error) {
	if !hasWildcard(pattern[len(filepath.VolumeName(pattern)):]) {
		if _, err := os.Lstat(pattern); err != nil {
			if isMissing(err) {
				return nil, nil
			}
			return nil, err
		}
		return []string{pattern}, nil
	}

	dir, file := filepath.Split(pattern)
	volume := filepath.VolumeName(dir)
	// "tmp*/", "tmp*/." and "tmp*/.." match nothing. Joining them with the
	// matched names would clean them into the files themselves, or into the
	// directory above, which is what an empty variable at the end of a path
	// must never do.
	if hasWildcard(dir[len(volume):]) && (file == "" || file == "." || file == "..") {
		return nil, nil
	}
	dir = globDir(dir, volume, runtime.GOOS == "windows")

	var errs error
	dirs := []string{dir}
	// the second test prevents endless recursion on an odd volume name.
	if hasWildcard(dir[len(volume):]) && dir != pattern {
		dirs, errs = glob(dir)
	}

	var matches []string
	for _, dir := range dirs {
		if !hasWildcard(file) {
			name := filepath.Join(dir, file)
			_, err := os.Lstat(name)
			switch {
			case err == nil:
				matches = append(matches, name)
			case !isMissing(err):
				errs = multierror.Append(errs, err)
			}
			continue
		}

		entries, err := os.ReadDir(dir)
		if err != nil && !isMissing(err) {
			errs = multierror.Append(errs, err)
		}
		for _, entry := range entries {
			if matchName(file, entry.Name()) {
				matches = append(matches, filepath.Join(dir, entry.Name()))
			}
		}
	}
	return matches, errs
}

func hasWildcard(s string) bool {
	return strings.ContainsAny(s, "*?")
}

// globDir turns the directory part of a pattern, as filepath.Split returns
// it, into the name of the directory to read.
func globDir(dir, volume string, windows bool) string {
	switch {
	case dir == "":
		return "."
	case dir == volume:
		// "C:" is the current directory of the drive.
		return dir + "."
	}

	last := dir[len(dir)-1]
	separator := last == '/' || (windows && last == '\\')
	// the separator of a root directory, as in "/" or "C:\", stays.
	if separator && len(dir) > len(volume)+1 {
		return dir[:len(dir)-1]
	}
	return dir
}

// matchName reports whether name, one element of a path, matches pattern. "*"
// stands for any characters and "?" for one, all other bytes for themselves.
func matchName(pattern, name string) bool {
	p, n := 0, 0
	// where to go on after the last "*" when the rest does not match.
	star, resume := -1, 0
	for n < len(name) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, resume = p, n
			p++
		case p < len(pattern) && pattern[p] == '?':
			_, size := utf8.DecodeRuneInString(name[n:])
			p++
			n += size
		case p < len(pattern) && pattern[p] == name[n]:
			p++
			n++
		case star >= 0:
			_, size := utf8.DecodeRuneInString(name[resume:])
			resume += size
			p, n = star+1, resume
		default:
			return false
		}
	}
	return strings.Trim(pattern[p:], "*") == ""
}
