package e2e

import (
	encjson "encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	neturl "net/url"
	"os"
	"runtime"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"

	"github.com/peak/s5cmd/v2/storage"
)

// The name of a local destination is not a pattern: nothing outside it may be
// listed, let alone deleted.
func TestSyncDeleteDestinationNameWithBrackets(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"a[1]", "a[1", `a\1`} {
		name := name
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if runtime.GOOS == "windows" && strings.Contains(name, `\`) {
				t.Skip("backslash is a separator")
			}

			s3client, s5cmd := setup(t)
			bucket := "brackets"
			createBucket(t, s3client, bucket)
			putFile(t, s3client, bucket, "new.txt", "content")
			putFile(t, s3client, bucket, "sub/new.txt", "content")

			dir := fs.NewDir(t, "brackets")
			defer dir.Remove()
			writeNames(t, dir.Path(), []string{name + "/stale.txt", name + "/sub/stale.txt", "a1/precious.txt"}, "x")

			cmd := s5cmd("sync", "--delete", "s3://"+bucket+"/*", name+"/")
			icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)

			assert.DeepEqual(t, treeNames(t, dir.Join(name)), []string{"new.txt", "sub/new.txt"})
			assert.DeepEqual(t, treeNames(t, dir.Join("a1")), []string{"precious.txt"})

			// everything is there, so there is nothing left to do.
			result := icmd.RunCmd(cmd, withWorkingDir(dir))
			result.Assert(t, icmd.Success)
			assert.Equal(t, result.Stdout(), "")
		})
	}
}

// A destination that is not there yet is normal.
func TestSyncNewDestinationIsSilent(t *testing.T) {
	t.Parallel()

	for _, flags := range [][]string{{"--delete"}, {"--delete", "--exit-on-error"}} {
		for _, dst := range []string{"missing/", "missing/deeper/", "empty/", "s3://newdst/", "s3://newdst/prefix/"} {
			flags, dst := flags, dst
			t.Run(strings.Join(flags, " ")+" "+dst, func(t *testing.T) {
				t.Parallel()

				s3client, s5cmd := setup(t)
				createBucket(t, s3client, "newsrc")
				createBucket(t, s3client, "newdst")
				putFile(t, s3client, "newsrc", "new.txt", "content")

				dir := fs.NewDir(t, "new", fs.WithDir("empty"))
				defer dir.Remove()

				cmd := s5cmd(filterArgs("sync", flags, "s3://newsrc/*", dst)...)
				result := icmd.RunCmd(cmd, withWorkingDir(dir))
				result.Assert(t, icmd.Success)
				assert.Equal(t, result.Stderr(), "")
				assert.Assert(t, strings.Contains(result.Stdout(), "new.txt"))
			})
		}
	}
}

func TestSyncSingleFileToNewFileIsSilent(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	createBucket(t, s3client, "single")
	putFile(t, s3client, "single", "new.txt", "content")

	dir := fs.NewDir(t, "single", fs.WithFile("old.txt", "x"))
	defer dir.Remove()

	// the second run has the object in the destination already.
	for i := 0; i < 2; i++ {
		cmd := s5cmd("sync", "--exit-on-error", "s3://single/new.txt", "made/")
		result := icmd.RunCmd(cmd, withWorkingDir(dir))
		result.Assert(t, icmd.Success)
		assert.Equal(t, result.Stderr(), "")
	}
}

func TestSyncDestinationListingError(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "new.txt", "content")

	dir := fs.NewDir(t, "listerr")
	defer dir.Remove()
	writeNames(t, dir.Path(), []string{"out/stale.txt"}, "x")
	// cannot be looked at, so what is behind it is unknown.
	assert.NilError(t, os.Symlink("loop", dir.Join("out", "loop")))

	cmd := s5cmd("sync", "--delete", "s3://"+bucket+"/*", "out/")
	result := icmd.RunCmd(cmd, withWorkingDir(dir))
	result.Assert(t, icmd.Expected{ExitCode: 1})

	assert.Assert(t, strings.Contains(result.Stderr(), "loop"), result.Stderr())
	assert.Assert(t, strings.Contains(result.Stderr(), "not deleting: destination listing incomplete"), result.Stderr())
	for _, name := range []string{"out/new.txt", "out/stale.txt"} {
		_, err := os.Stat(dir.Join(name))
		assert.NilError(t, err)
	}
}

func TestSyncDestinationUnreadableDirectory(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a user that permissions apply to")
	}

	for _, locked := range []string{"out", "out/locked"} {
		locked := locked
		t.Run(locked, func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			bucket := "unreadable"
			createBucket(t, s3client, bucket)
			putFile(t, s3client, bucket, "new.txt", "content")

			dir := fs.NewDir(t, "unreadable")
			defer dir.Remove()
			writeNames(t, dir.Path(), []string{"out/locked/hidden.txt", "out/stale.txt"}, "x")
			// can be entered and written to, but not listed.
			assert.NilError(t, os.Chmod(dir.Join(locked), 0o300))
			defer os.Chmod(dir.Join(locked), 0o700)

			cmd := s5cmd("sync", "--delete", "s3://"+bucket+"/*", "out/")
			result := icmd.RunCmd(cmd, withWorkingDir(dir))
			result.Assert(t, icmd.Expected{ExitCode: 1})
			assert.Assert(t, strings.Contains(result.Stderr(), "permission denied"), result.Stderr())

			assert.NilError(t, os.Chmod(dir.Join(locked), 0o700))
			_, err := os.Stat(dir.Join("out", "stale.txt"))
			assert.NilError(t, err)
		})
	}
}

// A dangling symlink is not a listing error, and a destination that is a
// symlink to a directory is still followed.
func TestSyncDestinationSymlinks(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "new.txt", "content")

	dir := fs.NewDir(t, "links")
	defer dir.Remove()
	writeNames(t, dir.Path(), []string{"real/stale.txt"}, "x")
	assert.NilError(t, os.Symlink("nowhere", dir.Join("real", "dangling")))
	assert.NilError(t, os.Symlink("real", dir.Join("link")))

	for _, dst := range []string{"link/", "link"} {
		writeNames(t, dir.Path(), []string{"real/stale.txt"}, "x")

		cmd := s5cmd("sync", "--delete", "s3://"+bucket+"/*", dst)
		result := icmd.RunCmd(cmd, withWorkingDir(dir))
		result.Assert(t, icmd.Success)
		assert.Equal(t, result.Stderr(), "")

		_, err := os.Lstat(dir.Join("real", "stale.txt"))
		assert.Assert(t, os.IsNotExist(err), dst)
		_, err = os.Lstat(dir.Join("real", "dangling"))
		assert.NilError(t, err)
	}
}

// A failed listing of an S3 destination is reported and nothing is deleted,
// although part of the destination was listed.
func TestSyncS3DestinationListingError(t *testing.T) {
	t.Parallel()

	testdir, workdirPath := workdir(t)
	endpoint := server(t, testdir, &setupOpts{s3backend: "bolt"})
	target, err := neturl.Parse(endpoint)
	assert.NilError(t, err)

	// the first page of the destination holds one key, the second fails.
	proxy := httputil.NewSingleHostReverseProxy(target)
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method == http.MethodGet && strings.Trim(r.URL.Path, "/") == "faildst" && q.Get("list-type") == "2" {
			if q.Get("continuation-token") != "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte("<Error><Code>InvalidArgument</Code><Message>page failed</Message></Error>"))
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte("<ListBucketResult><Name>faildst</Name><IsTruncated>true</IsTruncated>" +
				"<Contents><Key>a-stale.txt</Key><LastModified>2020-01-01T00:00:00.000Z</LastModified><Size>1</Size></Contents>" +
				"<NextContinuationToken>next</NextContinuationToken></ListBucketResult>"))
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer failing.Close()

	client := s3client(t, storage.Options{Endpoint: endpoint, NoVerifySSL: true}, nil)
	createBucket(t, client, "failsrc")
	createBucket(t, client, "faildst")
	putFile(t, client, "failsrc", "new.txt", "content")
	putFile(t, client, "faildst", "a-stale.txt", "x")
	putFile(t, client, "faildst", "b-stale.txt", "x")

	cmd := s5cmd(workdirPath, failing.URL)("sync", "--delete", "s3://failsrc/*", "s3://faildst/")
	result := icmd.RunCmd(cmd)
	result.Assert(t, icmd.Expected{ExitCode: 1})

	assert.Assert(t, strings.Contains(result.Stderr(), "page failed"), result.Stderr())
	assert.Assert(t, strings.Contains(result.Stderr(), "not deleting: destination listing incomplete"), result.Stderr())
	assert.DeepEqual(t, bucketKeys(t, client, "faildst", ""), []string{"a-stale.txt", "b-stale.txt", "new.txt"})
}

// With --raw, "*" and "?" in an S3 destination are ordinary characters.
func TestSyncDeleteRawS3Destination(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "ab/precious.txt", "x")

	dir := fs.NewDir(t, "raw", fs.WithDir("up", fs.WithFile("new.txt", "content")))
	defer dir.Remove()

	cmd := s5cmd("sync", "--raw", "--delete", "up/", "s3://"+bucket+"/a?/")
	result := icmd.RunCmd(cmd, withWorkingDir(dir))
	t.Log(result.ExitCode, result.Stdout(), result.Stderr())

	assert.Assert(t, ensureS3Object(s3client, bucket, "ab/precious.txt", "x"))
}

// Deletions are split into several commands. The summary still counts them
// all.
func TestSyncDeleteManyCounts(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "new.txt", "content")

	dir := fs.NewDir(t, "many")
	defer dir.Remove()
	var stale []string
	for i := 0; i < 2100; i++ {
		stale = append(stale, fmt.Sprintf("out/%d", i))
	}
	writeNames(t, dir.Path(), stale, "x")

	cmd := s5cmd("sync", "--delete", "--summary-json", "summary.json", "s3://"+bucket+"/*", "out/")
	icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)

	assert.DeepEqual(t, treeNames(t, dir.Join("out")), []string{"new.txt"})
	data, err := os.ReadFile(dir.Join("summary.json"))
	assert.NilError(t, err)
	var summary struct {
		Success bool
		Deleted struct{ Count int }
		Copied  struct{ Count int }
	}
	assert.NilError(t, encjson.Unmarshal(data, &summary))
	assert.Equal(t, summary.Success, true)
	assert.Equal(t, summary.Deleted.Count, 2100)
	assert.Equal(t, summary.Copied.Count, 1)
}
