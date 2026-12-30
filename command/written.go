package command

import (
	"fmt"
	"hash/maphash"
	"os"
	"path/filepath"
	"sync"

	"github.com/peak/s5cmd/v2/storage/url"
)

// Names that differ, in case, in Unicode form or in the directories they go
// through, can be one file. Neither inode numbers nor tables of such names are
// used: network and FUSE file systems may make numbers up, and each disk has
// its own idea of which names are equal. Instead the disk is asked: a name
// that leads to a file although no directory entry is spelled that way is
// another name for some file. That file is then recognized by its size and
// modification time. On a disk that tells names apart this never happens, so
// no file is refused there, however many share a size and a time.
type fileStamp struct{ size, modified int64 }

type writtenFile struct {
	source uint64
	// name is what the download was asked to write, stamp what it wrote.
	name string
	// path is name with its symlinked directories resolved.
	path  string
	stamp fileStamp
	// moved says that the source was deleted, so this file is the only copy.
	moved bool
}

// maxIndexedNames bounds the directory entries that are kept in memory.
const maxIndexedNames = 1 << 20

var readDir = os.ReadDir

// dirIndex is what one directory listed when it was read, and the names of the
// files that were created in it since.
type dirIndex struct {
	names map[string]struct{}
	// added holds names as they were written. The disk may list them in
	// another spelling, so the directory is read again before one is believed.
	added map[string]struct{}
	// confirmed says that the directory was read again before a refusal.
	confirmed bool
}

// written holds the files that downloads of this process have put in place.
var written = struct {
	sync.Mutex
	seed maphash.Seed
	// byPath is keyed by the path with its symlinked directories resolved.
	byPath map[string]writtenFile
	// byStamp finds the file that another spelling leads to.
	byStamp map[fileStamp]writtenFile
	// unchecked holds the files of which it is not known yet whether the disk
	// lists them as they were written, and renamed those that it lists under
	// another spelling. Directories are only read when two files that may be
	// one are about to be told apart.
	unchecked map[fileStamp][]writtenFile
	renamed   map[fileStamp]writtenFile
	// dirs indexes the directories that were read, names counts its entries
	// and spelled keeps the answers for directories.
	dirs    map[string]*dirIndex
	names   int
	spelled map[string]bool
}{
	seed:      maphash.MakeSeed(),
	byPath:    map[string]writtenFile{},
	byStamp:   map[fileStamp]writtenFile{},
	unchecked: map[fileStamp][]writtenFile{},
	renamed:   map[fileStamp]writtenFile{},
	dirs:      map[string]*dirIndex{},
	spelled:   map[string]bool{},
}

func stampOf(path string) (fileStamp, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return fileStamp{}, false
	}
	return fileStamp{size: info.Size(), modified: info.ModTime().UnixNano()}, true
}

// readIndex reads dir and keeps what it lists. It returns nil if the
// directory cannot be read.
func readIndex(dir string) *dirIndex {
	entries, err := readDir(dir)
	if err != nil {
		return nil
	}
	index := &dirIndex{names: make(map[string]struct{}, len(entries)), added: map[string]struct{}{}}
	for _, entry := range entries {
		index.names[entry.Name()] = struct{}{}
	}
	if old := written.dirs[dir]; old != nil {
		index.confirmed = old.confirmed
		written.names -= len(old.names) + len(old.added)
		delete(written.dirs, dir)
	}
	if written.names+len(index.names) > maxIndexedNames {
		written.dirs, written.names = map[string]*dirIndex{}, 0
	}
	written.dirs[dir] = index
	written.names += len(index.names)
	return index
}

