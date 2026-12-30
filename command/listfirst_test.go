package command

import (
	"testing"

	"github.com/peak/s5cmd/v2/storage"
	"github.com/peak/s5cmd/v2/storage/url"
)

func TestMayListOwnOutput(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		src, dst string
		want     bool
	}{
		{"s3://b/*", "s3://b/copy/", true},
		{"s3://b/dir/*", "s3://b/", true},
		{"s3://b/dir/*", "s3://b/di", true},
		{"s3://b/a/*.gz", "s3://b/a/old/", true},
		{"s3://b/a*/x", "s3://b/abc/", true},
		{"s3://b/dir/*", "s3://b/other/", false},
		{"s3://b/*", "s3://other/", false},
		{"s3://name-s3alias/dir/*", "s3://b/other/", true},
		{"s3://b/dir/*", "s3://arn:aws:s3:us-east-1:123456789012:accesspoint/name/other/", true},
		{"s3://b/dir/*", "s3://x.mrap/other/", true},
		{"s3://b/dir/key", "s3://b/dir/key2", false},
		{"s3://b/*", "dir/", false},
		{"dir/*", "s3://b/", false},
	} {
		src, err := url.New(tc.src)
		if err != nil {
			t.Fatal(err)
		}
		dst, err := url.New(tc.dst)
		if err != nil {
			t.Fatal(err)
		}
		c := Copy{src: src, dst: dst, storageOpts: storage.Options{}}
		if got := c.mayListOwnOutput(); got != tc.want {
			t.Errorf("mayListOwnOutput(%q, %q) = %v, want %v", tc.src, tc.dst, got, tc.want)
		}
	}
}
