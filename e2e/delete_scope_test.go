package e2e

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/s3"
	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

func writeScopeFiles(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		p := filepath.Join(root, filepath.FromSlash(name))
		assert.NilError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		assert.NilError(t, os.WriteFile(p, []byte("x"), 0o644))
	}
}

func scopeFiles(t *testing.T, root string) []string {
	t.Helper()
	var names []string
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		names = append(names, filepath.ToSlash(rel))
		return err
	})
	assert.NilError(t, err)
	sort.Strings(names)
	return names
}

func scopeKeys(t *testing.T, client *s3.S3, bucket string) []string {
	t.Helper()
	var keys []string
	out, err := client.ListObjectsV2(&s3.ListObjectsV2Input{Bucket: aws.String(bucket)})
	assert.NilError(t, err)
	for _, o := range out.Contents {
		keys = append(keys, aws.StringValue(o.Key))
	}
	sort.Strings(keys)
	return keys
}

func TestSyncDeleteStaysInLocalDestination(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"a[1]", "[abc]", `a\1`} {
		name := name
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			createBucket(t, s3client, "scope")
			putFile(t, s3client, "scope", "new.txt", "content")

			dir := fs.NewDir(t, "scope")
			defer dir.Remove()
			writeScopeFiles(t, dir.Path(), name+"/stale.txt", "a1/precious.txt", "a/precious.txt")

			cmd := s5cmd("sync", "--delete", "s3://scope/*", name+"/")
			icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)

			assert.DeepEqual(t, scopeFiles(t, dir.Join(name)), []string{"new.txt"})
			for _, decoy := range []string{"a1/precious.txt", "a/precious.txt"} {
				_, err := os.Stat(dir.Join(decoy))
				assert.NilError(t, err)
			}
		})
	}
}

// With --raw, "*" and "?" in a destination are ordinary characters.
func TestSyncDeleteStaysInRawS3Destination(t *testing.T) {
	t.Parallel()

	for _, prefix := range []string{"a?/", "a*/", "*/"} {
		prefix := prefix
		t.Run(prefix, func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			createBucket(t, s3client, "scope")
			putFile(t, s3client, "scope", "ab/precious.txt", "x")
			putFile(t, s3client, "scope", prefix+"stale.txt", "x")

			dir := fs.NewDir(t, "scope")
			defer dir.Remove()
			writeScopeFiles(t, dir.Path(), "up/new.txt")

			cmd := s5cmd("sync", "--raw", "--delete", "up/", "s3://scope/"+prefix)
			icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)

			want := []string{"ab/precious.txt", prefix + "new.txt"}
			sort.Strings(want)
			assert.DeepEqual(t, scopeKeys(t, s3client, "scope"), want)
		})
	}
}

// A --raw download lists the destination "a*/" with a pattern. Whatever else
// happens, nothing outside of it is deleted.
func TestSyncDeleteRawDownloadStaysInDestination(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow * in a file name, so there is no a*/ directory")
	}

	s3client, s5cmd := setup(t)
	createBucket(t, s3client, "scope")
	putFile(t, s3client, "scope", "new.txt", "content")

	dir := fs.NewDir(t, "scope")
	defer dir.Remove()
	writeScopeFiles(t, dir.Path(), "a*/stale.txt", "a1/precious.txt")

	cmd := s5cmd("sync", "--raw", "--delete", "s3://scope/new.txt", "a*/")
	icmd.RunCmd(cmd, withWorkingDir(dir))

	_, err := os.Stat(dir.Join("a1", "precious.txt"))
	assert.NilError(t, err)
}