// hasEntry reports whether dir has an entry spelled base. With confirm, a
// directory is read once more before the answer is no, as another program may
// have added the entry. A directory that cannot be read is taken to have it.
func hasEntry(dir, base string, confirm bool) bool {
	index := written.dirs[dir]
	if index == nil {
		if index = readIndex(dir); index == nil {
			return true
		}
	}
	if _, ok := index.names[base]; ok {
		return true
	}
	_, added := index.added[base]
	if !added && (!confirm || index.confirmed) {
		return false
	}
	// one read settles all the names added so far.
	if index = readIndex(dir); index == nil {
		return true
	}
	if !added {
		index.confirmed = true
	}
	_, ok := index.names[base]
	return ok
}

// listed reports whether every part of path is spelled as a directory entry
// is.
func listed(path string) bool {
	dir := filepath.Dir(path)
	return dir == path || (hasEntry(dir, filepath.Base(path), true) && listedDir(dir))
}

// listedDir is listed for a directory, which is asked about for every file in
// it and so answered only once. A directory that was created after its parent
// was read is found by reading the parent again.
func listedDir(path string) bool {
	dir := filepath.Dir(path)
	if dir == path {
		return true
	}
	if answer, ok := written.spelled[path]; ok {
		return answer
	}
	base := filepath.Base(path)
	known := written.dirs[dir] != nil
	found := hasEntry(dir, base, false)
	if !found && known {
		if index := readIndex(dir); index != nil {
			_, found = index.names[base]
		}
	}
	answer := found && listedDir(dir)
	written.spelled[path] = answer
	return answer
}

// checkSpellings sorts out the files of one size and time that were not looked
// at yet.
func checkSpellings(stamp fileStamp) {
	for _, file := range written.unchecked[stamp] {
		if !listed(file.path) {
			written.renamed[stamp] = file
		}
	}
	delete(written.unchecked, stamp)
}

// placeDownload runs rename, which puts the download of src at path, unless
// that would replace a file that another object was just written to. It
// refuses
//
//   - to replace the only copy of an object that was moved, and
//   - to write over another object of this run under a different name, which
//     means the disk does not tell the two names apart.
//
// Writing to the same name again, as two "cp" lines of a run file can ask
// for, is left alone. The check and the rename are one step, so that two
// workers cannot both find the name free.
func placeDownload(src *url.URL, path string, move bool, rename func() error) error {
	name, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	source := maphash.String(written.seed, src.String())

	written.Lock()
	defer written.Unlock()

	resolved := name
	if dir, err := filepath.EvalSymlinks(filepath.Dir(name)); err == nil {
		resolved = filepath.Join(dir, filepath.Base(name))
	}

	refuse := func(other writtenFile) error {
		return fmt.Errorf("not writing %q to %q: it is the same file as %q, which another object was just written to", src, path, other.name)
	}

	stamp, exists := stampOf(resolved)
	if exists {
		if old, ok := written.byPath[resolved]; ok && old.stamp == stamp && old.source != source && (old.moved || old.name != name) {
			return refuse(old)
		}
		// the target is looked at first: if it is another spelling there is
		// no need to look at the files it may stand for.
		if other, ok := written.byStamp[stamp]; ok {
			if other.source != source && !listed(resolved) {
				return refuse(other)
			}
			checkSpellings(stamp)
			if old, ok := written.renamed[stamp]; ok && old.source != source {
				return refuse(old)
			}
		}
	}

	if err := rename(); err != nil {
		return err
	}

	stamp, ok := stampOf(resolved)
	if !ok {
		return nil
	}
	file := writtenFile{source: source, name: name, path: resolved, stamp: stamp, moved: move}
	written.byPath[resolved] = file
	written.byStamp[stamp] = file
	written.unchecked[stamp] = append(written.unchecked[stamp], file)
	// a new file is listed as it was written; a replaced one may keep the
	// spelling it had.
	if index := written.dirs[filepath.Dir(resolved)]; index != nil && !exists {
		if _, ok := index.added[filepath.Base(resolved)]; !ok {
			index.added[filepath.Base(resolved)] = struct{}{}
			written.names++
		}
	}
	return nil
}
