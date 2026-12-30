package e2e

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
)

// With the default credentials of MinIO the secret is also part of common
// names. Nothing printed about objects may be altered because of that.
func TestNamesAreNeverRedacted(t *testing.T) {
	t.Parallel()

	const (
		name = "s3://minioadmin-backups/users/minioadmin/report.csv"
		env1 = "AWS_ACCESS_KEY_ID=minioadmin"
		env2 = "AWS_SECRET_ACCESS_KEY=minioadmin"
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("list-type") != "" {
			_, _ = w.Write([]byte(`<ListBucketResult><Name>minioadmin-backups</Name><IsTruncated>false</IsTruncated>` +
				`<Contents><Key>users/minioadmin/report.csv</Key><Size>1</Size><LastModified>2026-01-01T00:00:00Z</LastModified></Contents></ListBucketResult>`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code><Message>denied</Message></Error>`))
	}))
	defer server.Close()

	summary := filepath.Join(t.TempDir(), "summary.json")
	source := t.TempDir()
	testcases := []struct {
		args []string
		// the output must show the name
		named bool
	}{
		{args: []string{"--json", "ls", name}, named: true},
		{args: []string{"--json", "--dry-run", "cp", name, "s3://minioadmin-backups/users/minioadmin/copy.csv"}, named: true},
		{args: []string{"--json", "cp", "--summary-json", summary, name, "s3://minioadmin-backups/users/minioadmin/copy.csv"}, named: true},
		{args: []string{"--dry-run", "sync", "--delete", source + "/", "s3://minioadmin-backups/users/"}},
		{args: []string{"--dry-run", "rm", name}, named: true},
	}

	for _, tc := range testcases {
		_, s5cmd := setup(t)
		cmd := s5cmd(append([]string{"--endpoint-url", server.URL, "--retry-count", "0"}, tc.args...)...)
		cmd.Env = append(cmd.Env, env1, env2, "AWS_REGION=us-east-1")
		result := runBounded(cmd)

		output := result.Stdout() + result.Stderr()
		assert.Check(t, !strings.Contains(output, "REDACTED"), "%v:\n%s", tc.args, output)
		if tc.named {
			assert.Check(t, strings.Contains(output, "users/minioadmin/"), "%v:\n%s", tc.args, output)
		}
	}

	written, err := os.ReadFile(summary)
	assert.NilError(t, err)
	assert.Check(t, strings.Contains(string(written), name), string(written))
	assert.Check(t, !strings.Contains(string(written), "REDACTED"), string(written))
}
