package e2e

import (
	"bytes"
	"io"
	"sync"

	"github.com/igungor/gofakes3"
	"github.com/igungor/gofakes3/backend/s3bolt"
)

// boltBackend makes the bolt backend of gofakes3 safe to use while objects are
// being written. s3bolt returns slices of the database's memory map, which are
// only valid inside the read transaction. A later write can reuse or unmap
// those pages, so a download could get the bytes of another object. Here reads
// copy what they return while writes are held off.
type boltBackend struct {
	*s3bolt.Backend
	mu sync.RWMutex
}

var _ gofakes3.Backend = (*boltBackend)(nil)

func (b *boltBackend) GetObject(bucketName, objectName string, rangeRequest *gofakes3.ObjectRangeRequest) (*gofakes3.Object, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	obj, err := b.Backend.GetObject(bucketName, objectName, rangeRequest)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(obj.Contents)
	if err != nil {
		return nil, err
	}
	if err := obj.Contents.Close(); err != nil {
		return nil, err
	}
	obj.Contents = io.NopCloser(bytes.NewReader(data))
	obj.Hash = bytes.Clone(obj.Hash)
	return obj, nil
}

func (b *boltBackend) HeadObject(bucketName, objectName string) (*gofakes3.Object, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	obj, err := b.Backend.HeadObject(bucketName, objectName)
	if err != nil {
		return nil, err
	}
	// there are no contents, but the hash points into the database too
	obj.Hash = bytes.Clone(obj.Hash)
	return obj, nil
}

func (b *boltBackend) PutObject(
	bucketName, objectName string,
	meta map[string]string,
	input io.Reader, size int64,
	storageClass gofakes3.StorageClass,
) (gofakes3.PutObjectResult, error) {
	// read before locking, so a slow upload does not block other requests
	data, err := gofakes3.ReadAll(input, size)
	if err != nil {
		return gofakes3.PutObjectResult{}, err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Backend.PutObject(bucketName, objectName, meta, bytes.NewReader(data), size, storageClass)
}

func (b *boltBackend) DeleteObject(bucketName, objectName string) (gofakes3.ObjectDeleteResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Backend.DeleteObject(bucketName, objectName)
}

func (b *boltBackend) DeleteMulti(bucketName string, objects ...string) (gofakes3.MultiDeleteResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Backend.DeleteMulti(bucketName, objects...)
}

func (b *boltBackend) CreateBucket(name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Backend.CreateBucket(name)
}

func (b *boltBackend) DeleteBucket(name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Backend.DeleteBucket(name)
}
