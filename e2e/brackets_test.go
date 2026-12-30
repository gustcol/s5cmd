package e2e

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

// Only "*" and "?" are wildcards in a local source: "a[1]/*" is about the
// directory "a[1]", never about "a1".
func TestLocalSourceWithBrackets(t *testing.T) {
	t.Parallel()

	testcases := []struct {
		command string
		left    []string // of the local files
		keys    []string
	}{
		{command: "rm", left: []string{"a1/other.txt"}},
		{command: "cp", left: []string{"a1/other.txt", "a[1]/mine.txt"}, keys: []string{"mine.txt"}},
		{command: "mv", left: []string{"a1/other.txt"}, keys: []string{"mine.txt"}},
		{command: "sync", left: []string{"a1/other.txt", "a[1]/mine.txt"}, keys: []string{"mine.txt"}},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.command, func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			bucket := "bracket-source"
			createBucket(t, s3client, bucket)

			dir := fs.NewDir(t, "brackets")
			defer dir.Remove()
			writeNames(t, dir.Path(), []string{"a1/other.txt", "a[1]/mine.txt"}, "x")

			args := []string{tc.command, "a[1]/*"}
			if tc.command != "rm" {
				args = append(args, "s3://"+bucket+"/")
			}
			icmd.RunCmd(s5cmd(args...), withWorkingDir(dir)).Assert(t, icmd.Success)

			assert.DeepEqual(t, treeNames(t, dir.Path()), tc.left)
			assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), tc.keys)
		})
	}
}

// A pattern that was a character class matches nothing now. That is an error,
// and sync --delete must not take it for an empty source.
func TestCharacterClassMatchesNothing(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{"rm", "d/[0-9]*"},
		{"cp", "d/[0-9]*", "s3://class/"},
		{"mv", "d/[0-9]*", "s3://class/"},
		{"sync", "d/[0-9]*", "s3://class/"},
		{"sync", "--delete", "d/[0-9]*", "s3://class/"},
	} {
		args := args
		t.Run(strings.Join(args[:len(args)-1], " "), func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			createBucket(t, s3client, "class")
			putFile(t, s3client, "class", "stale.txt", "x")

			dir := fs.NewDir(t, "class")
			defer dir.Remove()
			writeNames(t, dir.Path(), []string{"d/1", "d/2"}, "x")

			result := icmd.RunCmd(s5cmd(args...), withWorkingDir(dir))
			result.Assert(t, icmd.Expected{ExitCode: 1})
			assert.Assert(t, strings.Contains(result.Stderr(), "no match found"), result.Stderr())

			assert.DeepEqual(t, treeNames(t, dir.Join("d")), []string{"1", "2"})
			assert.DeepEqual(t, bucketKeys(t, s3client, "class", ""), []string{"stale.txt"})
		})
	}
}

// With one object as the source, everything else in the destination would
// look stale.
func TestSyncDeleteRefusesSingleObject(t *testing.T) {
	t.Parallel()

	testcases := []struct{ name, src, dst string }{
		{name: "upload", src: "one.txt", dst: "s3://onefile/dest/"},
		{name: "download", src: "s3://onefile/one.txt", dst: "dest/"},
		{name: "copy", src: "s3://onefile/one.txt", dst: "s3://onefile/dest/"},
		{name: "missing key", src: "s3://onefile/no-such.txt", dst: "dest/"},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			createBucket(t, s3client, "onefile")
			putFile(t, s3client, "onefile", "one.txt", "x")
			putFile(t, s3client, "onefile", "dest/precious.txt", "x")

			dir := fs.NewDir(t, "onefile")
			defer dir.Remove()
			writeNames(t, dir.Path(), []string{"one.txt", "dest/precious.txt"}, "x")

			for _, extra := range [][]string{{}, {"--dry-run"}} {
				args := append(append([]string{}, extra...), "sync", "--delete", tc.src, tc.dst)
				result := icmd.RunCmd(s5cmd(args...), withWorkingDir(dir))
				result.Assert(t, icmd.Expected{ExitCode: 1})
				assert.Equal(t, result.Stdout(), "")
				assert.Assert(t, strings.Contains(result.Stderr(), "a directory or a wildcard"), result.Stderr())
			}

			assert.DeepEqual(t, treeNames(t, dir.Path()), []string{"dest/precious.txt", "one.txt"})
			assert.DeepEqual(t, bucketKeys(t, s3client, "onefile", ""), []string{"dest/precious.txt", "one.txt"})
		})
	}
}

// The refusal comes before anything is listed: a listing that is still running
// when the command returns would print after the logger is closed.
func TestSyncDeleteRefusesSingleObjectBeforeListing(t *testing.T) {
	t.Parallel()

	testdir, workdirPath := workdir(t)
	endpoint := server(t, testdir, &setupOpts{s3backend: "bolt"})
	target, err := url.Parse(endpoint)
	assert.NilError(t, err)

	var requests atomic.Int64
	proxy := httputil.NewSingleHostReverseProxy(target)
	counting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		proxy.ServeHTTP(w, r)
	}))
	defer counting.Close()

	for _, args := range [][]string{
		{"sync", "--delete", "s3://onefile/no-such.txt", "dest/"},
		{"sync", "--delete", "s3://onefile/one.txt", "s3://onefile/dest/"},
	} {
		result := icmd.RunCmd(s5cmd(workdirPath, counting.URL)(args...))
		result.Assert(t, icmd.Expected{ExitCode: 1})
	}
	assert.Equal(t, requests.Load(), int64(0))
}
