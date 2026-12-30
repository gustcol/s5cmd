package e2e

import (
	"bytes"
	"crypto/md5"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/igungor/gofakes3"
	"github.com/igungor/gofakes3/backend/s3bolt"
	"gotest.tools/v3/assert"
)

// An object that was already handed out must keep its bytes and hash while
// other objects are written.
func TestFakeServerBoltBackendReadsSurviveWrites(t *testing.T) {
	t.Parallel()

	testcases := []struct {
		name      string
		wrap      func(*s3bolt.Backend) gofakes3.Backend
		unchanged bool
	}{
		{
			// shows that the writes below do reach the pages of the reader,
			// so the other case proves something
			name: "plain s3bolt",
			wrap: func(b *s3bolt.Backend) gofakes3.Backend { return b },
		},
		{
			name:      "boltBackend",
			wrap:      func(b *s3bolt.Backend) gofakes3.Backend { return &boltBackend{Backend: b} },
			unchanged: true,
		},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// bolt uses the page size of the system. With the 16 KiB of
			// Apple silicon the writes go to other pages than the reader's.
			if !tc.unchanged && os.Getpagesize() != 4096 {
				t.Skip("the writes reach the pages of the reader only with pages of 4 KiB")
			}

			plain, err := s3bolt.NewFile(filepath.Join(t.TempDir(), "s3.boltdb"))
			assert.NilError(t, err)
			t.Cleanup(func() { assert.NilError(t, plain.Close()) })
			backend := tc.wrap(plain)

			put := func(key string, content []byte) {
				t.Helper()
				_, err := backend.PutObject("bucket", key, map[string]string{},
					bytes.NewReader(content), int64(len(content)), "")
				assert.NilError(t, err)
			}
			remove := func(key string) {
				t.Helper()
				_, err := backend.DeleteObject("bucket", key)
				assert.NilError(t, err)
			}

			assert.NilError(t, backend.CreateBucket("bucket"))
			// grow the file first: if it grew later, the plain backend
			// would unmap the memory and crash instead of failing
			put("big", make([]byte, 8<<20))
			remove("big")

			want := bytes.Repeat([]byte("a"), 2000)
			put("kept", want)

			obj, err := backend.GetObject("bucket", "kept", nil)
			assert.NilError(t, err)
			defer obj.Contents.Close()
			head, err := backend.HeadObject("bucket", "kept")
			assert.NilError(t, err)

			for i := 0; i < 200; i++ {
				key := fmt.Sprintf("other-%d", i%8)
				put(key, bytes.Repeat([]byte{byte('b' + i%20)}, 2000))
				if i%3 == 0 {
					remove(key)
				}
			}

			got, err := io.ReadAll(obj.Contents)
			assert.NilError(t, err)
			sum := md5.Sum(want)
			assert.Equal(t, bytes.Equal(got, want), tc.unchanged, "contents")
			assert.Equal(t, bytes.Equal(obj.Hash, sum[:]), tc.unchanged, "hash of get")
			assert.Equal(t, bytes.Equal(head.Hash, sum[:]), tc.unchanged, "hash of head")
		})
	}
}

// gofakes3 asks the backend for optional interfaces, the wrapper must answer
// like the backend it wraps.
func TestFakeServerBoltBackendInterfaces(t *testing.T) {
	t.Parallel()

	var plain gofakes3.Backend = &s3bolt.Backend{}
	var wrapped gofakes3.Backend = &boltBackend{}

	_, plainVersioned := plain.(gofakes3.VersionedBackend)
	_, wrappedVersioned := wrapped.(gofakes3.VersionedBackend)
	assert.Equal(t, wrappedVersioned, plainVersioned)
}
