package e2e

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/icmd"
)

// finding 1: mv onto itself must never delete the object.
func TestMoveOntoItselfIsRefused(t *testing.T) {
	t.Parallel()

	testcases := []struct {
		name string
		key  string
		args []string
	}{
		{name: "same key", key: "dir/big", args: []string{"mv", "s3://%s/dir/big", "s3://%s/dir/big"}},
		{name: "destination prefix", key: "dir/big", args: []string{"mv", "s3://%s/dir/big", "s3://%s/dir/"}},
		{name: "wildcard", key: "dir/big", args: []string{"mv", "s3://%s/dir/*", "s3://%s/dir/"}},
		{name: "raw", key: "dir/a*b", args: []string{"mv", "--raw", "s3://%s/dir/a*b", "s3://%s/dir/a*b"}},
		{name: "raw destination prefix", key: "dir/a?b", args: []string{"mv", "--raw", "s3://%s/dir/a?b", "s3://%s/dir/"}},
		{name: "replace metadata", key: "dir/big", args: []string{"mv", "--metadata", "a=b", "s3://%s/dir/big", "s3://%s/dir/big"}},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			bucket := s3BucketFromTestName(t)
			createBucket(t, s3client, bucket)
			putFile(t, s3client, bucket, tc.key, "content")

			var args []string
			for _, arg := range tc.args {
				args = append(args, strings.ReplaceAll(arg, "%s", bucket))
			}
			result := runBounded(s5cmd(args...))

			result.Assert(t, icmd.Expected{ExitCode: 1})
			assert.Assert(t, strings.Contains(result.Stderr(), "onto itself"), result.Stderr())
			assert.Assert(t, ensureS3Object(s3client, bucket, tc.key, "content"))
		})
	}
}

func TestMoveOntoItselfKeepsOtherObjectsMoving(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "dir/stays", "1")
	putFile(t, s3client, bucket, "dir/sub/moves", "2")

	// --flatten maps dir/stays onto itself and dir/sub/moves to dir/moves.
	result := runBounded(s5cmd("mv", "--flatten", "s3://"+bucket+"/dir/*", "s3://"+bucket+"/dir/"))

	result.Assert(t, icmd.Expected{ExitCode: 1})
	assert.Assert(t, ensureS3Object(s3client, bucket, "dir/stays", "1"))
	assert.Assert(t, ensureS3Object(s3client, bucket, "dir/moves", "2"))
}

// runBounded runs a command with a deadline, so that a command that hangs
// fails the test at once.
func runBounded(cmd icmd.Cmd) *icmd.Result {
	// set on the command: RunCmd ignores the timeout given as an option.
	cmd.Timeout = time.Minute
	return icmd.RunCmd(cmd)
}

// spellingServer has objects whose keys it compares after collapsing slashes,
// as some services do, or exactly, as AWS does.
type spellingServer struct {
	collapse bool
	// silent makes deletes report neither success nor failure.
	silent bool

	mu    sync.Mutex
	calls []string
}

