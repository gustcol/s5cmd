package e2e

import (
	"os"
	"runtime"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

// A key that leads out of the destination is refused, and nothing may be made
// there on the way to refusing it.
func TestUnsafeKeysLeaveNothingOutsideDestination(t *testing.T) {
	t.Parallel()

	for _, command := range [][]string{{"cp"}, {"mv"}, {"sync"}, {"sync", "--delete"}} {
		command := command
		t.Run(command[len(command)-1], func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			bucket := "unsafe-names"
			createBucket(t, s3client, bucket)
			// two names that differ only in case, which mv looks into.
			keys := []string{"../outside/made/A", "../outside/made/a"}
			for _, key := range keys {
				putFile(t, s3client, bucket, key, "x")
			}

			dir := fs.NewDir(t, "w")
			defer dir.Remove()
			assert.NilError(t, os.MkdirAll(dir.Join("d", "dst"), 0o755))

			args := append(append([]string{}, command...), "s3://"+bucket+"/*", "d/dst/")
			result := icmd.RunCmd(s5cmd(args...), withWorkingDir(dir))

			result.Assert(t, icmd.Expected{ExitCode: 1, Err: "unsafe"})
			_, err := os.Lstat(dir.Join("d", "outside"))
			assert.Assert(t, os.IsNotExist(err), "made outside the destination")
			assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), keys)
		})
	}
}

// The file system is not asked about such a name either: what it finds
// outside must not decide what happens inside.
func TestSyncDeleteDoesNotLookOutsideDestinationForUnsafeKeys(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra rights")
	}

	s3client, s5cmd := setup(t)
	bucket := "unsafe-lookup"
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "../outside/x/y", "x")

	dir := fs.NewDir(t, "w")
	defer dir.Remove()
	writeNames(t, dir.Join("d", "dst"), []string{"stale"}, "old")
	assert.NilError(t, os.Symlink("nowhere", dir.Join("d", "outside")))

	cmd := s5cmd("sync", "--delete", "s3://"+bucket+"/*", "d/dst/")
	result := icmd.RunCmd(cmd, withWorkingDir(dir))

	result.Assert(t, icmd.Expected{ExitCode: 1, Err: "unsafe"})
	assert.DeepEqual(t, treeNames(t, dir.Join("d", "dst")), []string(nil))
}
