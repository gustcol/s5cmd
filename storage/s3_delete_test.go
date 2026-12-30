package storage

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peak/s5cmd/v2/storage/url"
)

// Delete must return whatever the server puts in its answer.
func TestS3DeleteOddResponses(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_REGION", "us-east-1")

	testcases := map[string]struct {
		body    string
		wantErr bool
	}{
		"no entry":          {body: "<DeleteResult></DeleteResult>", wantErr: true},
		"two entries":       {body: "<DeleteResult><Deleted><Key>k</Key></Deleted><Deleted><Key>k</Key></Deleted></DeleteResult>"},
		"another key":       {body: "<DeleteResult><Deleted><Key>k</Key></Deleted><Deleted><Key>z</Key></Deleted></DeleteResult>", wantErr: true},
		"only another key":  {body: "<DeleteResult><Deleted><Key>z</Key></Deleted></DeleteResult>", wantErr: true},
		"success and error": {body: "<DeleteResult><Deleted><Key>k</Key></Deleted><Error><Key>k</Key><Message>no</Message></Error></DeleteResult>", wantErr: true},
	}

	for name, tc := range testcases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			u, err := url.New("s3://bucket/k")
			if err != nil {
				t.Fatal(err)
			}
			client, err := newS3Storage(context.Background(), Options{Endpoint: server.URL})
			if err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() { done <- client.Delete(context.Background(), u) }()

			select {
			case err := <-done:
				if (err != nil) != tc.wantErr {
					t.Errorf("got error %v, want an error: %v", err, tc.wantErr)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("Delete did not return")
			}
		})
	}
}

// Every key of a batch gets one result, matched by key and version.
func TestS3MultiDeleteMatchesResults(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_REGION", "us-east-1")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<DeleteResult>" +
			"<Deleted><Key>ok</Key></Deleted>" +
			"<Deleted><Key>marker</Key><DeleteMarker>true</DeleteMarker><VersionId>m1</VersionId></Deleted>" +
			"<Deleted><Key>ver</Key><VersionId>v1</VersionId></Deleted>" +
			"<Deleted><Key>wrongver</Key><VersionId>v9</VersionId></Deleted>" +
			"<Error><Key>denied</Key><Message>no</Message></Error>" +
			"<Deleted><Key>stranger</Key></Deleted>" +
			"</DeleteResult>"))
	}))
	defer server.Close()

	client, err := newS3Storage(context.Background(), Options{Endpoint: server.URL})
	if err != nil {
		t.Fatal(err)
	}

	urlch := make(chan *url.URL)
	go func() {
		defer close(urlch)
		for _, k := range [][2]string{{"ok"}, {"marker"}, {"ver", "v1"}, {"wrongver", "v1"}, {"denied"}, {"silent"}} {
			urlch <- &url.URL{Bucket: "bucket", Path: k[0], VersionID: k[1]}
		}
	}()

	failed := map[string]bool{}
	for obj := range client.MultiDelete(context.Background(), urlch) {
		key := obj.URL.Path
		if obj.URL.VersionID == "v9" {
			key += "@v9"
		}
		if _, ok := failed[key]; ok {
			t.Errorf("two results for %q", key)
		}
		failed[key] = obj.Err != nil
	}

	want := map[string]bool{
		"ok": false, "marker": false, "ver": false,
		"wrongver": true, "wrongver@v9": true, "denied": true, "silent": true, "stranger": true,
	}
	if len(failed) != len(want) {
		t.Errorf("got %v, want %v", failed, want)
	}
	for key, wantErr := range want {
		if got, ok := failed[key]; !ok || got != wantErr {
			t.Errorf("%q: reported %v, failed %v, want failed %v", key, ok, got, wantErr)
		}
	}
}

func xmlText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// A batch delete carries keys as XML, which cannot hold every byte a key can.
// Such a key sent in a batch would name another object.
func TestS3DeleteKeysXMLCannotCarry(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_REGION", "us-east-1")

	var (
		mu     sync.Mutex
		single []string
		batch  []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		if r.Method == http.MethodDelete {
			single = append(single, strings.TrimPrefix(r.URL.Path, "/bucket/"))
			w.WriteHeader(http.StatusNoContent)
			return
		}

		var body struct {
			Object []struct{ Key string }
		}
		if err := xml.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, "<DeleteResult>")
		for _, o := range body.Object {
			batch = append(batch, o.Key)
			_, _ = io.WriteString(w, "<Deleted><Key>"+xmlText(o.Key)+"</Key></Deleted>")
		}
		_, _ = io.WriteString(w, "</DeleteResult>")
	}))
	defer server.Close()

	client, err := newS3Storage(context.Background(), Options{Endpoint: server.URL})
	if err != nil {
		t.Fatal(err)
	}

	odd := []string{"ctrl\x01", "nul\x00", "us\x1f", "nonchar\uffff", "cr\r"}
	plain := []string{"ctrl\ufffd", "a+b", "nl\n", "tab\t"}

	urlch := make(chan *url.URL)
	go func() {
		defer close(urlch)
		for _, key := range append(append([]string(nil), odd...), plain...) {
			urlch <- &url.URL{Bucket: "bucket", Path: key}
		}
	}()

	deleted := 0
	for obj := range client.MultiDelete(context.Background(), urlch) {
		if obj.Err != nil {
			t.Error(obj.Err)
		}
		deleted++
	}

	if deleted != len(odd)+len(plain) {
		t.Errorf("reported %d deletes", deleted)
	}
	if strings.Join(single, ",") != strings.Join(odd, ",") {
		t.Errorf("single deletes %q, want %q", single, odd)
	}
	if strings.Join(batch, ",") != strings.Join(plain, ",") {
		t.Errorf("batch delete %q, want %q", batch, plain)
	}
}
