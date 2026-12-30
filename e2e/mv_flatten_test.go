package e2e

import (
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

// Two sources of one mv that map to the same object would leave one content
// and no source. The second one stays where it is.
func TestMoveKeepsSourceWhenAnotherTakesItsKey(t *testing.T) {
	t.Parallel()

	for _, flags := range [][]string{{"--flatten"}, {"--flatten", "-n"}} {
		flags := flags
		t.Run("s3 to s3 "+flags[len(flags)-1], func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			bucket := "same-key"
			createBucket(t, s3client, bucket)
			putFile(t, s3client, bucket, "src/a/x", "first")
			putFile(t, s3client, bucket, "src/b/x", "second")

			args := append([]string{"mv"}, flags...)
			args = append(args, "s3://"+bucket+"/src/*", "s3://"+bucket+"/dst/")
			result := icmd.RunCmd(s5cmd(args...))

			result.Assert(t, icmd.Expected{ExitCode: 1, Err: "same object"})
			keys := bucketKeys(t, s3client, bucket, "")
			assert.Equal(t, len(keys), 2, "%v", keys)
			assert.Equal(t, keys[0], "dst/x")
		})

		t.Run("local to s3 "+flags[len(flags)-1], func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			bucket := "same-key-upload"
			createBucket(t, s3client, bucket)

			dir := fs.NewDir(t, "w")
			defer dir.Remove()
			writeNames(t, dir.Path(), []string{"src/a/x", "src/b/x"}, "content")

			args := append([]string{"mv"}, flags...)
			args = append(args, "src/", "s3://"+bucket+"/dst/")
			result := icmd.RunCmd(s5cmd(args...), withWorkingDir(dir))

			result.Assert(t, icmd.Expected{ExitCode: 1, Err: "same object"})
			assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), []string{"dst/x"})
			assert.Equal(t, len(treeNames(t, dir.Path())), 1)
		})
	}
}
