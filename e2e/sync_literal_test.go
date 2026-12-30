package e2e

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

// names that a pattern would read as something else, and the files that the
// pattern reading would hit.
var (
	literalDirs = []string{"a[1]", "a[1", "[abc]", `a\1`}
	decoys      = []string{"a1/precious.txt", "a/precious.txt", "ab/precious.txt"}
)

func TestSyncLiteralLocalDestination(t *testing.T) {
	t.Parallel()

	for _, name := range literalDirs {
		for _, form := range []string{"relative", "relative/", "absolute", "absolute/"} {
			for _, exists := range []bool{true, false} {
				name, form, exists := name, form, exists
				title := name + " " + form
				if !exists {
					title += " new"
				}
				t.Run(title, func(t *testing.T) {
					t.Parallel()
					if runtime.GOOS == "windows" && strings.Contains(name, `\`) {
						t.Skip("backslash is a separator")
					}

					s3client, s5cmd := setup(t)
					bucket := "literal-local"
					createBucket(t, s3client, bucket)
					putFile(t, s3client, bucket, "new.txt", "content")

					dir := fs.NewDir(t, "literal")
					defer dir.Remove()
					writeNames(t, dir.Path(), decoys, "x")
					if exists {
						writeNames(t, dir.Join(name), []string{"stale.txt", "sub/stale.txt"}, "x")
					}

					dst := name
					if strings.HasPrefix(form, "absolute") {
						dst = dir.Join(name)
					}
					if strings.HasSuffix(form, "/") {
						dst += "/"
					}

					cmd := s5cmd("sync", "--delete", "s3://"+bucket+"/*", dst)
					result := icmd.RunCmd(cmd, withWorkingDir(dir))
					result.Assert(t, icmd.Success)
					assert.Equal(t, result.Stderr(), "")

					assert.DeepEqual(t, treeNames(t, dir.Join(name)), []string{"new.txt"})
					for _, decoy := range decoys {
						_, err := os.Stat(dir.Join(decoy))
						assert.NilError(t, err)
					}
				})
			}
		}
	}
}

// The directory that is listed for a destination is the one that is written
// to, also when ".." follows a symlink in its name.
func TestSyncDestinationWithDotDotAfterSymlink(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "new.txt", "content")

	dir := fs.NewDir(t, "dotdot")
	defer dir.Remove()
	writeNames(t, dir.Path(), []string{"data/stale.txt", "elsewhere/sub/x", "elsewhere/data/new.txt", "elsewhere/data/precious.txt"}, "x")
	assert.NilError(t, os.Symlink(dir.Join("elsewhere", "sub"), dir.Join("link")))

	cmd := s5cmd("sync", "--delete", "s3://"+bucket+"/*", "link/../data/")
	icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)

	assert.DeepEqual(t, treeNames(t, dir.Join("data")), []string{"new.txt"})
	assert.DeepEqual(t, treeNames(t, dir.Join("elsewhere", "data")), []string{"new.txt", "precious.txt"})
}

// With --raw the source is one object, so only an upload can fill a
// destination whose name holds "*" or "?". A download must not delete
// anything.
func TestSyncRawDownloadToLiteralLocalDestination(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("not file names")
	}

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "new.txt", "content")

	dir := fs.NewDir(t, "literal")
	defer dir.Remove()
	before := append([]string{"a*/stale.txt", "a?/stale.txt"}, decoys...)
	writeNames(t, dir.Path(), before, "x")

	for _, dst := range []string{"a*/", "a?/", "a*", "a?"} {
		cmd := s5cmd("sync", "--raw", "--delete", "s3://"+bucket+"/new.txt", dst)
		icmd.RunCmd(cmd, withWorkingDir(dir))
	}

	for _, name := range before {
		_, err := os.Stat(dir.Join(name))
		assert.NilError(t, err)
	}
}

func TestSyncLiteralS3Destination(t *testing.T) {
	t.Parallel()

	testcases := []struct {
		prefix string
		flags  []string
	}{
		{prefix: "a*/", flags: []string{"--raw"}},
		{prefix: "a?/", flags: []string{"--raw"}},
		{prefix: "a[1]/", flags: []string{"--raw"}},
		{prefix: `a\1/`, flags: []string{"--raw"}},
		{prefix: "*/", flags: []string{"--raw"}},
		{prefix: "a[1]/"},
		{prefix: "[abc]/"},
		{prefix: `a\1/`},
	}

	for _, tc := range testcases {
		for _, exists := range []bool{true, false} {
			tc, exists := tc, exists
			title := strings.Join(tc.flags, " ") + " " + tc.prefix
			if !exists {
				title += " new"
			}
			t.Run(title, func(t *testing.T) {
				t.Parallel()

				s3client, s5cmd := setup(t)
				bucket := "literal-remote"
				createBucket(t, s3client, bucket)
				for _, decoy := range decoys {
					putFile(t, s3client, bucket, decoy, "x")
				}
				if exists {
					putFile(t, s3client, bucket, tc.prefix+"stale.txt", "x")
				}

				dir := fs.NewDir(t, "literal", fs.WithDir("up", fs.WithFile("new.txt", "content")))
				defer dir.Remove()

				flags := append([]string{"--delete"}, tc.flags...)
				cmd := s5cmd(filterArgs("sync", flags, "up/", "s3://"+bucket+"/"+tc.prefix)...)
				result := icmd.RunCmd(cmd, withWorkingDir(dir))
				result.Assert(t, icmd.Success)
				assert.Equal(t, result.Stderr(), "")

				want := append([]string{tc.prefix + "new.txt"}, decoys...)
				assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), sorted(want))
			})
		}
	}
}

// Names that hold pattern characters are deleted one by one, not as patterns.
var (
	patternStale = []string{"x*.txt", "x?.txt", "x[y].txt", "a[1].txt", `b\c.txt`, "d*/e?.txt"}
	patternKept  = []string{"xy.txt", "a1.txt", "bc.txt", "dd/ee.txt"}
)

func TestSyncDeletePatternNamesLocal(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("not file names")
	}

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)
	for _, name := range patternKept {
		putFile(t, s3client, bucket, name, "content")
	}

	dir := fs.NewDir(t, "patterns")
	defer dir.Remove()
	writeNames(t, dir.Join("out"), append(append([]string{}, patternStale...), patternKept...), "content")

	cmd := s5cmd("sync", "--delete", "--size-only", "s3://"+bucket+"/*", "out/")
	icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)

	assert.DeepEqual(t, treeNames(t, dir.Join("out")), sorted(patternKept))
}

func TestSyncDeletePatternNamesS3(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)
	for _, name := range append(append([]string{}, patternStale...), patternKept...) {
		putFile(t, s3client, bucket, name, "content")
	}

	dir := fs.NewDir(t, "patterns")
	defer dir.Remove()
	writeNames(t, dir.Join("up"), patternKept, "content")

	cmd := s5cmd("sync", "--delete", "--size-only", "up/", "s3://"+bucket+"/")
	icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)

	assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), sorted(patternKept))
}

// A source directory with such a name is read as it is.
func TestSyncLiteralLocalSource(t *testing.T) {
	t.Parallel()

	for _, src := range []string{"a[1]/", "a[1]/*", "a[1]", "[abc]/"} {
		src := src
		t.Run(src, func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			bucket := "literal-source"
			createBucket(t, s3client, bucket)

			dir := fs.NewDir(t, "literal")
			defer dir.Remove()
			writeNames(t, dir.Path(), decoys, "x")
			literal := strings.TrimSuffix(strings.TrimSuffix(src, "*"), "/")
			writeNames(t, dir.Join(literal), []string{"mine.txt"}, "x")

			cmd := s5cmd("sync", src, "s3://"+bucket+"/")
			icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)

			want := "mine.txt"
			if literal == src {
				want = src + "/mine.txt"
			}
			assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), []string{want})
		})
	}
}

// --include with a directory in the pattern used to copy nothing.
func TestSyncIncludeDirectoryPattern(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)

	dir := fs.NewDir(t, "include")
	defer dir.Remove()
	writeNames(t, dir.Join("g"), []string{"data/f.txt", "other.txt"}, "x")

	cmd := s5cmd("sync", "--include", "data/*", "g/", "s3://"+bucket+"/")
	icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)
	assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), []string{"data/f.txt"})
}
