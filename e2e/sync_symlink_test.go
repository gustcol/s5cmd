package e2e

import (
	"fmt"
	"os"
	"runtime"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

// A symlinked directory in the destination is written through. The files it
// leads to are listed under their own names, and must not be deleted for
// having no source of that name.
func TestSyncDeleteKeepsFilesWrittenThroughSymlinkedDirectory(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra rights")
	}

	testcases := []struct {
		name string
		// links are name and target pairs, relative to the destination.
		links [][2]string
		dirs  []string
		keys  []string
		want  []string
	}{
		{
			name:  "link",
			links: [][2]string{{"cur", "v2"}},
			dirs:  []string{"v2"},
			keys:  []string{"cur/f00", "cur/f01", "cur/sub/f02"},
			want:  []string{"v2/f00", "v2/f01", "v2/sub/f02"},
		},
		{
			name:  "nested links",
			links: [][2]string{{"a/cur", "../b"}, {"b/cur", "../v2"}},
			dirs:  []string{"a", "b", "v2"},
			keys:  []string{"a/cur/cur/f00"},
			want:  []string{"v2/f00"},
		},
		{
			name:  "link to a link",
			links: [][2]string{{"cur", "other"}, {"other", "v2"}},
			dirs:  []string{"v2"},
			keys:  []string{"cur/f00"},
			want:  []string{"v2/f00"},
		},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			bucket := "linked-destination"
			createBucket(t, s3client, bucket)
			for _, key := range tc.keys {
				putFile(t, s3client, bucket, key, "new")
			}

			dir := fs.NewDir(t, "w")
			defer dir.Remove()
			for _, d := range tc.dirs {
				assert.NilError(t, os.MkdirAll(dir.Join("dst", d), 0o755))
			}
			writeNames(t, dir.Join("dst"), tc.want, "old")
			writeNames(t, dir.Join("dst"), []string{"stale"}, "old")
			for _, link := range tc.links {
				assert.NilError(t, os.Symlink(link[1], dir.Join("dst", link[0])))
			}

			cmd := s5cmd("sync", "--delete", "s3://"+bucket+"/*", "dst/")
			icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)

			for _, name := range tc.want {
				content, err := os.ReadFile(dir.Join("dst", name))
				assert.NilError(t, err)
				assert.Equal(t, string(content), "new", name)
			}
			// what nothing writes to is still deleted.
			_, err := os.Lstat(dir.Join("dst", "stale"))
			assert.Assert(t, os.IsNotExist(err), fmt.Sprint(err))
		})
	}
}

// A link whose target does not exist yet can start to work while the files
// are copied. Where it will lead is not known, so nothing is deleted.
func TestSyncDeleteWithUnresolvableSymlinkDeletesNothing(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra rights")
	}

	s3client, s5cmd := setup(t)
	bucket := "dangling-destination"
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "cur/f00", "new")
	putFile(t, s3client, bucket, "v2/sub/g", "new")

	dir := fs.NewDir(t, "w")
	defer dir.Remove()
	writeNames(t, dir.Join("dst"), []string{"stale"}, "old")
	assert.NilError(t, os.Symlink("v2/sub", dir.Join("dst", "cur")))

	cmd := s5cmd("sync", "--delete", "s3://"+bucket+"/*", "dst/")
	result := icmd.RunCmd(cmd, withWorkingDir(dir))

	result.Assert(t, icmd.Expected{ExitCode: 1, Err: "not deleting"})
	_, err := os.Lstat(dir.Join("dst", "stale"))
	assert.NilError(t, err)
}
