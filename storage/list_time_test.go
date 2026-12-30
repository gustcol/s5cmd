package storage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peak/s5cmd/v2/storage/url"
)

// The clock of the service is an hour ahead of this machine. Every object is
// listed, on every page and by every kind of listing.
func TestListDoesNotFilterByTime(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKTEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secretsecret")
	t.Setenv("AWS_PROFILE", "")

	stamp := time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05.000Z")
	entry := func(tag, key string) string {
		return "<" + tag + "><Key>" + key + "</Key><VersionId>v</VersionId><LastModified>" + stamp + "</LastModified><Size>1</Size></" + tag + ">"
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		root, tag := "ListBucketResult", "Contents"
		if q.Has("versions") {
			root, tag = "ListVersionsResult", "Version"
		}
		body := entry(tag, "a") + entry(tag, "b") +
			"<IsTruncated>true</IsTruncated><NextContinuationToken>n</NextContinuationToken><NextMarker>b</NextMarker><NextKeyMarker>b</NextKeyMarker>"
		if q.Get("continuation-token") != "" || q.Get("marker") != "" || q.Get("key-marker") != "" {
			body = entry(tag, "c") + entry(tag, "d") + "<IsTruncated>false</IsTruncated>"
		}
		_, _ = io.WriteString(w, "<"+root+">"+body+"</"+root+">")
	}))
	defer server.Close()

	for name, tc := range map[string]struct{ v1, allVersions bool }{"v2": {}, "v1": {v1: true}, "versions": {allVersions: true}} {
		t.Run(name, func(t *testing.T) {
			u, err := url.New("s3://bucket/*", url.WithAllVersions(tc.allVersions))
			if err != nil {
				t.Fatal(err)
			}
			opts := Options{Endpoint: server.URL, UseListObjectsV1: tc.v1}
			opts.SetRegion("us-east-1")
			client, err := newS3Storage(context.Background(), opts)
			if err != nil {
				t.Fatal(err)
			}
			var keys string
			for object := range client.List(context.Background(), u, false) {
				if object.Err != nil {
					t.Fatal(object.Err)
				}
				keys += object.URL.Path
			}
			if keys != "abcd" {
				t.Errorf("listed %q, want %q", keys, "abcd")
			}
		})
	}
}
