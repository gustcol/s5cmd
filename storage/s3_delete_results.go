package storage

import (
	"fmt"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/s3"

	"github.com/peak/s5cmd/v2/storage/url"
)

type deleteID struct{ key, version string }

// deleteResults turns the answer to a batch delete into one result for every
// key that was asked for. The answer is matched by key and version: a key it
// says nothing about is an error, never a success, and so is a result for a
// key nobody asked for.
func deleteResults(bucket string, asked []*s3.ObjectIdentifier, answer *s3.DeleteObjectsOutput) []*Object {
	requested := make(map[deleteID]bool, len(asked))
	for _, id := range asked {
		requested[deleteID{aws.StringValue(id.Key), aws.StringValue(id.VersionId)}] = true
	}

	// match finds the request an entry of the answer belongs to.
	match := func(key, version string) (deleteID, bool) {
		id := deleteID{key, version}
		switch {
		case requested[id]:
			return id, true
		// no version was asked for, and the server names the one it used.
		case requested[deleteID{key, ""}]:
			return deleteID{key, ""}, true
		case version == "" && requested[deleteID{key, "null"}]:
			return deleteID{key, "null"}, true
		}
		return id, false
	}

	result := func(key, version string, err error) *Object {
		u, uerr := url.New(fmt.Sprintf("s3://%v/%v", bucket, key), url.WithRaw(true))
		if uerr != nil {
			return &Object{Err: fmt.Errorf("delete s3://%v/%v: %v", bucket, key, uerr)}
		}
		u.VersionID = version
		return &Object{URL: u, Err: err}
	}

	var unasked []*Object
	answered := make(map[deleteID]*Object, len(asked))

	for _, d := range answer.Deleted {
		key, version := aws.StringValue(d.Key), aws.StringValue(d.VersionId)
		id, ok := match(key, version)
		if !ok {
			unasked = append(unasked, result(key, version, fmt.Errorf(
				"the server reported the delete of s3://%v/%v, which was not asked for", bucket, key)))
			continue
		}
		if answered[id] == nil {
			answered[id] = result(key, version, nil)
		}
	}

	// an error for a key outweighs a success for it.
	for _, e := range answer.Errors {
		key, version := aws.StringValue(e.Key), aws.StringValue(e.VersionId)
		err := fmt.Errorf("%v", aws.StringValue(e.Message))
		id, ok := match(key, version)
		if !ok {
			unasked = append(unasked, result(key, version, err))
			continue
		}
		answered[id] = result(key, version, err)
	}

	results := make([]*Object, 0, len(asked)+len(unasked))
	for _, a := range asked {
		key, version := aws.StringValue(a.Key), aws.StringValue(a.VersionId)
		obj := answered[deleteID{key, version}]
		if obj == nil {
			obj = result(key, version, fmt.Errorf("delete s3://%v/%v: the server did not confirm the delete", bucket, key))
		}
		results = append(results, obj)
	}
	return append(results, unasked...)
}
