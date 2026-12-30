package e2e

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/icmd"
)

// pagedS3 is a service with a clock of its own, which lists two keys a page.
type pagedS3 struct {
	sync.Mutex
	offset  time.Duration
	objects map[string]pagedObject // "bucket/key"
	// betweenPages runs once, before the second page of a listing of "src".
	betweenPages func()
	// failSecondPage fails every listing after its first page.
	failSecondPage bool
	writes         int
}

type pagedObject struct {
	body     string
	modified time.Time
}

func (s *pagedS3) now() time.Time { return time.Now().UTC().Add(s.offset) }

func (s *pagedS3) put(path, body string, age time.Duration) {
	s.Lock()
	defer s.Unlock()
	s.putLocked(path, body, age)
}

func (s *pagedS3) putLocked(path, body string, age time.Duration) {
	s.objects[path] = pagedObject{body: body, modified: s.now().Add(-age)}
}

// between sets what runs before the second page. It runs with the lock held.
func (s *pagedS3) between(f func()) {
	s.Lock()
	defer s.Unlock()
	s.betweenPages = f
}

func (s *pagedS3) keys(bucket string) []string {
	s.Lock()
	defer s.Unlock()
	var keys []string
	for path := range s.objects {
		if b, key, _ := strings.Cut(path, "/"); b == bucket {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

func (s *pagedS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Lock()
	defer s.Unlock()
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	path := bucket + "/" + key
	q := r.URL.Query()
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Date", s.now().Format(http.TimeFormat))

	switch {
	case r.Method == http.MethodHead && key == "":
		w.Header().Set("X-Amz-Bucket-Region", "us-east-1")
	case r.Method == http.MethodGet && key == "":
		after := q.Get("continuation-token") + q.Get("marker")
		if after != "" && s.failSecondPage {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>no</Message></Error>")
			return
		}
		if after != "" && bucket == "src" && s.betweenPages != nil {
			s.betweenPages()
			s.betweenPages = nil
		}
		var keys []string
		for p := range s.objects {
			b, k, _ := strings.Cut(p, "/")
			if b == bucket && strings.HasPrefix(k, q.Get("prefix")) && k > after {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		more := len(keys) > 2
		if more {
			keys = keys[:2]
		}
		out := fmt.Sprintf("<IsTruncated>%v</IsTruncated>", more)
		if more {
			out += fmt.Sprintf("<NextContinuationToken>%[1]s</NextContinuationToken><NextMarker>%[1]s</NextMarker>", keys[1])
		}
		for _, k := range keys {
			o := s.objects[bucket+"/"+k]
			out += fmt.Sprintf("<Contents><Key>%s</Key><LastModified>%s</LastModified><ETag>&quot;x&quot;</ETag><Size>%d</Size></Contents>",
				k, o.modified.Format("2006-01-02T15:04:05.000Z"), len(o.body))
		}
		_, _ = io.WriteString(w, "<ListBucketResult>"+out+"</ListBucketResult>")
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		o, ok := s.objects[path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Last-Modified", o.modified.Format(http.TimeFormat))
		w.Header().Set("ETag", `"x"`)
		w.Header().Set("Content-Length", fmt.Sprint(len(o.body)))
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(o.body)-1, len(o.body)))
			w.WriteHeader(http.StatusPartialContent)
		}
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, o.body)
		}
	case r.Method == http.MethodPut:
		// a copy that never ends is cut off, so the test can fail.
		if s.writes++; s.writes > 100 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if source := r.Header.Get("X-Amz-Copy-Source"); source != "" {
			source, _ = url.PathUnescape(strings.TrimPrefix(source, "/"))
			s.putLocked(path, s.objects[source].body, 0)
			_, _ = io.WriteString(w, `<CopyObjectResult><ETag>"x"</ETag></CopyObjectResult>`)
			return
		}
		s.putLocked(path, string(body), 0)
		w.Header().Set("ETag", `"x"`)
	case r.Method == http.MethodDelete:
		delete(s.objects, path)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost:
		out := ""
		for _, chunk := range strings.Split(string(body), "<Key>")[1:] {
			k, _, _ := strings.Cut(chunk, "</Key>")
			delete(s.objects, bucket+"/"+k)
			out += "<Deleted><Key>" + k + "</Key></Deleted>"
		}
		_, _ = io.WriteString(w, "<DeleteResult>"+out+"</DeleteResult>")
	}
}

var pagedKeys = []string{"a", "b", "c", "d", "e"}

// pagedSetup starts a service with the objects of src, all a day old, and
// returns how to run a command against it in dir.
func pagedSetup(t *testing.T, offset time.Duration) (*pagedS3, string, func(args ...string) *icmd.Result) {
	t.Helper()
	service := &pagedS3{offset: offset, objects: map[string]pagedObject{}}
	for _, k := range pagedKeys {
		service.put("src/"+k, "content of "+k, 24*time.Hour)
	}
	server := httptest.NewServer(service)
	t.Cleanup(server.Close)

	dir := t.TempDir()
	_, s5cmd := setup(t)
	return service, dir, func(args ...string) *icmd.Result {
		cmd := s5cmd(append([]string{"--endpoint-url", server.URL, "--retry-count", "0"}, args...)...)
		cmd.Env = append(cmd.Env, "AWS_REGION=us-east-1")
		cmd.Dir = dir
		return runBounded(cmd)
	}
}

func localNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	assert.NilError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func writeLocal(t *testing.T, dir string, names ...string) {
	t.Helper()
	assert.NilError(t, os.MkdirAll(dir, 0o700))
	for _, name := range names {
		assert.NilError(t, os.WriteFile(filepath.Join(dir, name), []byte("content of "+name), 0o600))
	}
}

// Every object is listed and acted on when the clock of the service is a
// minute away from the clock of this machine.
func TestListingWithAnotherClock(t *testing.T) {
	t.Parallel()

	for _, offset := range []time.Duration{time.Minute, -time.Minute} {
		offset := offset
		run := func(name string, test func(t *testing.T, s *pagedS3, dir string, s5cmd func(...string) *icmd.Result)) {
			t.Run(fmt.Sprintf("%s/%v", name, offset), func(t *testing.T) {
				t.Parallel()
				service, dir, s5cmd := pagedSetup(t, offset)
				// just written, by the clock of the service.
				service.put("src/e", "content of e", 0)
				test(t, service, dir, s5cmd)
			})
		}

		run("ls", func(t *testing.T, _ *pagedS3, _ string, s5cmd func(...string) *icmd.Result) {
			res := s5cmd("ls", "s3://src/*")
			res.Assert(t, icmd.Success)
			assert.Equal(t, strings.Count(res.Stdout(), "\n"), 5, res.Stdout())
		})
		run("du", func(t *testing.T, _ *pagedS3, _ string, s5cmd func(...string) *icmd.Result) {
			res := s5cmd("du", "s3://src/*")
			res.Assert(t, icmd.Success)
			assert.Assert(t, strings.Contains(res.Stdout(), "in 5 objects"), res.Stdout())
		})
		run("cp download", func(t *testing.T, _ *pagedS3, dir string, s5cmd func(...string) *icmd.Result) {
			s5cmd("cp", "s3://src/*", "out/").Assert(t, icmd.Success)
			assert.DeepEqual(t, localNames(t, filepath.Join(dir, "out")), pagedKeys)
		})
		run("cp between buckets", func(t *testing.T, s *pagedS3, _ string, s5cmd func(...string) *icmd.Result) {
			s5cmd("cp", "s3://src/*", "s3://dst/").Assert(t, icmd.Success)
			assert.DeepEqual(t, s.keys("dst"), pagedKeys)
		})
		run("mv", func(t *testing.T, s *pagedS3, _ string, s5cmd func(...string) *icmd.Result) {
			s5cmd("mv", "s3://src/*", "s3://dst/").Assert(t, icmd.Success)
			assert.DeepEqual(t, s.keys("dst"), pagedKeys)
			assert.Equal(t, len(s.keys("src")), 0)
		})
		run("rm", func(t *testing.T, s *pagedS3, _ string, s5cmd func(...string) *icmd.Result) {
			s5cmd("rm", "s3://src/*").Assert(t, icmd.Success)
			assert.Equal(t, len(s.keys("src")), 0)
		})
		run("sync delete s3 to local", func(t *testing.T, _ *pagedS3, dir string, s5cmd func(...string) *icmd.Result) {
			writeLocal(t, filepath.Join(dir, "out"), append([]string{"stale"}, pagedKeys...)...)
			s5cmd("sync", "--delete", "s3://src/*", "out/").Assert(t, icmd.Success)
			assert.DeepEqual(t, localNames(t, filepath.Join(dir, "out")), pagedKeys)
		})
		run("sync delete s3 to s3", func(t *testing.T, s *pagedS3, _ string, s5cmd func(...string) *icmd.Result) {
			s.put("dst/e", "content of e", time.Hour)
			s.put("dst/stale", "x", time.Hour)
			s5cmd("sync", "--delete", "s3://src/*", "s3://dst/").Assert(t, icmd.Success)
			assert.DeepEqual(t, s.keys("dst"), pagedKeys)
		})
		run("sync delete local to s3", func(t *testing.T, s *pagedS3, dir string, s5cmd func(...string) *icmd.Result) {
			writeLocal(t, filepath.Join(dir, "in"), pagedKeys...)
			s.put("dst/e", "old", 0)
			s.put("dst/stale", "x", 0)
			s5cmd("sync", "--delete", "in/", "s3://dst/").Assert(t, icmd.Success)
			assert.DeepEqual(t, s.keys("dst"), pagedKeys)
		})
	}
}

// An object of the second page that is overwritten while the listing runs is
// still there for every command.
func TestOverwriteDuringListing(t *testing.T) {
	t.Parallel()

	run := func(name string, test func(t *testing.T, s *pagedS3, dir string, s5cmd func(...string) *icmd.Result)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, dir, s5cmd := pagedSetup(t, 0)
			service.between(func() {
				// long after the listing began.
				service.objects["src/c"] = pagedObject{body: "new content of c", modified: service.now().Add(time.Minute)}
			})
			test(t, service, dir, s5cmd)
		})
	}

	run("sync delete s3 to local", func(t *testing.T, _ *pagedS3, dir string, s5cmd func(...string) *icmd.Result) {
		writeLocal(t, filepath.Join(dir, "out"), pagedKeys...)
		s5cmd("sync", "--delete", "s3://src/*", "out/").Assert(t, icmd.Success)
		assert.DeepEqual(t, localNames(t, filepath.Join(dir, "out")), pagedKeys)
	})
	run("sync delete s3 to s3", func(t *testing.T, s *pagedS3, _ string, s5cmd func(...string) *icmd.Result) {
		for _, k := range pagedKeys {
			s.put("dst/"+k, "content of "+k, time.Hour)
		}
		s5cmd("sync", "--delete", "s3://src/*", "s3://dst/").Assert(t, icmd.Success)
		assert.DeepEqual(t, s.keys("dst"), pagedKeys)
	})
	run("sync delete local to s3", func(t *testing.T, s *pagedS3, dir string, s5cmd func(...string) *icmd.Result) {
		// here the overwritten object is in the destination.
		for _, k := range append([]string{"stale"}, pagedKeys...) {
			s.put("src/"+k, "content of "+k, time.Hour)
		}
		writeLocal(t, filepath.Join(dir, "in"), pagedKeys...)
		s5cmd("sync", "--delete", "in/", "s3://src/").Assert(t, icmd.Success)
		assert.DeepEqual(t, s.keys("src"), pagedKeys)
	})
	run("run file", func(t *testing.T, s *pagedS3, dir string, s5cmd func(...string) *icmd.Result) {
		writeCommands(t, dir, "cp s3://src/* s3://dst/")
		s5cmd("run", "commands").Assert(t, icmd.Success)
		assert.DeepEqual(t, s.keys("dst"), pagedKeys)
	})
	run("cp into itself", func(t *testing.T, s *pagedS3, _ string, s5cmd func(...string) *icmd.Result) {
		s5cmd("cp", "s3://src/*", "s3://src/zz/").Assert(t, icmd.Success)
		assert.DeepEqual(t, s.keys("src"), append(append([]string{}, pagedKeys...), "zz/a", "zz/b", "zz/c", "zz/d", "zz/e"))
	})
	run("cp", func(t *testing.T, s *pagedS3, _ string, s5cmd func(...string) *icmd.Result) {
		s5cmd("cp", "s3://src/*", "s3://dst/").Assert(t, icmd.Success)
		assert.DeepEqual(t, s.keys("dst"), pagedKeys)
	})
	run("cp to another prefix of the bucket", func(t *testing.T, s *pagedS3, _ string, s5cmd func(...string) *icmd.Result) {
		s.put("src/in/c", "x", time.Hour)
		s.put("src/in/d", "x", time.Hour)
		s.put("src/in/e", "x", time.Hour)
		s.between(func() {
			s.objects["src/in/e"] = pagedObject{body: "y", modified: s.now().Add(time.Minute)}
		})
		s5cmd("cp", "s3://src/in/*", "s3://src/out/").Assert(t, icmd.Success)
		assert.Assert(t, strings.Contains(fmt.Sprint(s.keys("src")), "out/c out/d out/e"), s.keys("src"))
	})
	run("mv", func(t *testing.T, s *pagedS3, _ string, s5cmd func(...string) *icmd.Result) {
		s5cmd("mv", "s3://src/*", "s3://dst/").Assert(t, icmd.Success)
		assert.DeepEqual(t, s.keys("dst"), pagedKeys)
		assert.Equal(t, len(s.keys("src")), 0)
	})
}

