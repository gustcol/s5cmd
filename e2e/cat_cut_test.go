package e2e

import (
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/icmd"
)

// cutBody breaks off the body of an object download: the headers announce all
// of it, half is sent, and the connection is closed. With always set every try
// is cut, otherwise only the first one of each range.
type cutBody struct {
	io.ReadCloser
	left int64
}

func (c *cutBody) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.ReadCloser.Read(p)
	c.left -= int64(n)
	return n, err
}

func newCuttingProxy(t *testing.T, target string, always bool) (string, func() int) {
	t.Helper()

	u, err := url.Parse(target)
	assert.NilError(t, err)

	var mu sync.Mutex
	seen := map[string]bool{}
	cuts := 0

	proxy := httputil.NewSingleHostReverseProxy(u)
	proxy.ModifyResponse = func(resp *http.Response) error {
		r := resp.Request
		rng := r.Header.Get("Range")
		if r.Method != http.MethodGet || rng == "" || resp.ContentLength < 2 {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		if always || !seen[r.URL.Path+rng] {
			seen[r.URL.Path+rng] = true
			cuts++
			resp.Body = &cutBody{ReadCloser: resp.Body, left: resp.ContentLength / 2}
		}
		return nil
	}

	server := newQuietServer(proxy)
	t.Cleanup(server.Close)

	return server.URL, func() int {
		mu.Lock()
		defer mu.Unlock()
		return cuts
	}
}

func catContent(n int) string {
	rng := rand.New(rand.NewSource(int64(n)))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + rng.Intn(26))
	}
	return string(b)
}

// A download whose body is cut is retried by the SDK. The output must still be
// the whole object.
func TestCatRetriedPartsGiveTheWholeObject(t *testing.T) {
	t.Parallel()

	bucket := s3BucketFromTestName(t)
	s3client, s5cmd := setup(t)
	createBucket(t, s3client, bucket)

	first, second := catContent(5<<20+123), catContent(2<<20+7)
	putFile(t, s3client, bucket, "dir/one", first)
	putFile(t, s3client, bucket, "dir/two", second)
	putFile(t, s3client, bucket, "st*r", first)

	testcases := []struct {
		name string
		args []string
		want string
	}{
		{"one part at a time", []string{"-c", "1", "s3://" + bucket + "/dir/one"}, first},
		{"five parts at a time", []string{"-c", "5", "s3://" + bucket + "/dir/one"}, first},
		{"wildcard", []string{"-c", "5", "s3://" + bucket + "/dir/*"}, first + second},
		{"raw", []string{"-c", "5", "--raw", "s3://" + bucket + "/st*r"}, first},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			endpoint, cuts := newCuttingProxy(t, endpointOf(s5cmd), false)
			args := append([]string{"--endpoint-url", endpoint, "cat", "-p", "1"}, tc.args...)
			result := icmd.RunCmd(s5cmd(args...))

			assert.Assert(t, cuts() > 1, "only %d bodies were cut", cuts())
			result.Assert(t, icmd.Success)
			assert.Equal(t, result.Stderr(), "")
			assert.Equal(t, len(result.Stdout()), len(tc.want))
			assert.Assert(t, result.Stdout() == tc.want, "the content differs")
		})
	}
}

func TestCatFailsWhenEveryTryIsCut(t *testing.T) {
	t.Parallel()

	bucket := s3BucketFromTestName(t)
	s3client, s5cmd := setup(t)
	createBucket(t, s3client, bucket)
	content := catContent(3 << 20)
	putFile(t, s3client, bucket, "dir/one", content)

	for _, args := range [][]string{
		{"-c", "1", "s3://" + bucket + "/dir/one"},
		{"-c", "5", "s3://" + bucket + "/dir/one"},
		{"-c", "5", "s3://" + bucket + "/dir/*"},
	} {
		endpoint, _ := newCuttingProxy(t, endpointOf(s5cmd), true)
		result := icmd.RunCmd(s5cmd(append([]string{"--endpoint-url", endpoint, "cat", "-p", "1"}, args...)...))

		result.Assert(t, icmd.Expected{ExitCode: 1})
		assert.Assert(t, strings.Contains(result.Stderr(), "unexpected EOF"), "%q", result.Stderr())
		assert.Assert(t, len(result.Stdout()) < len(content))
		assert.Assert(t, strings.HasPrefix(content, result.Stdout()), "the output is not the start of the object")
	}
}

func TestCatDryRun(t *testing.T) {
	t.Parallel()

	bucket := s3BucketFromTestName(t)
	s3client, s5cmd := setup(t)
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "key", "content")

	result := icmd.RunCmd(s5cmd("--dry-run", "cat", "s3://"+bucket+"/key"))

	result.Assert(t, icmd.Success)
	assert.Equal(t, result.Combined(), "")
}

// newQuietServer does not log the connections the handler breaks off.
func newQuietServer(handler http.Handler) *httptest.Server {
	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.Start()
	return server
}

// endpointOf returns the address of the fake server that s5cmd talks to.
func endpointOf(s5cmd func(...string) icmd.Cmd) string {
	command := s5cmd().Command
	for i, arg := range command {
		if arg == "--endpoint-url" {
			return command[i+1]
		}
	}
	return ""
}
