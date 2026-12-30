package e2e

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/icmd"
)

func TestAppDebugAndErrorLogsHaveNoSecrets(t *testing.T) {
	t.Parallel()

	const (
		keyID     = "AKIAFAKEKEYFORDEBUG0"
		secret    = "fake/secret/for/debug/lines"
		token     = "fake-session-token-for-debug"
		signature = "fakepresignedsignature"
		presigned = "X-Amz-Credential=" + keyID + "%2Fdate&X-Amz-Security-Token=" + token + "&X-Amz-Signature=" + signature
	)

	testcases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{
			// the SDK puts a dump of a body it cannot read in the error.
			name: "unreadable error body that echoes the request",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprintf(w, "<html>%s %s", r.Header.Get("Authorization"), r.Header.Get("X-Amz-Security-Token"))
			},
		},
		{
			name: "error message that echoes the credentials",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprintf(w, "<Error><Code>InternalError</Code><Message>bad key %s secret %s token %s</Message></Error>", keyID, secret, token)
			},
		},
		{
			// the HTTP client puts the whole URL in the error.
			name: "redirect to a presigned URL that fails",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "http://127.0.0.1:1/object?"+presigned, http.StatusTemporaryRedirect)
			},
		},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(tc.handler)
			defer server.Close()

			for _, jsonFlag := range []string{"--json=false", "--json=true"} {
				_, s5cmd := setup(t)
				args := []string{"--endpoint-url", server.URL, jsonFlag, "--log", "debug", "--retry-count", "1"}
				env := []string{"AWS_REGION=us-east-1"}

				env = append(env, "AWS_ACCESS_KEY_ID="+keyID, "AWS_SECRET_ACCESS_KEY="+secret, "AWS_SESSION_TOKEN="+token)

				cmd := s5cmd(append(args, "ls", "s3://bucket/key")...)
				cmd.Env = append(cmd.Env, env...)
				result := runBounded(cmd)
				result.Assert(t, icmd.Expected{ExitCode: 1})

				output := result.Stdout() + result.Stderr()
				assert.Assert(t, strings.Contains(output, "ls"), output)
				for _, leak := range []string{keyID, secret, token, signature} {
					assert.Check(t, !strings.Contains(output, leak), "%s: %q in output:\n%s", jsonFlag, leak, output)
				}
				// a hex dump would hide the secrets from the check above.
				assert.Check(t, !strings.Contains(output, "00000000"), "body dump in output:\n%s", output)

				// the file of --summary-json holds the same errors.
				summary := filepath.Join(t.TempDir(), "summary.json")
				cp := s5cmd(append(args, "cp", "--summary-json", summary, "s3://bucket/key", t.TempDir()+"/")...)
				cp.Env = append(cp.Env, env...)
				runBounded(cp).Assert(t, icmd.Expected{ExitCode: 1})
				written, err := os.ReadFile(summary)
				assert.NilError(t, err)
				for _, leak := range []string{keyID, secret, token, signature} {
					assert.Check(t, !strings.Contains(string(written), leak), "%q in the summary:\n%s", leak, written)
				}
				assert.Check(t, !strings.Contains(string(written), "00000000"), "body dump in the summary:\n%s", written)
			}
		})
	}
}
