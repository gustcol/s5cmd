package command

import (
	"context"
	"strings"
	"time"

	"github.com/urfave/cli/v2"

	"github.com/peak/s5cmd/v2/storage"
	"github.com/peak/s5cmd/v2/storage/url"
)

// mayListOwnOutput reports whether the listing of the source could show objects
// that this copy writes. Such a copy reads the whole listing before it starts,
// so it works on a fixed set of objects and ends.
//
// The lines of a run file can write into what other lines list, in any bucket,
// so there every copy between buckets does this.
func (c Copy) mayListOwnOutput() bool {
	if !c.src.IsWildcard() || !c.src.IsRemote() || !c.dst.IsRemote() || c.storageOpts.DryRun {
		return false
	}
	if c.inRunFile {
		return true
	}
	// an access point or an alias may be another name of the same bucket, and
	// an ARN does not say which part of it is the key. Assume the worst.
	otherName := func(bucket string) bool {
		return strings.HasPrefix(bucket, "arn:") || strings.HasSuffix(bucket, "-s3alias") ||
			strings.HasSuffix(bucket, "--ol-s3") || strings.HasSuffix(bucket, "--xa-s3") ||
			strings.HasSuffix(bucket, ".mrap")
	}
	if otherName(c.src.Bucket) || otherName(c.dst.Bucket) {
		return true
	}
	return c.src.Bucket == c.dst.Bucket &&
		(strings.HasPrefix(c.dst.Path, c.src.Prefix) || strings.HasPrefix(c.src.Prefix, c.dst.Path))
}

// inRunFile reports whether the command is a line of a run command.
func inRunFile(c *cli.Context) bool {
	for _, parent := range c.Lineage()[1:] {
		if parent != nil && parent.Command != nil && parent.Command.Name == "run" {
			return true
		}
	}
	return false
}

// listedObject holds what a copy needs of one object, in far less memory than a
// storage.Object with its URL.
type listedObject struct {
	key, etag string
	size      int64
	modified  int64
	class     storage.StorageClass
}

// readListing reads the whole listing and returns it as a new channel. If any
// part of the listing failed, it returns that error and nothing else, so that
// no copy is started. pattern is the source as it was before the listing began.
func readListing(ctx context.Context, objects <-chan *storage.Object, pattern *url.URL) (<-chan *storage.Object, error) {
	var (
		listed  []listedObject
		listErr error
	)
	// the channel is read to its end even after an error, so that the listing
	// is not left blocked.
	for object := range objects {
		switch {
		case object.Err != nil:
			if listErr == nil {
				listErr = object.Err
			}
		case listErr != nil || object.Type.IsDir():
		default:
			o := listedObject{key: object.URL.Path, etag: object.Etag, size: object.Size, class: object.StorageClass}
			if object.ModTime != nil {
				o.modified = object.ModTime.UnixNano()
			}
			listed = append(listed, o)
		}
	}
	if listErr == nil {
		listErr = ctx.Err()
	}
	if listErr != nil {
		return nil, listErr
	}

	match := pattern.Clone()
	replay := make(chan *storage.Object)
	go func() {
		defer close(replay)
		for i, o := range listed {
			listed[i] = listedObject{}
			// sets the name relative to the source, as the listing did.
			match.Match(o.key)
			u := match.Clone()
			u.Path = o.key
			modified := time.Unix(0, o.modified).UTC()
			object := &storage.Object{
				URL:          u,
				Etag:         o.etag,
				ModTime:      &modified,
				Size:         o.size,
				StorageClass: o.class,
			}
			select {
			case replay <- object:
			case <-ctx.Done():
				return
			}
		}
	}()
	return replay, nil
}
