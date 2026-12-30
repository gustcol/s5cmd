package e2e

import (
	"net/http"
	"testing"

	"gotest.tools/v3/assert"
)

// Closing any httptest.Server closes the idle connections of the default
// transport. A test client that shares that transport can lose the answer to a
// request this way, and the retry of CreateBucket fails with
// BucketAlreadyExists.
func TestS3ClientDoesNotShareTheDefaultTransport(t *testing.T) {
	t.Parallel()

	client, _ := setup(t)

	used := client.Config.HTTPClient
	assert.Assert(t, used.Transport != nil && used.Transport != http.DefaultTransport)
}
