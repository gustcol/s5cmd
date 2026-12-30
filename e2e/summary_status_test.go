package e2e

import (
	"bytes"
	encjson "encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	neturl "net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gotest.tools/v3/assert"

	"github.com/peak/s5cmd/v2/storage"
)

type summaryStatus struct {
	Success  bool     `json:"success"`
	Canceled bool     `json:"canceled"`
	Errors   []string `json:"errors"`
	Failed   struct {
		Count int `json:"count"`
	} `json:"failed"`
}

func readSummaryStatus(t *testing.T, path string) summaryStatus {
	t.Helper()
	data, err := os.ReadFile(path)
	assert.NilError(t, err)
	var s summaryStatus
	assert.NilError(t, encjson.Unmarshal(data, &s))
	return s
}

// A command that is interrupted before its requests are answered has not
// succeeded.
func TestSummaryOfInterruptedCommand(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("cannot send an interrupt")
	}

	isDelete := func(r *http.Request) bool {
		_, ok := r.URL.Query()["delete"]
		return r.Method == http.MethodPost && ok
	}
	isCopy := func(r *http.Request) bool {
		return r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != ""
	}

	testcases := []struct {
		name  string
		block func(*http.Request) bool
		// answered says that the blocked request is served after the
		// interrupt. A server side copy is not abandoned half way.
		answered bool
		args     []string
	}{
		{"rm", isDelete, false, []string{"rm", "--summary-json", "s.json", "s3://src/*"}},
		{"cp", isCopy, true, []string{"--numworkers", "1", "cp", "--summary-json", "s.json", "s3://src/*", "s3://dst/"}},
		{"mv", isCopy, true, []string{"--numworkers", "1", "mv", "--summary-json", "s.json", "s3://src/*", "s3://dst/"}},
		{"sync delete", isDelete, false, []string{"sync", "--delete", "--summary-json", "s.json", "s3://src/*", "s3://dst/"}},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			testdir, workdirPath := workdir(t)
			endpoint := server(t, testdir, &setupOpts{s3backend: "bolt"})
			target, err := neturl.Parse(endpoint)
			assert.NilError(t, err)

			var once sync.Once
			blocked := make(chan struct{})
			release := make(chan struct{})
			proxy := httputil.NewSingleHostReverseProxy(target)
			slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.block(r) {
					once.Do(func() { close(blocked) })
					<-release
					if !tc.answered {
						return
					}
				}
				proxy.ServeHTTP(w, r)
			}))
			defer slow.Close()
			var released sync.Once
			answer := func() { released.Do(func() { close(release) }) }
			defer answer()

			client := s3client(t, storage.Options{Endpoint: endpoint, NoVerifySSL: true}, nil)
			createBucket(t, client, "src")
			createBucket(t, client, "dst")
			for _, key := range []string{"a", "b", "c", "d"} {
				putFile(t, client, "src", key, "x")
			}
			putFile(t, client, "dst", "stale", "x")

			prepared := s5cmd(workdirPath, slow.URL)(tc.args...)
			cmd := exec.Command(prepared.Command[0], prepared.Command[1:]...)
			cmd.Env, cmd.Dir = prepared.Env, workdirPath
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			assert.NilError(t, cmd.Start())

			select {
			case <-blocked:
			case <-time.After(time.Minute):
				_ = cmd.Process.Kill()
				t.Fatalf("the request to block never came: %s", stderr.String())
			}
			assert.NilError(t, cmd.Process.Signal(os.Interrupt))
			if tc.answered {
				time.Sleep(time.Second)
				answer()
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err = <-done:
			case <-time.After(time.Minute):
				_ = cmd.Process.Signal(syscall.SIGQUIT)
				<-done
				t.Fatalf("did not stop after an interrupt: %s", stderr.String())
			}

			assert.Assert(t, err != nil, "exit 0 after an interrupt: %s", stderr.String())
			assert.Assert(t, !strings.Contains(stderr.String(), "DATA RACE"), stderr.String())
			status := readSummaryStatus(t, workdirPath+"/s.json")
			assert.Equal(t, status.Success, false)
			assert.Equal(t, status.Canceled, true)
		})
	}
}
