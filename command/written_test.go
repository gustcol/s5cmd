package command

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peak/s5cmd/v2/storage/url"
)

func TestPlaceDownload(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }

	place := func(source, target, content string, move bool) error {
		t.Helper()
		src, err := url.New("s3://bucket/" + source)
		if err != nil {
			t.Fatal(err)
		}
		tmp := path("tmp")
		if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return placeDownload(src, target, move, func() error { return os.Rename(tmp, target) })
	}

	// a file that was there before is replaced.
	if err := os.WriteFile(path("old"), []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	long := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path("old"), long, long); err != nil {
		t.Fatal(err)
	}
	if err := place("a", path("old"), "xyz", true); err != nil {
		t.Fatal(err)
	}

	// a file system may report another inode number for the same file: a
	// copy with the same size and time stands for that.
	info, err := os.Lstat(path("old"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("new-number"), []byte("xyz"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path("new-number"), info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path("new-number"), path("old")); err != nil {
		t.Fatal(err)
	}

	for _, move := range []bool{true, false} {
		err := place("b", path("old"), "other", move)
		if err == nil || !strings.Contains(err.Error(), "same file") {
			t.Errorf("move %v over a moved object: %v", move, err)
		}
	}

	// copies to one name replace each other, a move over a copy is fine too.
	for _, step := range []struct {
		source string
		move   bool
	}{{"c", false}, {"d", false}, {"e", true}} {
		if err := place(step.source, path("copy"), "content", step.move); err != nil {
			t.Errorf("%s: %v", step.source, err)
		}
	}
}

// Many files of one size written within one tick of a coarse clock are still
// different files, the first time and every time after.
func TestPlaceDownloadManyAlikeFiles(t *testing.T) {
	const count = 10000

	dir := t.TempDir()
	same := time.Now().Truncate(2 * time.Second)
	refused := 0

	// the second round copies the same objects again, the third one others
	// to the same names.
	for _, prefix := range []string{"a/", "a/", "b/"} {
		for i := 0; i < count; i++ {
			name := strconv.Itoa(i)
			src, err := url.New("s3://bucket/" + prefix + name)
			if err != nil {
				t.Fatal(err)
			}
			tmp := filepath.Join(dir, "tmp")
			if err := os.WriteFile(tmp, []byte("same size"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(tmp, same, same); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(dir, "f"+name)
			if err := placeDownload(src, target, false, func() error { return os.Rename(tmp, target) }); err != nil {
				refused++
			}
		}
	}
	if refused != 0 {
		t.Errorf("%d of %d refused", refused, 3*count)
	}
}

// otherSpelling makes readDir leave out the names that start with prefix, as
// if the disk listed them under another spelling, and counts the reads.
func otherSpelling(t *testing.T, prefix string) *int {
	t.Helper()
	reads := new(int)
	// the other tests leave files of the same size and time behind.
	written.byPath, written.byStamp = map[string]writtenFile{}, map[fileStamp]writtenFile{}
	written.unchecked, written.renamed = map[fileStamp][]writtenFile{}, map[fileStamp]writtenFile{}
	written.dirs, written.names, written.spelled = map[string]*dirIndex{}, 0, map[string]bool{}
	real := readDir
	readDir = func(dir string) ([]os.DirEntry, error) {
		*reads++
		entries, err := real(dir)
		kept := entries[:0]
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), prefix) {
				kept = append(kept, entry)
			}
		}
		return kept, err
	}
	t.Cleanup(func() { readDir = real })
	return reads
}

func placeFile(t *testing.T, source, target string) error {
	t.Helper()
	src, err := url.New("s3://bucket/" + source)
	if err != nil {
		t.Fatal(err)
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	when := time.Unix(1700000000, 0)
	if err := os.Chtimes(tmp, when, when); err != nil {
		t.Fatal(err)
	}
	return placeDownload(src, target, false, func() error { return os.Rename(tmp, target) })
}

// Reading a directory for every name takes hours for a large one.
func TestPlaceDownloadReadsADirectoryFewTimes(t *testing.T) {
	const count = 500
	dir := t.TempDir()
	path := func(name string, i int) string { return filepath.Join(dir, name+strconv.Itoa(i)) }
	reads := otherSpelling(t, "alias")

	for i := 0; i < count; i++ {
		if err := os.WriteFile(path("aliasold", i), []byte("there before"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := placeFile(t, "old/"+strconv.Itoa(i), path("aliasold", i)); err != nil {
			t.Fatal(err)
		}
	}
	if *reads > 3 {
		t.Errorf("replacing %d files read directories %d times", count, *reads)
	}

	*reads = 0
	for i := 0; i < count; i++ {
		if err := placeFile(t, "a/"+strconv.Itoa(i), path("f", i)); err != nil {
			t.Fatal(err)
		}
		// a second name for the file that the listing does not have.
		if err := os.Link(path("f", i), path("alias", i)); err != nil {
			t.Fatal(err)
		}
		if err := placeFile(t, "b/"+strconv.Itoa(i), path("alias", i)); err == nil {
			t.Fatalf("%d: written over another object", i)
		}
	}
	// each directory on the way once, and the one that holds the files twice.
	if *reads > strings.Count(dir, string(os.PathSeparator))+4 {
		t.Errorf("%d refusals read directories %d times", count, *reads)
	}
}

// Another program may add a file after the directory was read.
func TestPlaceDownloadReadsAgainBeforeRefusing(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	otherSpelling(t, "alias")

	for _, step := range []string{"first", "first"} {
		if err := placeFile(t, step, path("f")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(path("f"), path("late")); err != nil {
		t.Fatal(err)
	}
	if err := placeFile(t, "third", path("late")); err != nil {
		t.Error(err)
	}
}

// A disk may list a new file under another spelling than it was written with,
// so a name this run created is not taken to be listed until it was seen.
func TestPlaceDownloadChecksTheNamesItAdded(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	otherSpelling(t, "alias")

	// "listed" is there before the directory is read, which the second copy
	// to "f" makes happen.
	if err := os.WriteFile(path("listed"), []byte("there before"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := placeFile(t, "seed", path("f")); err != nil {
			t.Fatal(err)
		}
	}

	// the disk lists what is written to "alias-one" as "listed".
	if err := placeFile(t, "one", path("alias-one")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path("listed")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path("alias-one"), path("listed")); err != nil {
		t.Fatal(err)
	}

	if err := placeFile(t, "two", path("listed")); err == nil {
		t.Error("the only copy of another object was replaced")
	}
}
