package e2e

import (
	"runtime"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

// A key that is not valid UTF-8 cannot be sent in XML: every such byte would
// turn into U+FFFD and name another object.
func TestRemoteKeysMustBeUTF8(t *testing.T) {
	t.Parallel()

	const bucket = "utf8-keys"
	others := []string{"caf\uFFFD", "dir/x\uFFFD.txt"}

	key := "s3://" + bucket + "/caf\xe9"
	wildcard := "s3://" + bucket + "/dir/*\xe9.txt"

	testcases := []struct {
		name string
		args []string
	}{
		{name: "rm", args: []string{"rm", key}},
		{name: "rm raw", args: []string{"rm", "--raw", key}},
		{name: "rm wildcard", args: []string{"rm", wildcard}},
		{name: "rm with others", args: []string{"rm", "--raw", "s3://" + bucket + "/other", key}},
		{name: "mv download", args: []string{"mv", key, "out/"}},
		{name: "mv download raw", args: []string{"mv", "--raw", key, "out/"}},
		{name: "mv copy raw", args: []string{"mv", "--raw", key, "s3://" + bucket + "/moved/"}},
		{name: "mv wildcard", args: []string{"mv", wildcard, "out/"}},
		{name: "cp", args: []string{"cp", key, "out/"}},
		{name: "cp wildcard", args: []string{"cp", wildcard, "out/"}},
	}

	// A command line on Windows is UTF-16, so an invalid byte turns into
	// U+FFFD before s5cmd starts and names the other object on purpose. The
	// lines of "run" reach s5cmd byte for byte on every platform.
	vias := []string{"run"}
	if runtime.GOOS != "windows" {
		vias = append(vias, "args")
	}

	for _, via := range vias {
		for _, tc := range testcases {
			via, tc := via, tc
			t.Run(via+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				s3client, s5cmd := setup(t)
				createBucket(t, s3client, bucket)
				for _, name := range others {
					putFile(t, s3client, bucket, name, "content")
				}

				dir := fs.NewDir(t, "utf8")
				defer dir.Remove()

				ops := []icmd.CmdOp{withWorkingDir(dir)}
				cmd := s5cmd(tc.args...)
				if via == "run" {
					cmd = s5cmd("run")
					ops = append(ops, icmd.WithStdin(strings.NewReader(strings.Join(tc.args, " ")+"\n")))
				}
				result := icmd.RunCmd(cmd, ops...)

				result.Assert(t, icmd.Expected{ExitCode: 1})
				assert.Assert(t, strings.Contains(result.Stderr(), "UTF-8"), result.Stderr())
				assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), others)
				assert.DeepEqual(t, treeNames(t, dir.Join("out")), []string(nil))
			})
		}
	}
}
