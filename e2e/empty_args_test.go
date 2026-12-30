package e2e

import (
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

// An empty argument is an unset variable, never a name. An empty destination
// used to be listed as "/" and written as the current directory. --dry-run
// keeps these tests from deleting anything if the refusal is gone.
func TestEmptyArgumentsAreRefused(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := "empty-arguments"
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "key", "x")

	dir := fs.NewDir(t, "w")
	defer dir.Remove()
	writeNames(t, dir.Path(), []string{"file"}, "x")

	all := "s3://" + bucket + "/*"
	for _, args := range [][]string{
		{"sync", "--delete", all, ""},
		{"sync", "--delete", "", "s3://" + bucket + "/"},
		{"cp", all, ""},
		{"cp", "", "s3://" + bucket + "/"},
		{"mv", all, ""},
		{"mv", "", "s3://" + bucket + "/"},
		{"rm", ""},
		{"rm", "file", ""},
	} {
		cmd := s5cmd(append([]string{"--dry-run"}, args...)...)
		result := icmd.RunCmd(cmd, withWorkingDir(dir))

		result.Assert(t, icmd.Expected{ExitCode: 1, Err: "empty"})
		result.Assert(t, icmd.Expected{ExitCode: 1, Out: icmd.None})
	}

	assert.DeepEqual(t, treeNames(t, dir.Path()), []string{"file"})
	assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), []string{"key"})
}
