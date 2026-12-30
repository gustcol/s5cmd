package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go/private/protocol/eventstream"
	"gotest.tools/v3/assert"

	"github.com/peak/s5cmd/v2/storage/url"
)

// selectEvents builds the body of a select response.
func selectEvents(t *testing.T, records string, end bool) []byte {
	t.Helper()

	var body bytes.Buffer
	encoder := eventstream.NewEncoder(&body)
	event := func(name, payload string) {
		msg := eventstream.Message{Payload: []byte(payload)}
		msg.Headers.Set(":message-type", eventstream.StringValue("event"))
		msg.Headers.Set(":event-type", eventstream.StringValue(name))
		assert.NilError(t, encoder.Encode(msg))
	}

	if records != "" {
		event("Records", records)
	}
	event("Stats", "<Stats><BytesScanned>1</BytesScanned></Stats>")
	if end {
		event("End", "")
	}
	return body.Bytes()
}

// A select response is only complete if it closes with the End event.
func TestSelectNeedsEndEvent(t *testing.T) {
	const incomplete = "the server did not send the End event"

	testcases := []struct {
		name    string
		format  string
		records string
		end     bool
		want    int
		wantErr string
	}{
		{"csv", "csv", "a,b\nc,d\n", true, 2, ""},
		{"json", "json", "{\"a\":1}\n{\"a\":2}\n", true, 2, ""},
		{"empty result", "csv", "", true, 0, ""},
		{"csv cut", "csv", "a,b\nc,d\n", false, 2, incomplete},
		{"json cut", "json", "{\"a\":1}\n", false, 1, incomplete},
		{"json cut inside a record", "json", "{\"a\":1}\n{\"a\"", false, 1, incomplete},
		{"nothing at all", "csv", "", false, 0, incomplete},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write(selectEvents(t, tc.records, tc.end))
			}))
			defer server.Close()

			s3, err := newS3Storage(context.Background(), Options{
				Endpoint:      server.URL,
				NoSignRequest: true,
			})
			assert.NilError(t, err)

			u, err := url.New("s3://bucket/key")
			assert.NilError(t, err)

			results := make(chan json.RawMessage, 16)
			err = s3.Select(context.Background(), u, &SelectQuery{
				ExpressionType:        "SQL",
				Expression:            "SELECT * FROM s3object s",
				InputFormat:           tc.format,
				OutputFormat:          tc.format,
				InputContentStructure: map[string]string{"csv": ",", "json": "lines"}[tc.format],
			}, results)

			assert.Equal(t, len(results), tc.want)
			if tc.wantErr == "" {
				assert.NilError(t, err)
				return
			}
			assert.Assert(t, err != nil && strings.Contains(err.Error(), tc.wantErr), "error: %v", err)
		})
	}
}
