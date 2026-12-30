package e2e

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

// Names that a case insensitive disk, such as that of a Mac, may treat as one.
var aliasPairs = []struct{ name, first, second string }{
	{"case", "Case.txt", "case.txt"},
	{"sigma", "\u03c3", "\u03c2"},
	{"long s", "s", "\u017f"},
	{"sharp s", "ss", "\u00df"},
	{"composed and decomposed", "\u00e9", "e\u0301"},
	{"directory", "Dir/x", "dir/x"},
}

// oneFile reports whether the two names lead to one file in the temporary
// directory. Run the tests with TMPDIR on a case insensitive file system to
// cover all the pairs.
func oneFile(t *testing.T, first, second string) bool {
	t.Helper()
	dir := fs.NewDir(t, "probe")
	defer dir.Remove()
	writeNames(t, dir.Path(), []string{first}, "x")
	a, err := os.Stat(dir.Join(filepath.FromSlash(first)))
	assert.NilError(t, err)
	b, err := os.Stat(dir.Join(filepath.FromSlash(second)))
	return err == nil && os.SameFile(a, b)
}

// localContents returns the contents of the files below dir, sorted.
func localContents(t *testing.T, dir string) []string {
	t.Helper()
	var contents []string
	for _, name := range treeNames(t, dir) {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		assert.NilError(t, err)
		contents = append(contents, string(data))
	}
	sort.Strings(contents)
	return contents
}

func TestDownloadOfNamesTheDiskTreatsAsOne(t *testing.T) {
	t.Parallel()

	for i, pair := range aliasPairs {
		pair := pair
		bucket := "alias-" + string(rune('a'+i))

		t.Run(pair.name, func(t *testing.T) {
			if !oneFile(t, pair.first, pair.second) {
				t.Skip("two files here")
			}

			for _, args := range [][]string{
				{"mv"},
				{"--numworkers", "1", "cp"},
				{"cp"},
				{"mv", "--flatten"},
			} {
				s3client, s5cmd := setup(t)
				createBucket(t, s3client, bucket)
				putFile(t, s3client, bucket, "p/"+pair.first, "first")
				putFile(t, s3client, bucket, "p/"+pair.second, "second")

				dir := fs.NewDir(t, "w")
				result := icmd.RunCmd(s5cmd(append(args, "s3://"+bucket+"/p/*", "out/")...), withWorkingDir(dir))

				result.Assert(t, icmd.Expected{ExitCode: 1, Err: "same"})
				local := localContents(t, dir.Join("out"))
				assert.Equal(t, len(local), 1, "%v: %v", args, local)
				keys := len(bucketKeys(t, s3client, bucket, ""))
				if args[len(args)-1] == "cp" {
					assert.Equal(t, keys, 2, "%v", args)
				} else {
					assert.Equal(t, keys, 1, "%v: one content is left nowhere", args)
				}
				dir.Remove()
			}
		})
	}
}

// Each line of a run file is a command of its own.
func TestRunLinesDownloadingToOneFile(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := "alias-run"
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "a/x", "first")
	putFile(t, s3client, bucket, "b/x", "second")

	dir := fs.NewDir(t, "w")
	defer dir.Remove()
	writeNames(t, dir.Path(), []string{"commands.txt"},
		"mv s3://alias-run/a/x out/x\nmv s3://alias-run/b/x out/x\n")

	result := icmd.RunCmd(s5cmd("--numworkers", "1", "run", "commands.txt"), withWorkingDir(dir))

	result.Assert(t, icmd.Expected{ExitCode: 1, Err: "same"})
	assert.Equal(t, len(bucketKeys(t, s3client, bucket, "")), 1)
	assert.Equal(t, len(localContents(t, dir.Join("out"))), 1)

	// copies to one file are what was asked for.
	putFile(t, s3client, bucket, "a/x", "first")
	putFile(t, s3client, bucket, "b/x", "second")
	writeNames(t, dir.Path(), []string{"copies.txt"},
		"cp s3://alias-run/a/x out/y\ncp s3://alias-run/b/x out/y\n")
	icmd.RunCmd(s5cmd("run", "copies.txt"), withWorkingDir(dir)).Assert(t, icmd.Success)
}

// Two directories of the destination can be one.
func TestCopyIntoLinkedDirectory(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := "alias-link"
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "a/x", "first")
	putFile(t, s3client, bucket, "link/x", "second")

	dir := fs.NewDir(t, "w", fs.WithDir("out", fs.WithDir("a")))
	defer dir.Remove()
	assert.NilError(t, os.Symlink("a", dir.Join("out", "link")))

	result := icmd.RunCmd(s5cmd("cp", "s3://"+bucket+"/*", "out/"), withWorkingDir(dir))
	result.Assert(t, icmd.Expected{ExitCode: 1, Err: "same"})
}

// An object may not be moved over another one that is being moved too.
func TestMoveIntoOwnTree(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ source, destination, outer, inner string }{
		{"dir/*", "dir/sub/", "dir/a", "dir/sub/a"},
		{"*", "archive/", "a", "archive/a"},
		{"a/*", "", "a/a/z", "a/z"},
	} {
		s3client, s5cmd := setup(t)
		bucket := "own-tree"
		createBucket(t, s3client, bucket)
		putFile(t, s3client, bucket, tc.outer, "outer")
		putFile(t, s3client, bucket, tc.inner, "inner")

		result := icmd.RunCmd(s5cmd("--numworkers", "1", "mv",
			"s3://"+bucket+"/"+tc.source, "s3://"+bucket+"/"+tc.destination))

		var contents []string
		for _, key := range bucketKeys(t, s3client, bucket, "") {
			for _, content := range []string{"outer", "inner"} {
				if ensureS3Object(s3client, bucket, key, content) == nil {
					contents = append(contents, content)
				}
			}
		}
		sort.Strings(contents)
		assert.Equal(t, strings.Join(contents, " "), "inner outer", "%v: %s", tc, result.Stderr())
	}

	// into an empty part of its own tree is fine.
	s3client, s5cmd := setup(t)
	createBucket(t, s3client, "own-empty")
	putFile(t, s3client, "own-empty", "a", "x")
	putFile(t, s3client, "own-empty", "b", "x")
	icmd.RunCmd(s5cmd("mv", "s3://own-empty/*", "s3://own-empty/archive/")).Assert(t, icmd.Success)
	assert.DeepEqual(t, bucketKeys(t, s3client, "own-empty", ""), []string{"archive/a", "archive/b"})
}
