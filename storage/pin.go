package storage

import (
	"net/http"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/aws/request"
)

const errCodePreconditionFailed = "PreconditionFailed"

// objectPin keeps every request of one download on the same content of an
// object. The downloader asks for an object in ranges, and asks again for one
// whose body broke off. The object can be replaced in between, and the SDK
// sends no If-Match when it repeats the first range.
type objectPin struct {
	mu   sync.Mutex
	etag string // without quotes, empty while it is not known
}

// newObjectPin takes the ETag the object is known to have, or "" to take it
// from the first response.
func newObjectPin(etag string) *objectPin {
	return &objectPin{etag: strongETag(etag)}
}

// strongETag returns the ETag without quotes. A weak one never satisfies
// If-Match, so it is no ETag here.
func strongETag(etag string) string {
	if strings.HasPrefix(etag, "W/") {
		return ""
	}
	return strings.Trim(etag, `"`)
}

// pinned returns the pinned ETag, after pinning etag if there was none.
func (p *objectPin) pinned(etag string) string {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.etag == "" {
		p.etag = etag
	}
	return p.etag
}

// option adds the pin to a request.
func (p *objectPin) option(r *request.Request) {
	r.Handlers.Build.PushBack(func(r *request.Request) {
		if etag := p.pinned(""); etag != "" {
			r.HTTPRequest.Header.Set("If-Match", `"`+etag+`"`)
		}
	})
	r.Handlers.Unmarshal.PushBack(func(r *request.Request) {
		if r.Error != nil {
			return
		}
		etag := strongETag(r.HTTPResponse.Header.Get("ETag"))
		// not every server honors If-Match
		if etag != "" && p.pinned(etag) != etag {
			r.HTTPResponse.Body.Close()
			r.Error = awserr.NewRequestFailure(
				awserr.New(errCodePreconditionFailed, "the response has another ETag", nil),
				http.StatusPreconditionFailed, r.RequestID)
		}
	})
}