func writeCommands(t *testing.T, dir string, lines ...string) {
	t.Helper()
	assert.NilError(t, os.WriteFile(filepath.Join(dir, "commands"), []byte(strings.Join(lines, "\n")+"\n"), 0o600))
}

// A copy into its own source copies what was there when it began, each object
// once, whatever the clock of the service says.
func TestCopyIntoOwnSourceIsExact(t *testing.T) {
	t.Parallel()

	keys := []string{"a", "b", "c", "d", "e", "f"}
	var copies []string
	for _, k := range keys {
		copies = append(copies, "zz/"+k)
	}
	for _, offset := range []time.Duration{0, time.Hour, -time.Hour} {
		for _, op := range []string{"cp", "mv"} {
			offset, op := offset, op
			t.Run(fmt.Sprintf("%s/%v", op, offset), func(t *testing.T) {
				t.Parallel()
				service, _, s5cmd := pagedSetup(t, offset)
				service.put("src/f", "content of f", 0)

				s5cmd("--numworkers", "1", op, "s3://src/*", "s3://src/zz/").Assert(t, icmd.Success)

				want := copies
				if op == "cp" {
					want = append(append([]string{}, keys...), copies...)
				}
				assert.DeepEqual(t, service.keys("src"), want)
			})
		}
	}
}

