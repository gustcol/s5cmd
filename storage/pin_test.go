package storage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/peak/s5cmd/v2/storage/url"
)

// A server that honors If-Match answers 412 for a replaced object.
func TestGetPinsETag(t *testing.T) {
	testcases := []struct {
		name    string
		etags   []string // of the object at each request
		ifMatch []string
		wantErr bool
	}{
		{"unchanged", []string{`"one"`, `"one"`}, []string{"", `"one"`}, false},
		{"replaced", []string{`"one"`, `"two"`}, []string{"", `"one"`}, true},
		{"no etag", []string{"", ""}, []string{"", ""}, false},
		{"weak etag", []string{`W/"one"`, `W/"one"`}, []string{"", ""}, false},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			const content = "0123456789"

			var mu sync.Mutex
			var ifMatch []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				etag := tc.etags[len(ifMatch)]
				match := r.Header.Get("If-Match")
				ifMatch = append(ifMatch, match)
				if match != "" && match != etag {
					w.WriteHeader(http.StatusPreconditionFailed)
					return
				}
				if etag != "" {
					w.Header().Set("ETag", etag)
				}
				w.Header().Set("Content-Range", "bytes 0-9/10")
				w.Header().Set("Content-Length", "10")
				w.WriteHeader(http.StatusPartialContent)
				if len(ifMatch) == 1 {
					_, _ = w.Write([]byte(content[:4]))
					w.(http.Flusher).Flush()
					panic(http.ErrAbortHandler)
				}
				_, _ = w.Write([]byte(content))
			}))
			defer server.Close()

			s3, err := newS3Storage(context.Background(), Options{Endpoint: server.URL, NoSignRequest: true, MaxRetries: 3})
			assert.NilError(t, err)
			u, err := url.New("s3://bucket/key")
			assert.NilError(t, err)
			file, err := os.CreateTemp(t.TempDir(), "")
			assert.NilError(t, err)
			defer file.Close()

			_, err = s3.Get(context.Background(), u, file, 1, 1<<20)

			assert.DeepEqual(t, ifMatch, tc.ifMatch)
			if tc.wantErr {
				assert.Assert(t, err != nil && strings.Contains(err.Error(), "the object changed during the download"), "error: %v", err)
				return
			}
			assert.NilError(t, err)
		})
	}
}
