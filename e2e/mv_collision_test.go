package e2e

import (
	"os"
	"runtime"
	"sort"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

// Two objects that are moved to the same local file would leave one content
// and no object. The second one stays.
func TestMoveDownloadKeepsObjectWhenAnotherTakesItsName(t *testing.T) {
	t.Parallel()

	testcases := []struct {
		name  string
		keys  []string
		flags []string
		links bool
	}{
		{name: "repeated slash", keys: []string{"a/b", "a//b"}},
		{name: "flatten", keys: []string{"a/x", "b/x"}, flags: []string{"--flatten"}},
		{name: "symlinked directory", keys: []string{"cur/f", "v2/f"}, links: true},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if tc.links && runtime.GOOS == "windows" {
				t.Skip("symlinks need extra rights")
			}

			s3client, s5cmd := setup(t)
			bucket := "same-local-name"
			createBucket(t, s3client, bucket)
			for _, key := range tc.keys {
				putFile(t, s3client, bucket, key, "content of "+key)
			}

			dir := fs.NewDir(t, "w")
			defer dir.Remove()
			if tc.links {
				assert.NilError(t, os.MkdirAll(dir.Join("dst", "v2"), 0o755))
				assert.NilError(t, os.Symlink("v2", dir.Join("dst", "cur")))
			}

			args := append([]string{"mv"}, tc.flags...)
			args = append(args, "s3://"+bucket+"/*", "dst/")
			result := icmd.RunCmd(s5cmd(args...), withWorkingDir(dir))

			result.Assert(t, icmd.Expected{ExitCode: 1, Err: "same local file"})

			// every content is still somewhere.
			var got []string
			for _, name := range treeNames(t, dir.Join("dst")) {
				info, err := os.Lstat(dir.Join("dst", name))
				assert.NilError(t, err)
				if !info.Mode().IsRegular() {
					continue
				}
				content, err := os.ReadFile(dir.Join("dst", name))
				assert.NilError(t, err)
				got = append(got, string(content))
			}
			for _, key := range bucketKeys(t, s3client, bucket, "") {
				got = append(got, "content of "+key)
			}
			sort.Strings(got)
			want := []string{"content of " + tc.keys[0], "content of " + tc.keys[1]}
			sort.Strings(want)
			assert.DeepEqual(t, got, want)
		})
	}
}