// Two lines of a run file that copy into each other's source both end.
func TestRunFileLinesThatFeedEachOtherEnd(t *testing.T) {
	t.Parallel()

	service, dir, s5cmd := pagedSetup(t, 0)
	for _, k := range pagedKeys {
		service.put("src/x/"+k, "x", time.Hour)
		service.put("src/y/"+k, "y", time.Hour)
	}
	writeCommands(t, dir, "cp s3://src/x/* s3://src/y/x/", "cp s3://src/y/* s3://src/x/y/")

	s5cmd("run", "commands").Assert(t, icmd.Success)

	for _, k := range service.keys("src") {
		assert.Assert(t, strings.Count(k, "/") <= 4, "a copy of a copy of a copy: %v", k)
	}
}

// When the listing of a copy into its own source fails, nothing is written.
func TestCopyIntoOwnSourceWithFailedListingStartsNothing(t *testing.T) {
	t.Parallel()

	for _, op := range []string{"cp", "mv"} {
		op := op
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			service, _, s5cmd := pagedSetup(t, 0)
			service.Lock()
			service.failSecondPage = true
			service.Unlock()

			res := s5cmd(op, "s3://src/*", "s3://src/zz/")

			res.Assert(t, icmd.Expected{ExitCode: 1})
			assert.Assert(t, strings.Contains(res.Stderr(), "AccessDenied"), res.Stderr())
			assert.DeepEqual(t, service.keys("src"), pagedKeys)
		})
	}
}