func (s *spellingServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	if s.collapse {
		key = strings.ReplaceAll(key, "//", "/")
	}

	switch {
	case r.Method == http.MethodHead && key == "dir//big":
		w.Header().Set("Content-Length", "1")
		w.Header().Set("Etag", `"one"`)
		w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
	case r.Method == http.MethodHead && key == "dir/big" && s.collapse:
		w.Header().Set("Content-Length", "1")
		w.Header().Set("Etag", `"one"`)
		w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
	case r.Method == http.MethodHead:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodPut:
		s.calls = append(s.calls, "copy")
		_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"one"</ETag></CopyObjectResult>`))
	case r.Method == http.MethodDelete:
		s.calls = append(s.calls, "delete")
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
		s.calls = append(s.calls, "delete")
		if s.silent {
			_, _ = w.Write([]byte("<DeleteResult></DeleteResult>"))
			return
		}
		_, _ = w.Write([]byte("<DeleteResult><Deleted><Key>dir//big</Key></Deleted></DeleteResult>"))
	}
}

func TestMoveOtherSpellingOfSameKey(t *testing.T) {
	t.Parallel()

	for _, collapse := range []bool{true, false} {
		collapse := collapse
		name := "distinct keys"
		want := []string{"copy", "delete"}
		if collapse {
			name, want = "same object", nil
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fake := &spellingServer{collapse: collapse}
			server := httptest.NewServer(fake)
			defer server.Close()

			_, s5cmd := setup(t)
			cmd := s5cmd("--endpoint-url", server.URL, "mv", "s3://bucket/dir//big", "s3://bucket/dir/big")
			cmd.Env = append(cmd.Env, "AWS_REGION=us-east-1")
			result := runBounded(cmd)

			if collapse {
				result.Assert(t, icmd.Expected{ExitCode: 1})
			} else {
				result.Assert(t, icmd.Success)
			}
			assert.DeepEqual(t, fake.calls, want)
		})
	}
}

// The delete after a copy does not name a version, so a move of a version
// onto its own key would hide or remove the copy it just made.
func TestMoveVersionOntoItsOwnKeyIsRefused(t *testing.T) {
	t.Parallel()

	fake := &spellingServer{}
	server := httptest.NewServer(fake)
	defer server.Close()

	_, s5cmd := setup(t)
	cmd := s5cmd("--endpoint-url", server.URL, "mv", "--version-id", "v1", "s3://bucket/dir//big", "s3://bucket/dir//big")
	cmd.Env = append(cmd.Env, "AWS_REGION=us-east-1")

	runBounded(cmd).Assert(t, icmd.Expected{ExitCode: 1})
	assert.Equal(t, len(fake.calls), 0, fake.calls)
}

func TestMoveFailsWhenDeleteIsNotConfirmed(t *testing.T) {
	t.Parallel()

	fake := &spellingServer{silent: true}
	server := httptest.NewServer(fake)
	defer server.Close()

	_, s5cmd := setup(t)
	cmd := s5cmd("--endpoint-url", server.URL, "mv", "s3://bucket/dir//big", "s3://bucket/dir/other")
	cmd.Env = append(cmd.Env, "AWS_REGION=us-east-1")

	result := runBounded(cmd)
	result.Assert(t, icmd.Expected{ExitCode: 1})
	assert.Assert(t, strings.Contains(result.Stderr(), "did not confirm"), result.Stderr())
}

// writeProfiles writes a shared config file and returns the environment that
// points at it.
func writeProfiles(t *testing.T, config string) []string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	assert.NilError(t, os.WriteFile(path, []byte(config), 0o600))
	return []string{"AWS_CONFIG_FILE=" + path, "AWS_SHARED_CREDENTIALS_FILE=" + filepath.Join(dir, "none")}
}

// mv --version-id is refused before anything is sent, also inside run.
func TestMoveVersionSendsNoRequest(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
	}))
	defer server.Close()

	_, s5cmd := setup(t)

	direct := s5cmd("--endpoint-url", server.URL, "mv", "--version-id", "v1", "s3://bucket/a", "s3://bucket/b")
	result := runBounded(direct)
	result.Assert(t, icmd.Expected{ExitCode: 1})
	assert.Assert(t, strings.Contains(result.Stderr(), "rm --version-id"), result.Stderr())

	run := s5cmd("--endpoint-url", server.URL, "run")
	run.Stdin = strings.NewReader("mv --version-id v1 s3://bucket/a s3://bucket/b\n")
	result = runBounded(run)
	result.Assert(t, icmd.Expected{ExitCode: 1})
	assert.Assert(t, strings.Contains(result.Stderr(), "rm --version-id"), result.Stderr())

	assert.Equal(t, requests.Load(), int32(0))
}

// forgetfulServer lists three objects, and confirms the delete of only one of
// those it is asked to delete.
func forgetfulServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch {
		case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
			_, _ = io.WriteString(w, "<DeleteResult><Deleted><Key>gone</Key></Deleted></DeleteResult>")
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, "<ListBucketResult><IsTruncated>false</IsTruncated>")
			for _, key := range []string{"gone", "kept", "local"} {
				_, _ = io.WriteString(w, "<Contents><Key>"+key+"</Key><Size>1</Size><LastModified>2006-01-02T15:04:05Z</LastModified></Contents>")
			}
			_, _ = io.WriteString(w, "</ListBucketResult>")
		case r.Method == http.MethodPut:
			w.Header().Set("Etag", `"one"`)
		}
	}))
}

func TestDeletesThatAreNotConfirmedFail(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	assert.NilError(t, os.WriteFile(filepath.Join(dir, "local"), []byte("x"), 0o600))

	for name, args := range map[string][]string{
		"rm":            {"rm", "s3://bucket/*"},
		"sync --delete": {"sync", "--delete", "--size-only", dir + "/", "s3://bucket/"},
	} {
		args := args
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := forgetfulServer()
			defer server.Close()

			_, s5cmd := setup(t)
			cmd := s5cmd(append([]string{"--endpoint-url", server.URL}, args...)...)
			cmd.Env = append(cmd.Env, "AWS_REGION=us-east-1")
			result := runBounded(cmd)

			result.Assert(t, icmd.Expected{ExitCode: 1})
			assert.Assert(t, strings.Contains(result.Stderr(), "s3://bucket/kept: the server did not confirm"), result.Combined())
			assert.Assert(t, !strings.Contains(result.Stdout(), "rm s3://bucket/kept"), result.Stdout())
			assert.Assert(t, strings.Contains(result.Stdout(), "rm s3://bucket/gone"), result.Stdout())
		})
	}
}

// An error about the output of a credential_process must not show it.
func TestBrokenCredentialProcessIsNotPrinted(t *testing.T) {
	t.Parallel()

	script := filepath.Join(t.TempDir(), "creds.sh")
	assert.NilError(t, os.WriteFile(script, []byte("#!/bin/sh\necho not-json-secret-value\n"), 0o700))
	env := writeProfiles(t, "[profile broken]\ncredential_process = "+script+"\n")

	for _, args := range [][]string{{"ls", "s3://bucket/key"}, {"--json", "--log", "debug", "ls", "s3://bucket/key"}} {
		_, s5cmd := setup(t)
		cmd := s5cmd(append([]string{"--endpoint-url", "http://127.0.0.1:1", "--retry-count", "0"}, args...)...)
		cmd.Env = append(append(cmd.Env, env...), "AWS_PROFILE=broken", "AWS_ACCESS_KEY_ID=", "AWS_SECRET_ACCESS_KEY=", "AWS_REGION=us-east-1")
		result := runBounded(cmd)
		result.Assert(t, icmd.Expected{ExitCode: 1})
		assert.Assert(t, !strings.Contains(result.Combined(), "not-json-secret"), result.Combined())
		assert.Assert(t, strings.Contains(result.Combined(), "it is not shown"), result.Combined())
	}
}
