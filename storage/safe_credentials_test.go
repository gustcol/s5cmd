package storage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go/aws/credentials"
)

// countingProvider counts how often credentials are asked from their source,
// as a profile with MFA would prompt that often.
type countingProvider struct{ calls int }

func (p *countingProvider) Retrieve() (credentials.Value, error) {
	p.calls++
	return credentials.Value{AccessKeyID: "key", SecretAccessKey: "secret"}, nil
}

func (p *countingProvider) IsExpired() bool { return false }

// The SDK expires credentials when the service says their token expired. The
// next request must read them again from their source.
func TestSafeCredentialsExpire(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials")
	write := func(key string) {
		content := "[default]\naws_access_key_id = " + key + "\naws_secret_access_key = secret\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	get := func(creds *credentials.Credentials) string {
		value, err := creds.Get()
		if err != nil {
			t.Fatal(err)
		}
		return value.AccessKeyID
	}

	write("FIRSTKEY")
	creds := safeCredentials(credentials.NewSharedCredentials(path, ""))
	if got := get(creds); got != "FIRSTKEY" {
		t.Fatalf("got %v", got)
	}
	write("SECONDKEY")
	if got := get(creds); got != "FIRSTKEY" {
		t.Errorf("read again without being expired: %v", got)
	}
	creds.Expire()
	if got := get(creds); got != "SECONDKEY" {
		t.Errorf("after Expire: got %v, want SECONDKEY", got)
	}

	source := &countingProvider{}
	counted := safeCredentials(credentials.NewCredentials(source))
	for i := 0; i < 3; i++ {
		get(counted)
	}
	if source.calls != 1 {
		t.Errorf("asked %d times without an expiry", source.calls)
	}
	counted.Expire()
	get(counted)
	if source.calls != 2 {
		t.Errorf("asked %d times after one expiry", source.calls)
	}
}
