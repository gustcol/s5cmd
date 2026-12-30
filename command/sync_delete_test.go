package command

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/kballard/go-shellquote"
	"github.com/urfave/cli/v2"

	"github.com/peak/s5cmd/v2/log"
	"github.com/peak/s5cmd/v2/storage"
	"github.com/peak/s5cmd/v2/storage/url"
)

// Deleting local files does not stop on a canceled context, so a sync that
// is interrupted during the listing must not plan any deletion.
func TestSyncPlanRunDoesNotDeleteWhenCanceled(t *testing.T) {
	log.Init("error", false)

	for _, canceled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		if canceled {
			cancel()
		}
		defer cancel()

		c := cli.NewContext(cli.NewApp(), flag.NewFlagSet("sync", flag.ContinueOnError), nil)
		c.Command = NewSyncCommand()

		onlySource := make(chan *storage.Object)
		onlyDest := make(chan *url.URL, 1)
		common := make(chan *ObjectPair)
		u, err := url.New("dir/file")
		if err != nil {
			t.Fatal(err)
		}
		dst, err := url.New("dir/")
		if err != nil {
			t.Fatal(err)
		}
		onlyDest <- u
		close(onlySource)
		close(onlyDest)
		close(common)

		s := Sync{op: "sync", delete: true, listErrs: &syncErrors{}, source: &sourceState{}}
		s.source.objects.Add(1)

		r, w := io.Pipe()
		var rejected int64
		go s.planRun(ctx, c, cancel, onlySource, onlyDest, common, dst, NewStrategy(false, false), w, true, &rejected)
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(out) == 0; got != canceled {
			t.Errorf("canceled=%v: planned commands %q", canceled, out)
		}
	}
}

// Whatever the destination listing returns, nothing outside the destination is
// deleted, and nothing else either once such a name shows up.
func TestSyncPlanRunDoesNotDeleteOutsideDestination(t *testing.T) {
	log.Init("error", false)

	testcases := []struct {
		dst, inside, outside string
	}{
		{dst: "a[1]/", inside: "a[1]/file", outside: "a1/file"},
		{dst: "out/", inside: "out/file", outside: "out/../file"},
		{dst: "out/", inside: "out/file", outside: "outside"},
		{dst: "out/", inside: "out/file", outside: "out"},
		{dst: "s3://bucket/out/", inside: "s3://bucket/out/file", outside: "s3://bucket/outside"},
		{dst: "s3://bucket/out", inside: "s3://bucket/out/file", outside: "s3://bucket/out"},
		{dst: "s3://bucket", inside: "s3://bucket/file", outside: "s3://other/file"},
		{dst: "s3://bucket/a*/", inside: "s3://bucket/a*/file", outside: "s3://bucket/ab/file"},
	}

	for _, tc := range testcases {
		newURL := func(s string) *url.URL {
			u, err := url.New(s, url.WithRaw(true))
			if err != nil {
				t.Fatal(err)
			}
			return u
		}

		for _, outside := range []string{"", tc.outside} {
			c := cli.NewContext(cli.NewApp(), flag.NewFlagSet("sync", flag.ContinueOnError), nil)
			c.Command = NewSyncCommand()

			onlySource := make(chan *storage.Object)
			onlyDest := make(chan *url.URL, 2)
			common := make(chan *ObjectPair)
			onlyDest <- newURL(tc.inside)
			if outside != "" {
				onlyDest <- newURL(outside)
			}
			close(onlySource)
			close(onlyDest)
			close(common)

			s := Sync{op: "sync", delete: true, listErrs: &syncErrors{}, source: &sourceState{}}
			s.source.objects.Add(1)

			r, w := io.Pipe()
			var rejected int64
			ctx, cancel := context.WithCancel(context.Background())
			go s.planRun(ctx, c, cancel, onlySource, onlyDest, common, newURL(tc.dst), NewStrategy(false, false), w, true, &rejected)

			out, err := io.ReadAll(r)
			cancel()
			if err != nil {
				t.Fatal(err)
			}

			refused := outside != ""
			if got := len(out) == 0; got != refused {
				t.Errorf("dst %q, outside %q: planned %q", tc.dst, outside, out)
			}
			if got := s.listErrs.err() != nil; got != refused {
				t.Errorf("dst %q, outside %q: error %v", tc.dst, outside, s.listErrs.err())
			}
		}
	}
}

// Many deletions are split into several commands, and the guards still apply
// to all of them or none.
func TestSyncPlanRunSplitsDeletions(t *testing.T) {
	log.Init("error", false)

	for _, incomplete := range []bool{false, true} {
		c := cli.NewContext(cli.NewApp(), flag.NewFlagSet("sync", flag.ContinueOnError), nil)
		c.Command = NewSyncCommand()

		dst, err := url.New("out/")
		if err != nil {
			t.Fatal(err)
		}

		const total = 2500
		onlySource := make(chan *storage.Object)
		onlyDest := make(chan *url.URL, total)
		common := make(chan *ObjectPair)
		for i := 0; i < total; i++ {
			u, err := url.New(fmt.Sprintf("out/%d", i))
			if err != nil {
				t.Fatal(err)
			}
			onlyDest <- u
		}
		close(onlySource)
		close(onlyDest)
		close(common)

		s := Sync{op: "sync", delete: true, listErrs: &syncErrors{}, source: &sourceState{}}
		s.source.objects.Add(1)
		if incomplete {
			s.listErrs.add(errors.New("listing failed"))
		}

		r, w := io.Pipe()
		var rejected int64
		ctx, cancel := context.WithCancel(context.Background())
		go s.planRun(ctx, c, cancel, onlySource, onlyDest, common, dst, NewStrategy(false, false), w, true, &rejected)

		out, err := io.ReadAll(r)
		cancel()
		if err != nil {
			t.Fatal(err)
		}

		if incomplete {
			if len(out) != 0 {
				t.Errorf("planned deletions after a listing error: %.100q", out)
			}
			continue
		}

		seen := map[string]bool{}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		for _, line := range lines {
			fields, err := shellquote.Split(line)
			if err != nil {
				t.Fatal(err)
			}
			names := 0
			for _, field := range fields[1:] {
				if !strings.HasPrefix(field, "--") {
					seen[field] = true
					names++
				}
			}
			if names > 1000 {
				t.Errorf("one command deletes %d objects", names)
			}
		}
		if len(lines) != 3 || len(seen) != total {
			t.Errorf("got %d commands for %d names", len(lines), len(seen))
		}
	}
}

// The storage class must survive the external sort.
func TestSyncSortObjectKeepsStorageClass(t *testing.T) {
	u, err := url.New("s3://bucket/key")
	if err != nil {
		t.Fatal(err)
	}
	for _, class := range []storage.StorageClass{"", "STANDARD", "GLACIER"} {
		mod := time.Now()
		in := sortObject{storage.Object{URL: u, ModTime: &mod, Size: 7, StorageClass: class}}
		out := sortObjectFromBytes(in.ToBytes()).(sortObject)
		if out.StorageClass != class || out.Size != 7 || out.URL.String() != u.String() {
			t.Errorf("class %q: got class %q, size %d, url %v", class, out.StorageClass, out.Size, out.URL)
		}
	}
}
