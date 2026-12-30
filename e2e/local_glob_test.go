package e2e

import (
	"os"
	"runtime"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

// A pattern that ends in a separator, "." or ".." used to match only
// directories, or nothing. It must not start to match files: that is what an
// empty variable at the end of a path leaves behind.
func TestLocalGlobTrailingSeparatorMatchesNoFile(t *testing.T) {
	t.Parallel()

	files := []string{"tmp.important", "tmpdir/in.txt", "tmpfile"}
	patterns := []string{"tmp*/", "tmp*/.", "tmp*/..", "*/", "t?p*/"}
	commands := map[string]func(pattern, bucket string) []string{
		"rm":   func(p, _ string) []string { return []string{"rm", p} },
		"cp":   func(p, b string) []string { return []string{"cp", p, "s3://" + b + "/"} },
		"mv":   func(p, b string) []string { return []string{"mv", p, "s3://" + b + "/"} },
		"sync": func(p, b string) []string { return []string{"sync", p, "s3://" + b + "/"} },
	}

	for name, command := range commands {
		for _, pattern := range patterns {
			name, command, pattern := name, command, pattern
			t.Run(name+" "+pattern, func(t *testing.T) {
				t.Parallel()

				s3client, s5cmd := setup(t)
				bucket := "trailing-separator"
				createBucket(t, s3client, bucket)

				dir := fs.NewDir(t, "w")
				defer dir.Remove()
				writeNames(t, dir.Join("w"), files, "x")

				cmd := s5cmd(command("w/"+pattern, bucket)...)
				result := icmd.RunCmd(cmd, withWorkingDir(dir))

				assert.DeepEqual(t, treeNames(t, dir.Join("w")), files)
				assert.Equal(t, len(bucketKeys(t, s3client, bucket, "")), 0)
				result.Assert(t, icmd.Expected{ExitCode: 1})
			})
		}
	}
}

// A directory that cannot be read makes the source listing incomplete, so
// nothing may be deleted.
func TestSyncDeleteUnreadableDirectoryBelowWildcard(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory that cannot be read")
	}

	for _, pattern := range []string{"src/*/*", "src/*/b.txt"} {
		pattern := pattern
		t.Run(pattern, func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			bucket := "unreadable-wildcard"
			createBucket(t, s3client, bucket)
			putFile(t, s3client, bucket, "a/b.txt", "x")
			putFile(t, s3client, bucket, "locked/b.txt", "x")

			dir := fs.NewDir(t, "w")
			defer dir.Remove()
			writeNames(t, dir.Path(), []string{"src/a/b.txt", "src/locked/b.txt"}, "x")
			assert.NilError(t, os.Chmod(dir.Join("src", "locked"), 0))
			defer os.Chmod(dir.Join("src", "locked"), 0o755)

			cmd := s5cmd("sync", "--delete", pattern, "s3://"+bucket+"/")
			result := icmd.RunCmd(cmd, withWorkingDir(dir))

			result.Assert(t, icmd.Expected{ExitCode: 1, Err: "permission denied"})
			assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), []string{"a/b.txt", "locked/b.txt"})
		})
	}
}
