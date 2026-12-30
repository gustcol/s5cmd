package e2e

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/icmd"
)

// replacingProxy sits in front of the server during one download.
type replacingProxy struct {
	// beforeFirstGet runs before the first GET of an object is forwarded.
	beforeFirstGet func()
	// duringFirstGet runs once the first response is there, whose body is then
	// cut, so that the range is asked for again.
	duringFirstGet func()
	noETag         bool

	mu      sync.Mutex
	gets    int
	ifMatch []string
}

func (p *replacingProxy) start(t *testing.T, target string) string {
	t.Helper()

	u, err := url.Parse(target)
	assert.NilError(t, err)

	proxy := httputil.NewSingleHostReverseProxy(u)
	proxy.ModifyResponse = func(resp *http.Response) error {
		if p.noETag {
			resp.Header.Del("ETag")
		}
		r := resp.Request
		if r.Method != http.MethodGet || r.Header.Get("Range") == "" || resp.StatusCode >= 300 {
			return nil
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.gets++
		if p.gets == 1 && p.duringFirstGet != nil {
			p.duringFirstGet()
			resp.Body = &cutBody{ReadCloser: resp.Body, left: resp.ContentLength / 2}
		}
		return nil
	}

	server := newQuietServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("Range") != "" {
			p.mu.Lock()
			p.ifMatch = append(p.ifMatch, r.Header.Get("If-Match"))
			first := len(p.ifMatch) == 1
			p.mu.Unlock()
			if first && p.beforeFirstGet != nil {
				p.beforeFirstGet()
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	return server.URL
}

const changedMessage = "the object changed during the download"

// An object that is replaced while a part of it is tried again must not end up
// as a mix of both, and mv must not delete it.
func TestDownloadFailsWhenTheObjectChanges(t *testing.T) {
	t.Parallel()

	oldContent := strings.Repeat("a", 800<<10)
	replacements := map[string]string{
		"shorter": strings.Repeat("b", 100<<10),
		"larger":  strings.Repeat("b", 3<<20),
		"same":    strings.Repeat("b", 800<<10),
	}

	for _, command := range []string{"cp", "mv", "sync", "cat"} {
		for name, newContent := range replacements {
			command, name, newContent := command, name, newContent
			t.Run(command+" "+name, func(t *testing.T) {
				t.Parallel()

				bucket := s3BucketFromTestName(t)
				s3client, s5cmd := setup(t)
				createBucket(t, s3client, bucket)
				putFile(t, s3client, bucket, "dir/key", oldContent)

				p := &replacingProxy{duringFirstGet: func() {
					putFile(t, s3client, bucket, "dir/key", newContent)
				}}
				endpoint := p.start(t, endpointOf(s5cmd))

				workdir := t.TempDir()
				args := []string{"--endpoint-url", endpoint, command, "-p", "1", "s3://" + bucket + "/dir/key"}
				switch command {
				case "sync":
					args[len(args)-1] = "s3://" + bucket + "/dir/*"
					args = append(args, workdir+"/")
				case "cp", "mv":
					args = append(args, workdir+"/key")
				}
				result := icmd.RunCmd(s5cmd(args...))

				result.Assert(t, icmd.Expected{ExitCode: 1})
				assert.Assert(t, strings.Contains(result.Stderr(), changedMessage), "%q", result.Stderr())
				entries, err := os.ReadDir(workdir)
				assert.NilError(t, err)
				assert.Equal(t, len(entries), 0, "files were left behind")
				assert.Assert(t, ensureS3Object(s3client, bucket, "dir/key", newContent))
				if command == "cat" {
					assert.Assert(t, strings.HasPrefix(oldContent, result.Stdout()), "output of both objects")
				}
				assert.Assert(t, len(p.ifMatch) == 2 && p.ifMatch[1] != "", "If-Match of the requests: %q", p.ifMatch)
			})
		}
	}
}

// cat asks for the object with HEAD first, so it can pin the first request too.
func TestCatFailsWhenTheObjectChangesAfterHead(t *testing.T) {
	t.Parallel()

	bucket := s3BucketFromTestName(t)
	s3client, s5cmd := setup(t)
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "key", "old content")

	p := &replacingProxy{beforeFirstGet: func() {
		putFile(t, s3client, bucket, "key", "new and longer content")
	}}
	endpoint := p.start(t, endpointOf(s5cmd))

	result := icmd.RunCmd(s5cmd("--endpoint-url", endpoint, "cat", "s3://"+bucket+"/key"))

	result.Assert(t, icmd.Expected{ExitCode: 1})
	assert.Assert(t, strings.Contains(result.Stderr(), changedMessage), "%q", result.Stderr())
	assert.Equal(t, result.Stdout(), "")
}

// Without an ETag there is nothing to pin, and downloads work as before.
func TestDownloadWithoutETag(t *testing.T) {
	t.Parallel()

	bucket := s3BucketFromTestName(t)
	s3client, s5cmd := setup(t)
	createBucket(t, s3client, bucket)
	content := catContent(3 << 20)
	putFile(t, s3client, bucket, "key", content)

	for _, command := range []string{"cp", "cat"} {
		p := &replacingProxy{noETag: true, duringFirstGet: func() {}}
		endpoint := p.start(t, endpointOf(s5cmd))

		file := t.TempDir() + "/key"
		args := []string{"--endpoint-url", endpoint, command, "-p", "1", "s3://" + bucket + "/key"}
		if command == "cp" {
			args = append(args, file)
		}
		result := icmd.RunCmd(s5cmd(args...))

		result.Assert(t, icmd.Success)
		got := result.Stdout()
		if command == "cp" {
			data, err := os.ReadFile(file)
			assert.NilError(t, err)
			got = string(data)
		}
		assert.Assert(t, got == content, "%s: the content differs", command)
		for _, value := range p.ifMatch {
			assert.Equal(t, value, "")
		}
	}
}
